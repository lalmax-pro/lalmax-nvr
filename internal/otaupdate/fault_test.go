//go:build linux || darwin

package otaupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/fsusage"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"github.com/stretchr/testify/require"
)

func TestQueuedInstallWaitsForCachePreparation(t *testing.T) {
	f := setupFixture(t)
	ctx := t.Context()
	cache, err := upgrade.LockCache(f.u.paths.CacheDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.Close() })

	waiting := f.submit(t)
	require.NoError(t, f.u.RunPending(ctx))
	f.status(t, waiting.ID, StateQueued)
	require.NoDirExists(t, f.u.jobDir(waiting.ID))
	require.Empty(t, f.service.callOrder)
	require.NoError(t, f.u.Cancel(waiting.ID))
	f.status(t, waiting.ID, StateCanceled)

	next := f.submit(t)
	require.NoError(t, f.u.RunPending(ctx))
	f.status(t, next.ID, StateQueued)
	require.NoError(t, cache.Close())

	assertCacheBusy := func() {
		dir, err := upgrade.LockCache(f.u.paths.CacheDir)
		if dir != nil {
			_ = dir.Close()
		}
		require.ErrorIs(t, err, upgrade.ErrBusy)
	}
	f.service.inspect = func(context.Context) error {
		assertCacheBusy()
		return nil
	}
	f.service.observeHook = func(_ context.Context, _ Identity, _ Baseline, trial bool) error {
		assertCacheBusy()
		if trial {
			return errors.New("target failed verification")
		}
		return nil
	}
	require.NoError(t, f.u.RunPending(ctx))
	f.status(t, next.ID, StateRolledBack)

	released, err := upgrade.LockCache(f.u.paths.CacheDir)
	require.NoError(t, err)
	require.NoError(t, released.Close())
}

func TestInterruptedInstallRecoveryIgnoresCacheLock(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.checkpoint(t, job, StateStarting)
	cache, err := upgrade.LockCache(f.u.paths.CacheDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.Close() })

	ctx := t.Context()
	require.NoError(t, f.u.RecoverBeforeStart(ctx))
	f.status(t, job.ID, StateRollbackStarting)
	require.NoError(t, f.u.RunPending(ctx))
	f.status(t, job.ID, StateRolledBack)
}

func TestUnavailableCacheDoesNotBlockStartupOrRollback(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupted %t", interrupted), func(t *testing.T) {
			f := setupFixture(t)
			ctx := t.Context()
			var job Job
			if interrupted {
				job = f.submit(t)
				f.checkpoint(t, job, StateValidating)
			}

			cache := f.u.paths.CacheDir
			require.NoError(t, os.Rename(cache, cache+".offline"))
			reopened, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
			require.NoError(t, err)
			require.NoError(t, reopened.RecoverBeforeStart(ctx))
			require.NoError(t, reopened.CheckStart())
			require.Empty(t, f.service.callOrder)
			if interrupted {
				f.status(t, job.ID, StateRollbackStarting)
				active, err := os.ReadFile(f.u.paths.Executable)
				require.NoError(t, err)
				require.Equal(t, f.source, active)
				require.NoError(t, reopened.RecoverLive(ctx))
				f.status(t, job.ID, StateRolledBack)
			}

			for _, replacement := range []bool{false, true} {
				if replacement {
					require.NoError(t, os.Symlink(cache+".offline", cache))
				}
				_, _, _, err := reopened.stage(f.tag, f.checksum)
				require.ErrorIs(t, err, ErrInvalid)
				require.ErrorContains(t, err, "update cache is unavailable")
				require.NoError(t, reopened.CheckStart())
			}
		})
	}
}

func TestPreparationFailureRetainsOnlyVerifiedSource(t *testing.T) {
	for _, stillReady := range []bool{true, false} {
		t.Run(fmt.Sprintf("source ready %t", stillReady), func(t *testing.T) {
			f := setupFixture(t)
			f.service.prepareErr = errors.New("recording decode or configured transcode dependencies are unavailable")
			f.service.inspect = func(context.Context) error {
				if len(f.service.callOrder) > 0 {
					return errors.New("the recording decoder is not ready")
				}
				return nil
			}
			f.service.inspectServing = func(context.Context) error {
				if !stillReady {
					return errors.New("the source may have entered maintenance")
				}
				return nil
			}
			original := f.service.current
			job := f.submit(t)
			require.NoError(t, f.u.RunPending(t.Context()))
			result := f.status(t, job.ID, StateFailed)
			require.Contains(t, result.Error, f.service.prepareErr.Error())
			if stillReady {
				require.Equal(t, []string{"prepare-stop"}, f.service.callOrder)
				require.Equal(t, original, f.service.current)
			} else {
				require.Equal(t, []string{"prepare-stop", "stop-recovery", "start-recovered", "observe-recovered"}, f.service.callOrder)
			}
			require.NoFileExists(t, f.u.paths.TrialFile)
			active, err := os.ReadFile(f.u.paths.Executable)
			require.NoError(t, err)
			require.Equal(t, f.source, active)
		})
	}
}

