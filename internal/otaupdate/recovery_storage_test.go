//go:build linux || darwin

package otaupdate

import (
	"context"
	"crypto/ed25519"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecoveryRefusesFilesystemReplacementBeforeWrites(t *testing.T) {
	for _, scenario := range []struct {
		name, mountName       string
		original, replacement recoveryFilesystem
	}{
		{
			name: "changed UUID under the same mount unit", mountName: "srv-recordings.mount",
			original:    recoveryFilesystem{Type: "ext4", Identity: "fsid:0000000000001111", MountRoot: "/", MountPoint: "/srv/recordings"},
			replacement: recoveryFilesystem{Type: "ext4", Identity: "fsid:0000000000002222", MountRoot: "/", MountPoint: "/srv/recordings"},
		},
		{
			name: "changed subvolume under the same mount unit", mountName: "srv-recordings.mount",
			original:    recoveryFilesystem{Type: "btrfs", Identity: "fsid:0000000000001111", MountRoot: "/recordings-a", MountPoint: "/srv/recordings"},
			replacement: recoveryFilesystem{Type: "btrfs", Identity: "fsid:0000000000001111", MountRoot: "/recordings-b", MountPoint: "/srv/recordings"},
		},
		{
			name:        "changed root filesystem with no dedicated mount units",
			original:    recoveryFilesystem{Type: "ext4", Identity: "fsid:0000000000001111", MountRoot: "/", MountPoint: "/"},
			replacement: recoveryFilesystem{Type: "ext4", Identity: "fsid:0000000000002222", MountRoot: "/", MountPoint: "/"},
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := setupFixture(t)
			mounts := []string{}
			if scenario.mountName != "" {
				mounts = append(mounts, scenario.mountName)
			}
			fixture.service.recoveryMounts = func(_ context.Context, _ []string) ([]string, error) { return mounts, nil }
			current := scenario.original
			fixture.service.recoveryFilesystems = func() map[string]recoveryFilesystem {
				return map[string]recoveryFilesystem{fixture.u.paths.DataDir: current}
			}
			job := fixture.submit(t)
			fixture.checkpoint(t, job, StateValidating)
			stale := strings.Repeat("Z", 26)
			require.NoError(t, fixture.u.ensureJobDir(stale))
			current = scenario.replacement
			updater, err := New(fixture.u.paths, fixture.service, fixture.u.arch, []ed25519.PublicKey{fixture.pub})
			require.NoError(t, err)
			require.ErrorContains(t, updater.RecoverBeforeStart(t.Context()), "changed since preflight")
			fixture.status(t, job.ID, StateValidating)
			require.FileExists(t, fixture.u.paths.TrialFile)
			require.DirExists(t, fixture.u.jobDir(stale), "recovery must not prune data on changed storage")
			active, err := os.ReadFile(fixture.u.paths.Executable)
			require.NoError(t, err)
			require.Equal(t, fixture.target, active)

			current = scenario.original
			require.NoError(t, updater.RecoverBeforeStart(t.Context()))
			fixture.status(t, job.ID, StateRollbackStarting)
			require.NoDirExists(t, fixture.u.jobDir(stale))
		})
	}
}

func TestInstallRechecksFilesystemIdentityAfterObservation(t *testing.T) {
	f := setupFixture(t)
	old := recoveryFilesystem{Type: "ext4", Identity: "fsid:0000000000001111", MountRoot: "/", MountPoint: "/"}
	current := old
	f.service.recoveryFilesystems = func() map[string]recoveryFilesystem {
		return map[string]recoveryFilesystem{f.u.paths.DataDir: current}
	}
	f.service.observeHook = func(_ context.Context, _ Identity, _ Baseline, trial bool) error {
		if trial {
			current.Identity = "fsid:0000000000002222"
		}
		return nil
	}
	job := f.submit(t)
	require.ErrorContains(t, f.u.RunPending(t.Context()), "changed since preflight")
	f.status(t, job.ID, StateValidating)
	state, err := f.u.journal()
	require.NoError(t, err)
	require.False(t, state.Current.Accepted)
	require.FileExists(t, f.u.paths.TrialFile)

	current = old
	require.NoError(t, f.u.RecoverLive(t.Context()))
	f.status(t, job.ID, StateRolledBack)
}

func TestRecoveryReadsLegacyMountNamesWithoutFilesystemIdentity(t *testing.T) {
	fixture := setupFixture(t)
	fixture.service.recoveryMounts = func(_ context.Context, _ []string) ([]string, error) {
		return []string{"srv-recordings.mount"}, nil
	}
	job := fixture.submit(t)
	fixture.checkpoint(t, job, StateValidating)
	filesystem := recoveryFilesystem{Type: "ext4", Identity: "fsid:0000000000001111", MountRoot: "/", MountPoint: "/srv/recordings"}
	fixture.service.recoveryFilesystems = func() map[string]recoveryFilesystem {
		return map[string]recoveryFilesystem{fixture.u.paths.DataDir: filesystem}
	}
	require.NoError(t, fixture.u.RecoverBeforeStart(t.Context()))
	fixture.status(t, job.ID, StateRollbackStarting)
	state, err := fixture.u.journal()
	require.NoError(t, err)
	require.Equal(t, filesystem, state.Current.RecoveryFilesystems[fixture.u.paths.DataDir])
}