func TestDatabaseTransitionBeforeStopPreservesOriginalProcess(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprintf("updater interrupted %t", interrupted), func(t *testing.T) {
			f := setupFixture(t)
			original := f.service.current
			job := f.submit(t)
			f.service.prepareErr = errors.New("database migration is already running")
			f.service.inspectServing = func(context.Context) error {
				f.service.current.Schema = 0
				f.service.current.Database = "unsupported"
				f.service.current.databaseTransition = true
				return nil
			}
			if interrupted {
				f.checkpoint(t, job, StateStopping)
				resumed, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
				require.NoError(t, err)
				require.NoError(t, resumed.RecoverLive(t.Context()))
				require.Empty(t, f.service.callOrder)
				result := f.status(t, job.ID, StateFailed)
				require.Contains(t, result.Error, "Updater interrupted during stopping")
			} else {
				require.NoError(t, f.u.RunPending(t.Context()))
				require.Equal(t, []string{"prepare-stop"}, f.service.callOrder)
				result := f.status(t, job.ID, StateFailed)
				require.Contains(t, result.Error, f.service.prepareErr.Error())
			}
			require.Equal(t, original.PID, f.service.current.PID)
			require.Equal(t, original.InvocationID, f.service.current.InvocationID)
			require.Equal(t, original.SHA256, f.service.current.SHA256)
			require.True(t, f.service.current.databaseTransition)
			require.NoFileExists(t, f.u.paths.TrialFile)
			require.NoError(t, f.u.CheckStart())
		})
	}
}

func TestDatabaseTransitionMustStillMatchOriginalSource(t *testing.T) {
	source := Instance{Identity: Identity{Version: "v1.2.43", Commit: "original", SHA256: "original-binary", Schema: 35},
		PID: 100, InvocationID: "invocation", Database: "sqlite"}
	transition := source
	transition.Database, transition.Schema, transition.databaseTransition = "postgres", 0, true
	require.True(t, transition.sameSourceBeforeStop(source))

	changedProcess := transition
	changedProcess.InvocationID = "other"
	require.False(t, changedProcess.sameSourceBeforeStop(source))
	changedProgram := transition
	changedProgram.SHA256 = "new-binary"
	require.False(t, changedProgram.sameSourceBeforeStop(source))
	transition.databaseTransition = false
	require.False(t, transition.sameSourceBeforeStop(source))
}

func TestLiveRecoveryRetainsServingSourceBeforeStop(t *testing.T) {
	for _, tc := range []struct {
		name            string
		baselineWritten bool
		inspectErr      error
	}{
		{name: "source still serving"},
		{name: "source in maintenance", inspectErr: errors.New("the running NVR is in maintenance")},
		{name: "stop already authorized", baselineWritten: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFixture(t)
			job := f.submit(t)
			tx := f.checkpoint(t, job, StateStopping)
			if tc.baselineWritten {
				tx.Baseline = &Baseline{InvocationID: tx.Instance.InvocationID, CapturedAt: time.Now().UTC()}
				require.NoError(t, f.u.update(tx, StateStopping))
			}
			original := f.service.current
			inspections := 0
			f.service.inspectServing = func(context.Context) error {
				inspections++
				return tc.inspectErr
			}
			resumed, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
			require.NoError(t, err)
			require.NoError(t, resumed.RecoverLive(t.Context()))
			result := f.status(t, job.ID, StateFailed)
			require.Contains(t, result.Error, "Updater interrupted during stopping")
			if !tc.baselineWritten && tc.inspectErr == nil {
				require.Empty(t, f.service.callOrder)
				require.Equal(t, original, f.service.current)
			} else {
				require.Equal(t, []string{"stop-recovery", "start-recovered", "observe-recovered"}, f.service.callOrder)
			}
			if tc.baselineWritten {
				require.Zero(t, inspections, "the stop command may have been sent")
			} else {
				require.Equal(t, 1, inspections)
			}
			require.NoError(t, resumed.CheckStart())
		})
	}
}

func TestRecoveredCommitKeepsTrialGateUntilJournalCanBeSynced(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.checkpoint(t, job, StateValidating)
	state, err := f.u.journal()
	require.NoError(t, err)
	state.Current.State = StateCommitting
	state.Current.Accepted = true

	// Make the decision visible without syncing its directory entry, as
	// after a rename whose directory sync failed. Block subsequent journal
	// writes independently while leaving both startup probes readable.
	lockPath := filepath.Join(f.u.paths.StateDir, "state.lock")
	require.NoError(t, os.Remove(lockPath))
	require.NoError(t, os.Mkdir(lockPath, 0700))
	visible, err := os.CreateTemp(f.u.paths.StateDir, ".pending-commit-*")
	require.NoError(t, err)
	require.NoError(t, json.NewEncoder(visible).Encode(state))
	require.NoError(t, visible.Sync())
	require.NoError(t, visible.Close())
	require.NoError(t, os.Rename(visible.Name(), filepath.Join(f.u.paths.StateDir, "state.json")))

	resumed, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
	require.NoError(t, err)
	require.Error(t, resumed.RecoverLive(t.Context()))
	require.FileExists(t, f.u.paths.TrialFile, "the candidate must not accept ordinary writes before commit is durable")
	f.status(t, job.ID, StateCommitting)

	require.NoError(t, os.Remove(lockPath))
	require.NoError(t, resumed.RecoverLive(t.Context()))
	f.status(t, job.ID, StateSucceeded)
	require.NoFileExists(t, f.u.paths.TrialFile)
	require.Empty(t, f.service.callOrder)
}

func TestTransactionRollsBackAfterTargetPortConflict(t *testing.T) {
	f := setupFixture(t)
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = busy.Close() })
	addr := busy.Addr().String()
	f.service.startHook = func(_ context.Context, identity Identity) error {
		if identity == f.service.orig {
			require.NoError(t, busy.Close())
		}
		listener, err := net.Listen("tcp4", addr)
		if identity == f.service.target {
			require.ErrorIs(t, err, syscall.EADDRINUSE)
			return err
		}
		if err != nil {
			return err
		}
		return listener.Close()
	}
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateRolledBack)
	require.Contains(t, result.Error, "start new service")
	require.Contains(t, result.Error, syscall.EADDRINUSE.Error())
	require.Equal(t, []string{"prepare-stop", "stop-verified", "start-target", "stop-recovery", "start-recovered", "observe-recovered"}, f.service.callOrder)
	require.NoError(t, f.u.CheckStart())
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
	require.NoError(t, validateSnapshot(t.Context(), filepath.Join(f.u.paths.DataDir, databaseName), 35))
}

func TestTransactionStartupGateRejectsCorruptionAfterPromotion(t *testing.T) {
	f := setupFixture(t)
	f.service.startHook = func(_ context.Context, identity Identity) error {
		if identity == f.service.orig {
			return f.u.CheckStart()
		}
		require.NoError(t, f.u.CheckStart(), "the authorized trial can start while the updater holds the execution lock")
		modified := bytes.Clone(f.target)
		modified[len(modified)-1] ^= 1
		require.NoError(t, os.WriteFile(f.u.paths.Executable, modified, 0755))
		err := f.u.CheckStart()
		require.ErrorContains(t, err, "checksum")
		return err
	}
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateRolledBack)
	require.Contains(t, result.Error, "checksum")
	require.NotContains(t, f.service.callOrder, "observe-target")
	require.NoError(t, f.u.CheckStart())
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
}

func TestTransactionRejectsDiskFaultsBeforeMaintenance(t *testing.T) {
	for _, tc := range []struct {
		name    string
		probe   func(Paths, string) (fsusage.Space, error)
		message string
	}{
		{
			name: "shared device needs total concurrent reservations",
			probe: func(Paths, string) (fsusage.Space, error) {
				return fsusage.Space{Pool: fsusage.PoolID{Device: 1}, Total: 1 << 30, Available: 2 * minimumFreeSpace}, nil
			},
			message: "insufficient space on the updater state filesystem",
		},
		{
			name: "shared Btrfs pool uses one budget and checks each path",
			probe: func(p Paths, path string) (fsusage.Space, error) {
				free := uint64(1 << 28)
				if path == filepath.Dir(p.Executable) {
					free = 2 * minimumFreeSpace
				}
				return fsusage.Space{Pool: fsusage.PoolID{BtrfsFSID: [16]byte{1}}, Total: 1 << 30, Available: free}, nil
			},
			message: "insufficient space on the executable filesystem",
		},
		{
			name: "raw capacity cannot preserve recording disk headroom",
			probe: func(Paths, string) (fsusage.Space, error) {
				return fsusage.Space{Pool: fsusage.PoolID{Device: 1}, Total: 1 << 30, Available: 64 << 20}, nil
			},
			message: "insufficient free space on the recording filesystem",
		},
		{
			name: "trial marker filesystem read-only",
			probe: func(p Paths, path string) (fsusage.Space, error) {
				if path == filepath.Dir(p.TrialFile) {
					return fsusage.Space{ReadOnly: true}, nil
				}
				return fsusage.Space{Pool: fsusage.PoolID{Device: 1}, Total: 1 << 31, Available: 1 << 30}, nil
			},
			message: "inspect trial marker disk",
		},
		{
			name: "separate config volume full",
			probe: func(p Paths, path string) (fsusage.Space, error) {
				if path == filepath.Dir(p.Config) {
					return fsusage.Space{Pool: fsusage.PoolID{Device: 2}, Total: 1 << 31}, nil
				}
				return fsusage.Space{Pool: fsusage.PoolID{Device: 1}, Total: 1 << 31, Available: 1 << 30}, nil
			},
			message: "insufficient space on the config destination filesystem",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFixture(t)
			f.u.diskSpace = func(path string) (fsusage.Space, error) {
				return tc.probe(f.u.paths, path)
			}
			_, err := f.u.Preflight(t.Context(), f.tag, f.checksum)
			require.ErrorIs(t, err, ErrInvalid)
			require.ErrorContains(t, err, tc.message)
			job := f.submit(t)
			require.NoError(t, f.u.RunPending(t.Context()))
			result := f.status(t, job.ID, StateFailed)
			require.Contains(t, result.Error, tc.message)
			require.Empty(t, f.service.callOrder)
			require.NoFileExists(t, f.u.paths.TrialFile)
		})
	}
}

func TestPreflightAllocatesIndependentFilesystemBudgets(t *testing.T) {
	f := setupFixture(t)
	devices := make(map[string]uint64)
	const available = minimumFreeSpace + 1<<20
	f.u.diskSpace = func(path string) (fsusage.Space, error) {
		device, ok := devices[path]
		if !ok {
			device = uint64(len(devices) + 1)
			devices[path] = device
		}
		return fsusage.Space{Pool: fsusage.PoolID{Device: device}, Total: available + 1<<20, Available: available}, nil
	}
	report, err := f.u.Preflight(t.Context(), f.tag, f.checksum)
	require.NoError(t, err)
	require.Greater(t, report.RequiredBytes, uint64(available))
	require.Equal(t, uint64(available), report.BinaryFreeBytes)
	require.Contains(t, devices, filepath.Dir(f.u.paths.TrialFile))
	require.Contains(t, devices, filepath.Dir(f.u.paths.Config))
	require.Empty(t, f.service.callOrder)
}

func TestPreflightReservesRecordingHeadroomFromEffectiveConfig(t *testing.T) {
	f := setupFixture(t)
	const capacity = 1 << 30
	const threshold = 80
	database, err := os.Stat(filepath.Join(f.u.paths.DataDir, databaseName))
	require.NoError(t, err)
	config := fmt.Appendf(bytes.Clone(f.sourceConfig), "cleanup:\n  disk_threshold_percent: %d\n", threshold)
	dataRequired := uint64(minimumFreeSpace) + 2*uint64(database.Size()) + uint64(len(config))
	reserve := upgrade.RecordingDiskReserve(capacity, threshold)
	dataFree := dataRequired + reserve - 1
	f.u.diskSpace = func(path string) (fsusage.Space, error) {
		if path == f.u.paths.DataDir {
			return fsusage.Space{Pool: fsusage.PoolID{Device: 1}, Total: capacity, Available: dataFree}, nil
		}
		return fsusage.Space{Pool: fsusage.PoolID{Device: 2}, Total: capacity, Available: capacity / 2}, nil
	}
	_, err = f.u.Preflight(t.Context(), f.tag, f.checksum)
	require.NoError(t, err, "the same space can satisfy the default readiness limit")

	target := filepath.Join(f.u.paths.DataDir, "lalmax-nvr.yaml")
	require.NoError(t, os.WriteFile(target, config, 0600))
	require.NoError(t, os.WriteFile(f.u.paths.Config+".target", []byte(target), 0600))
	f.service.current.Config = target
	_, err = f.u.Preflight(t.Context(), f.tag, f.checksum)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "insufficient free space on the recording filesystem")

	dataFree++
	report, err := f.u.Preflight(t.Context(), f.tag, f.checksum)
	require.NoError(t, err, "space reserved on the separate filesystem does not count against the recording filesystem")
	require.Equal(t, dataFree, report.DataFreeBytes)
	require.Greater(t, report.RequiredBytes, dataRequired)
}

func TestStoragePreflightRechecksAfterStoppingSource(t *testing.T) {
	for _, stillSafe := range []bool{true, false} {
		t.Run(fmt.Sprintf("headroom remains %t", stillSafe), func(t *testing.T) {
			f := setupFixture(t)
			const capacity = 1 << 30
			free := uint64(capacity / 2)
			f.u.diskSpace = func(string) (fsusage.Space, error) {
				return fsusage.Space{Pool: fsusage.PoolID{Device: 1}, Total: capacity, Available: free}, nil
			}
			report, err := f.u.Preflight(t.Context(), f.tag, f.checksum)
			require.NoError(t, err)
			job := f.submit(t)
			f.service.stopHook = func() error {
				// Both binary copies were staged before shutdown. Their actual
				// space is already reflected in the available byte count.
				free = upgrade.RecordingDiskReserve(capacity, 0) + report.RequiredBytes - uint64(len(f.source)+len(f.target))
				if !stillSafe {
					free--
				}
				return nil
			}
			require.NoError(t, f.u.RunPending(t.Context()))
			if stillSafe {
				f.status(t, job.ID, StateSucceeded)
				return
			}
			result := f.status(t, job.ID, StateFailed)
			require.Contains(t, result.Error, "insufficient free space on the recording filesystem")
			require.Equal(t, []string{"prepare-stop", "stop-verified", "stop-recovery", "start-recovered", "observe-recovered"}, f.service.callOrder)
			require.NoFileExists(t, f.u.paths.TrialFile)
			require.NoFileExists(t, filepath.Join(f.u.jobDir(job.ID), databaseBackup))
		})
	}
}

func TestSnapshotPublishFailureRestartsSourceWithoutSwitching(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.service.stopHook = func() error {
		// The stopped source can be read, but the real rename of its verified
		// VACUUM snapshot now encounters a conflicting directory.
		return os.Mkdir(filepath.Join(f.u.jobDir(job.ID), databaseBackup), 0700)
	}
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateFailed)
	require.Contains(t, result.Error, "snapshot stopped instance")
	require.Equal(t, []string{"prepare-stop", "stop-verified", "stop-recovery", "start-recovered", "observe-recovered"}, f.service.callOrder)
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
	require.NoError(t, validateSnapshot(t.Context(), filepath.Join(f.u.paths.DataDir, databaseName), 35))
}

func TestFailedRestoreCopyKeepsInstalledDatabaseAndSidecars(t *testing.T) {
	f := setupFixture(t)
	dst := filepath.Join(f.u.paths.DataDir, databaseName)
	record := backupFile{Path: dst, Name: databaseBackup, Required: true}
	require.NoError(t, inspectBackupFile(&record))
	before, err := os.ReadFile(dst)
	require.NoError(t, err)

	backupDir := t.TempDir()
	missing := filepath.Join(backupDir, "missing.sqlite")
	replacement := filepath.Join(backupDir, "valid.sqlite")
	require.NoError(t, os.WriteFile(replacement, before, 0600))
	suffixes := []string{"-wal", "-shm", "-journal"}
	for _, suffix := range suffixes {
		require.NoError(t, os.WriteFile(dst+suffix, []byte(suffix), 0600))
	}
	require.ErrorIs(t, f.u.restoreFile(t.Context(), record, backupDir, missing), os.ErrNotExist)
	stillInstalled, err := os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, before, stillInstalled)
	for _, suffix := range suffixes {
		data, err := os.ReadFile(dst + suffix)
		require.NoError(t, err)
		require.Equal(t, suffix, string(data))
	}
	require.NoError(t, f.u.restoreFile(t.Context(), record, backupDir, replacement))
	for _, suffix := range suffixes {
		require.NoFileExists(t, dst+suffix)
	}
	require.NoError(t, validateSnapshot(t.Context(), dst, 35))
}

func TestInterruptedFileWriteDoesNotRetireRollbackData(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "database")
	require.NoError(t, os.WriteFile(target, []byte("installed"), 0600))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()

	retired := false
	err = atomicWriteAt(root, "database", privateOwner(), func(w io.Writer) error {
		if _, err := io.WriteString(w, "partially written replacement"); err != nil {
			return err
		}
		return syscall.ENOSPC
	}, func() error {
		retired = true
		return nil
	})
	require.ErrorIs(t, err, syscall.ENOSPC)
	require.False(t, retired)
	contents, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "installed", string(contents))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "a failed write must clean up the prepared temporary file")
}

func TestCommittedCandidateRetainsWritesAfterTrialMarkerRemoval(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.checkpoint(t, job, StateCommitting)
	// Simulate the power-cut boundary after the target has been admitted to
	// normal operation but before the final succeeded state was written.
	require.NoError(t, unlinkDurable(f.u.paths.TrialFile))
	dbPath := filepath.Join(f.u.paths.DataDir, databaseName)
	conn, err := openSQLite(dbPath, "rw")
	require.NoError(t, err)
	_, err = conn.Exec("UPDATE settings SET value=?", acceptedTargetWrite)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	require.NoError(t, f.u.RecoverBeforeStart(t.Context()))
	f.status(t, job.ID, StateSucceeded)
	require.Empty(t, f.service.callOrder)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.target, active)
	conn, err = openSQLite(dbPath, "ro")
	require.NoError(t, err)
	defer conn.Close()
	var got string
	require.NoError(t, conn.QueryRow("SELECT value FROM settings").Scan(&got))
	require.Equal(t, acceptedTargetWrite, got)
}

const (
	workerFixtureEnv    = "NVR_TEST_OTA_WORKER_FIXTURE"
	commitWorkerExit    = 24
	commitBeforeUnlink  = "before trial marker removal"
	commitAfterUnlink   = "after trial marker removal"
	acceptedTargetWrite = "accepted target write"
	backupWorkerExit    = 25
	backupBeforePublish = "before source snapshot publication"
)

type workerFixture struct {
	Paths      Paths
	Source     Instance
	Target     Identity
	Pub        ed25519.PublicKey
	Checkpoint string
}

func writeWorkerFixture(t *testing.T, f fixture, checkpoint string) string {
	t.Helper()
	path := filepath.Join(f.u.paths.StateDir, "worker-fixture.json")
	data, err := json.Marshal(workerFixture{
		Paths: f.u.paths, Source: f.service.current, Target: f.service.target, Pub: f.pub, Checkpoint: checkpoint,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	return path
}

func TestTransactionWorkerSubprocess(t *testing.T) {
	fixturePath := os.Getenv(workerFixtureEnv)
	if fixturePath == "" {
		return
	}
	fixtureBytes, err := os.ReadFile(fixturePath)
	require.NoError(t, err)
	var data workerFixture
	require.NoError(t, json.Unmarshal(fixtureBytes, &data))
	child := &testService{paths: data.Paths, current: data.Source, orig: data.Source.Identity, target: data.Target}
	child.startHook = func(ctx context.Context, identity Identity) error {
		if identity != data.Target {
			return errors.New("worker started the wrong executable")
		}
		ready := os.NewFile(3, "power-cut checkpoint")
		defer ready.Close()
		if _, err := io.WriteString(ready, StateStarting); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	updater, err := New(data.Paths, child, "amd64", []ed25519.PublicKey{data.Pub})
	require.NoError(t, err)
	updater.diskSpace = healthyTestDiskSpace
	switch data.Checkpoint {
	case "":
		require.NoError(t, updater.RunPending(t.Context()))
	case backupBeforePublish:
		exitDuringBackup(t, updater)
	case commitBeforeUnlink, commitAfterUnlink:
		exitDuringCommit(t, updater, data.Checkpoint)
	default:
		t.Fatalf("unknown worker checkpoint %q", data.Checkpoint)
	}
}

// Backup copies check the context before each read. The test child uses that
// existing boundary to exit after it has written unpublished snapshot bytes.
type backupExitContext struct {
	context.Context
	jobDir string
}

func (ctx backupExitContext) Err() error {
	if err := ctx.Context.Err(); err != nil {
		return err
	}
	staged, err := filepath.Glob(filepath.Join(ctx.jobDir, ".nvr-ota-*"))
	if err != nil || len(staged) != 1 {
		return err
	}
	capture, err := filepath.Glob(filepath.Join(ctx.jobDir, ".sqlite-capture-*", "vacuum.sqlite"))
	if err != nil || len(capture) != 1 {
		return err
	}
	file, err := os.Stat(staged[0])
	if err != nil {
		return err
	}
	if file.Size() > 0 {
		os.Exit(backupWorkerExit)
	}
	return nil
}

func exitDuringBackup(t *testing.T, updater *Updater) {
	t.Helper()
	lock, err := updater.runLock()
	require.NoError(t, err)
	defer lock.Close()
	state, err := updater.journal()
	require.NoError(t, err)
	require.NotNil(t, state.Current)
	tx := state.Current
	require.Equal(t, StateBackingUp, tx.State)
	require.False(t, tx.Armed)
	require.Empty(t, tx.Snapshot)
	ctx := backupExitContext{Context: t.Context(), jobDir: updater.jobDir(tx.ID)}
	_, err = updater.snapshot(ctx, tx)
	t.Fatalf("snapshot returned before the test checkpoint: %v", err)
}

func TestWorkerExitDuringBackupRecoversUnchangedSource(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.checkpoint(t, job, StateBackingUp)
	jobDir := f.u.jobDir(job.ID)
	dbPath := filepath.Join(f.u.paths.DataDir, databaseName)
	originalDB, err := os.ReadFile(dbPath)
	require.NoError(t, err)
	fixturePath := writeWorkerFixture(t, f, backupBeforePublish)
	testBin, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	worker := exec.CommandContext(ctx, testBin, "-test.run=^TestTransactionWorkerSubprocess$")
	worker.Env = append(worker.Environ(), workerFixtureEnv+"="+fixturePath)
	output, err := worker.CombinedOutput()
	var exited *exec.ExitError
	require.ErrorAs(t, err, &exited, "%s", output)
	require.Equal(t, backupWorkerExit, exited.ExitCode(), "%s", output)

	f.status(t, job.ID, StateBackingUp)
	state, err := f.u.journal()
	require.NoError(t, err)
	require.False(t, state.Current.Armed)
	require.Empty(t, state.Current.Snapshot)
	require.NoFileExists(t, filepath.Join(jobDir, databaseBackup))
	require.NoFileExists(t, f.u.paths.TrialFile)
	captures, err := filepath.Glob(filepath.Join(jobDir, ".sqlite-capture-*", "vacuum.sqlite"))
	require.NoError(t, err)
	require.Len(t, captures, 1)
	require.NoError(t, validateSnapshot(t.Context(), captures[0], f.service.orig.Schema))
	vacuum, err := os.ReadFile(captures[0])
	require.NoError(t, err)
	staged, err := filepath.Glob(filepath.Join(jobDir, ".nvr-ota-*"))
	require.NoError(t, err)
	require.Len(t, staged, 1)
	unpublished, err := os.ReadFile(staged[0])
	require.NoError(t, err)
	require.NotEmpty(t, unpublished)
	require.True(t, bytes.HasPrefix(vacuum, unpublished))

	reopened, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
	require.NoError(t, err)
	require.ErrorIs(t, reopened.CheckStart(), ErrRecoveryRequired)
	require.NoError(t, reopened.RecoverBeforeStart(t.Context()))
	f.status(t, job.ID, StateRollbackStarting)
	require.Empty(t, f.service.callOrder)
	require.NoError(t, reopened.CheckStart())
	require.NoError(t, reopened.RecoverLive(t.Context()))
	result := f.status(t, job.ID, StateFailed)
	require.Contains(t, result.Error, "Updater interrupted during backing_up")
	require.Equal(t, []string{"start-recovered", "observe-recovered"}, f.service.callOrder)
	require.Equal(t, f.service.orig, f.service.current.Identity)
	program, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.service.orig.SHA256, hash(program))
	database, err := os.ReadFile(dbPath)
	require.NoError(t, err)
	require.Equal(t, originalDB, database)
	require.NoError(t, validateSnapshot(t.Context(), dbPath, f.service.orig.Schema))
}

func exitDuringCommit(t *testing.T, updater *Updater, point string) {
	t.Helper()
	lock, err := updater.runLock()
	require.NoError(t, err)
	defer lock.Close()
	state, err := updater.journal()
	require.NoError(t, err)
	require.NotNil(t, state.Current)
	tx := state.Current
	require.Equal(t, StateValidating, tx.State)
	require.False(t, tx.Accepted)
	require.FileExists(t, updater.paths.TrialFile)
	tx.Accepted = true
	require.NoError(t, updater.update(tx, StateCommitting))
	_, err = copyChecked(t.Context(), updater.paths.Executable, "", upgrade.MaxBinarySize, tx.Target.SHA256, ownership{})
	require.NoError(t, err)
	if point == commitAfterUnlink {
		require.NoError(t, unlinkDurable(updater.paths.TrialFile))
		conn, err := openSQLite(filepath.Join(updater.paths.DataDir, databaseName), "rw")
		require.NoError(t, err)
		_, err = conn.ExecContext(t.Context(), "UPDATE settings SET value=?", acceptedTargetWrite)
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	} else {
		require.Equal(t, commitBeforeUnlink, point)
	}
	// Leave the terminal journal write to a new updater instance.
	os.Exit(commitWorkerExit)
}

func TestWorkerExitDuringCommitRecoversAcceptedTarget(t *testing.T) {
	for _, point := range []string{commitBeforeUnlink, commitAfterUnlink} {
		t.Run(point, func(t *testing.T) {
			f := setupFixture(t)
			job := f.submit(t)
			f.checkpoint(t, job, StateValidating)
			fixturePath := writeWorkerFixture(t, f, point)
			testBin, err := os.Executable()
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			worker := exec.CommandContext(ctx, testBin, "-test.run=^TestTransactionWorkerSubprocess$")
			worker.Env = append(worker.Environ(), workerFixtureEnv+"="+fixturePath)
			output, err := worker.CombinedOutput()
			var exited *exec.ExitError
			require.ErrorAs(t, err, &exited, "%s", output)
			require.Equal(t, commitWorkerExit, exited.ExitCode(), "%s", output)

			awaitingCommit := f.status(t, job.ID, StateCommitting)
			require.Nil(t, awaitingCommit.FinishedAt)
			wantSetting := "original"
			if point == commitBeforeUnlink {
				require.FileExists(t, f.u.paths.TrialFile)
			} else {
				require.NoFileExists(t, f.u.paths.TrialFile)
				wantSetting = acceptedTargetWrite
			}
			reopened, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
			require.NoError(t, err)
			state, err := reopened.journal()
			require.NoError(t, err)
			require.True(t, state.Current.Accepted)
			require.Empty(t, state.LastGoodSnapshot)
			require.NoError(t, reopened.RecoverBeforeStart(t.Context()))
			committed := f.status(t, job.ID, StateSucceeded)
			require.Equal(t, &f.service.target, committed.Target)
			require.NotNil(t, committed.FinishedAt)
			require.NoError(t, reopened.CheckStart())
			require.NoFileExists(t, f.u.paths.TrialFile)
			state, err = reopened.journal()
			require.NoError(t, err)
			require.Equal(t, job.ID, state.LastGoodSnapshot)
			require.Empty(t, f.service.callOrder)
			active, err := os.ReadFile(f.u.paths.Executable)
			require.NoError(t, err)
			require.Equal(t, f.checksum, hash(active))
			dbPath := filepath.Join(f.u.paths.DataDir, databaseName)
			require.NoError(t, validateSnapshot(t.Context(), dbPath, f.service.target.Schema))
			conn, err := openSQLite(dbPath, "ro")
			require.NoError(t, err)
			defer conn.Close()
			var setting string
			require.NoError(t, conn.QueryRowContext(t.Context(), "SELECT value FROM settings").Scan(&setting))
			require.Equal(t, wantSetting, setting)
		})
	}
}

func TestWorkerSIGKILLAfterSwitchRecoversBeforeStartup(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	fixturePath := writeWorkerFixture(t, f, "")
	testBin, err := os.Executable()
	require.NoError(t, err)
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, testBin, "-test.run=^TestTransactionWorkerSubprocess$")
	command.Env = append(os.Environ(), workerFixtureEnv+"="+fixturePath)
	command.ExtraFiles = []*os.File{writer}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	require.NoError(t, command.Start())
	waited := false
	defer func() {
		if !waited {
			_ = command.Process.Kill()
			_ = command.Wait()
			t.Logf("worker output: %s", output.String())
		}
	}()
	require.NoError(t, writer.Close())
	require.NoError(t, reader.SetReadDeadline(time.Now().Add(15*time.Second)))
	checkpoint := make([]byte, len(StateStarting))
	_, err = io.ReadFull(reader, checkpoint)
	require.NoError(t, err)
	require.Equal(t, StateStarting, string(checkpoint))
	f.status(t, job.ID, StateStarting)

	require.NoError(t, command.Process.Kill())
	err = command.Wait()
	waited = true
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	status, ok := exit.ProcessState.Sys().(syscall.WaitStatus)
	require.True(t, ok, fmt.Sprint(exit.ProcessState))
	require.Equal(t, syscall.SIGKILL, status.Signal())
	require.ErrorIs(t, f.u.CheckStart(), ErrRecoveryRequired)

	reopened, err := New(f.u.paths, f.service, "amd64", []ed25519.PublicKey{f.pub})
	require.NoError(t, err)
	require.NoError(t, reopened.RecoverBeforeStart(t.Context()))
	require.Empty(t, f.service.callOrder, "the boot gate must restore storage before systemd starts NVR")
	f.status(t, job.ID, StateRollbackStarting)
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
	require.NoError(t, reopened.CheckStart())
	require.NoError(t, reopened.RecoverLive(t.Context()))
	f.status(t, job.ID, StateRolledBack)
}
