//go:build linux || darwin

package otaupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/fsusage"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"github.com/stretchr/testify/require"
)

type testService struct {
	paths               Paths
	current             Instance
	orig                Identity
	target              Identity
	callOrder           []string
	inspect             func(context.Context) error
	inspectServing      func(context.Context) error
	recoveryMounts      func(context.Context, []string) ([]string, error)
	recoveryFilesystems func() map[string]recoveryFilesystem
	prepareErr          error
	startHook           func(context.Context, Identity) error
	observeHook         func(context.Context, Identity, Baseline, bool) error
	stopError           error
	stopHook            func() error
}

func (s *testService) Inspect(ctx context.Context) (Instance, error) {
	if s.inspect != nil {
		if err := s.inspect(ctx); err != nil {
			return Instance{}, err
		}
	}
	return s.current, nil
}

func (s *testService) InspectServing(ctx context.Context) (Instance, error) {
	if s.inspectServing != nil {
		if err := s.inspectServing(ctx); err != nil {
			return Instance{}, err
		}
	}
	return s.current, nil
}

func (s *testService) RecoveryMounts(ctx context.Context, previous []string) ([]string, error) {
	if s.recoveryMounts == nil {
		return nil, nil
	}
	return s.recoveryMounts(ctx, previous)
}

func (s *testService) RecoveryFilesystems() (map[string]recoveryFilesystem, error) {
	if s.recoveryFilesystems == nil {
		return nil, nil
	}
	return s.recoveryFilesystems(), nil
}

func (s *testService) PrepareStop(_ context.Context, instance Instance) (Baseline, error) {
	s.callOrder = append(s.callOrder, "prepare-stop")
	if instance != s.current {
		return Baseline{}, errors.New("wrong service identity")
	}
	if s.prepareErr != nil {
		return Baseline{}, s.prepareErr
	}
	return Baseline{InvocationID: instance.InvocationID, CapturedAt: time.Now().UTC()}, nil
}

func (s *testService) Stop(_ context.Context, instance Instance, graceful bool) error {
	if graceful {
		s.callOrder = append(s.callOrder, "stop-verified")
		if instance != s.current {
			return errors.New("wrong service identity")
		}
		if s.stopError != nil {
			return s.stopError
		}
		if s.stopHook != nil {
			if err := s.stopHook(); err != nil {
				return err
			}
		}
	} else {
		s.callOrder = append(s.callOrder, "stop-recovery")
	}
	s.current.PID = 0
	return nil
}

func (s *testService) Start(ctx context.Context) error {
	sum, err := copyChecked(ctx, s.paths.Executable, "", upgrade.MaxBinarySize, "", ownership{})
	if err != nil {
		return err
	}
	s.current.PID++
	switch sum {
	case s.target.SHA256:
		s.current.Identity = s.target
		s.current.InvocationID = "target"
		if _, err := os.Stat(s.paths.TrialFile); err != nil {
			return errors.New("trial executable started without maintenance marker")
		}
	case s.orig.SHA256:
		s.current.Identity = s.orig
		s.current.InvocationID = "recovered"
		if _, err := os.Stat(s.paths.TrialFile); !errors.Is(err, os.ErrNotExist) {
			return errors.New("trial marker remains on source restart")
		}
	default:
		return errors.New("unknown executable")
	}
	s.callOrder = append(s.callOrder, "start-"+s.current.InvocationID)
	if s.startHook != nil {
		return s.startHook(ctx, s.current.Identity)
	}
	return nil
}

func (s *testService) Observe(ctx context.Context, identity Identity, baseline Baseline, trial bool) error {
	s.callOrder = append(s.callOrder, "observe-"+s.current.InvocationID)
	if s.current.Identity != identity || s.current.InvocationID == baseline.InvocationID {
		return errors.New("incorrect service identity after start")
	}
	if s.observeHook != nil {
		return s.observeHook(ctx, identity, baseline, trial)
	}
	return nil
}

type fixture struct {
	u              *Updater
	service        *testService
	pub            ed25519.PublicKey
	key            ed25519.PrivateKey
	tag, checksum  string
	source, target []byte
	sourceConfig   []byte
}

func setupFixture(t *testing.T) fixture {
	t.Helper()
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	paths := Paths{
		StateDir: filepath.Join(dir, "state"), CacheDir: filepath.Join(dir, "cache"),
		Executable: filepath.Join(dir, "opt", "lalmax-nvr"), Config: filepath.Join(dir, "nvr.yaml"),
		DataDir: filepath.Join(dir, "data"), TrialFile: filepath.Join(dir, "public", "trial"),
	}
	for _, path := range []string{paths.StateDir, paths.CacheDir, filepath.Join(paths.DataDir, "config"),
		filepath.Dir(paths.Executable), filepath.Dir(paths.TrialFile)} {
		require.NoError(t, os.MkdirAll(path, 0700))
	}
	source, target := []byte("known-good executable"), fakeELF(62, "signed candidate")
	require.NoError(t, os.WriteFile(paths.Executable, source, 0755))
	sourceConfig := []byte(fmt.Sprintf("storage:\n  root_dir: %q\n", paths.DataDir))
	require.NoError(t, os.WriteFile(paths.Config, sourceConfig, 0600))
	require.NoError(t, os.WriteFile(paths.Config+".encryption-key", []byte("original key\n"), 0600))
	conn, err := openSQLite(filepath.Join(paths.DataDir, databaseName), "rwc")
	require.NoError(t, err)
	for _, stmt := range []string{
		"CREATE TABLE schema_meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)",
		"INSERT INTO schema_meta VALUES('schema_version','35')",
		"CREATE TABLE settings(value TEXT)",
		"INSERT INTO settings VALUES('original')",
		"CREATE TABLE recordings(id TEXT PRIMARY KEY, camera_id TEXT, stream_id TEXT, file_path TEXT, format TEXT, started_at DATETIME, ended_at DATETIME, duration REAL, file_size INTEGER, frame_count INTEGER, merged INTEGER, created_at DATETIME, archived INTEGER, merge_status TEXT, reconnected_at DATETIME, gap_reason TEXT, locked INTEGER)",
	} {
		_, err := conn.ExecContext(ctx, stmt)
		require.NoError(t, err)
	}
	require.NoError(t, conn.Close())
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	tag, digest := "V1.2.10", hash(target)
	service := &testService{
		paths: paths, orig: Identity{Version: "v1.2.9", Commit: strings.Repeat("a", 40), SHA256: hash(source), Schema: 35},
		target: Identity{Version: tag, Commit: strings.Repeat("b", 40), SHA256: digest, Schema: 35},
	}
	service.current = Instance{Identity: service.orig, PID: 123, InvocationID: "source",
		Config: paths.Config, DataDir: paths.DataDir, Database: "sqlite", Media: "embedded",
		MediaConfig: filepath.Join(paths.DataDir, "config", "lalmax.conf.json")}
	u, err := New(paths, service, "amd64", []ed25519.PublicKey{pub})
	require.NoError(t, err)
	u.diskSpace = healthyTestDiskSpace
	f := fixture{u: u, service: service, pub: pub, key: key, tag: tag, checksum: digest, source: source, target: target, sourceConfig: sourceConfig}
	f.writeBundle(t, target)
	return f
}

func healthyTestDiskSpace(path string) (fsusage.Space, error) {
	space, err := fsusage.MeasurePath(path)
	space.Total, space.Available = 1<<30, 1<<29
	return space, err
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fakeELF(machine uint16, body string) []byte {
	a := append(make([]byte, 64), []byte(body)...)
	copy(a, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(a[16:], 2)
	binary.LittleEndian.PutUint16(a[18:], machine)
	return a
}

func (f fixture) writeBundle(t *testing.T, executable []byte) {
	t.Helper()
	arm := fakeELF(183, "arm64 candidate")
	manifest := upgrade.Manifest{
		Format: upgrade.Format, Tag: f.tag, Commit: f.service.target.Commit, Channel: "stable",
		MinimumSource: "v1.2.0", MinimumUpdater: upgrade.UpdaterProtocol, SourceSchema: 35, TargetSchema: 35,
		Artifacts: []upgrade.Artifact{
			{OS: "linux", Arch: "amd64", Size: int64(len(f.target)), SHA256: f.checksum, URL: upgrade.ReleaseURL(f.tag, upgrade.BundleAsset("amd64"))},
			{OS: "linux", Arch: "arm64", Size: int64(len(arm)), SHA256: hash(arm), URL: upgrade.ReleaseURL(f.tag, upgrade.BundleAsset("arm64"))},
		},
	}
	signed, err := upgrade.SignManifest(manifest, f.key)
	require.NoError(t, err)
	err = atomicWrite(filepath.Join(f.u.paths.CacheDir, upgrade.StagedBundleName), 0600, func(w io.Writer) error {
		return upgrade.WriteBundle(w, signed, bytes.NewReader(executable))
	})
	require.NoError(t, err)
}

func (f fixture) submit(t *testing.T) Job {
	t.Helper()
	job, err := f.u.Submit(f.tag, f.checksum, "admin")
	require.NoError(t, err)
	require.Equal(t, StateQueued, job.State)
	require.Regexp(t, idPattern, job.ID)
	return job
}

func (f fixture) status(t *testing.T, id, state string) *Job {
	t.Helper()
	status, err := f.u.Status()
	require.NoError(t, err)
	require.NotNil(t, status.Job)
	require.Equal(t, id, status.Job.ID)
	require.Equal(t, state, status.Job.State)
	return status.Job
}

func TestTransactionSuccessAndIdempotency(t *testing.T) {
	f := setupFixture(t)
	report, err := f.u.Preflight(t.Context(), f.tag, f.checksum)
	require.NoError(t, err)
	require.Equal(t, f.service.target, report.Target)
	require.Equal(t, f.service.orig, report.Source)
	require.Positive(t, report.RequiredBytes)
	job := f.submit(t)
	duplicate := f.submit(t)
	require.Equal(t, job.ID, duplicate.ID)
	require.NoError(t, f.u.RunPending(t.Context()))
	done := f.status(t, job.ID, StateSucceeded)
	require.NotNil(t, done.FinishedAt)
	require.Equal(t, []string{"prepare-stop", "stop-verified", "start-target", "observe-target"}, f.service.callOrder)
	require.NoError(t, f.u.CheckStart())
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.target, active)
	old, err := os.ReadFile(filepath.Join(f.u.jobDir(job.ID), sourceBinary))
	require.NoError(t, err)
	require.Equal(t, f.source, old)
	require.NoError(t, f.u.RecoverBeforeStart(t.Context()))
	require.NoError(t, f.u.RunPending(t.Context()))
	require.Len(t, f.service.callOrder, 4)
}

func TestConcurrentInstallationRequestsRunOneTransaction(t *testing.T) {
	f := setupFixture(t)
	const count = 12
	type result struct {
		job Job
		err error
	}
	start := make(chan struct{})
	results := make(chan result, count)
	for range count {
		go func() {
			<-start
			job, err := f.u.Submit(f.tag, f.checksum, "admin")
			results <- result{job, err}
		}()
	}
	close(start)
	var id string
	for range count {
		res := <-results
		require.NoError(t, res.err)
		if id == "" {
			id = res.job.ID
		}
		require.NotEmpty(t, id)
		require.Equal(t, id, res.job.ID)
	}
	_, err := f.u.Submit("v1.2.99", f.checksum, "admin")
	require.ErrorIs(t, err, ErrBusy)
	require.NoError(t, f.u.RunPending(t.Context()))
	f.status(t, id, StateSucceeded)
	require.Equal(t, []string{"prepare-stop", "stop-verified", "start-target", "observe-target"}, f.service.callOrder)
}

func TestTransactionRejectsUnsafeExecutablePermissionsBeforeStop(t *testing.T) {
	f := setupFixture(t)
	require.NoError(t, os.Chmod(f.u.paths.Executable, 0775))
	_, err := f.u.Preflight(t.Context(), f.tag, f.checksum)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "current executable must be protected")
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateFailed)
	require.Contains(t, result.Error, "current executable must be protected")
	require.Empty(t, f.service.callOrder)
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
}

func TestTransactionRejectsTamperedBundleBeforeMaintenance(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.writeBundle(t, append(bytes.Clone(f.target), 'x'))
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateFailed)
	require.Contains(t, result.Error, "checksum")
	require.Empty(t, f.service.callOrder)
}

func TestTransactionNeverSwitchesAfterUncleanSourceStop(t *testing.T) {
	f := setupFixture(t)
	f.service.stopError = errors.New("missing recorder shutdown receipt")
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateFailed)
	require.Contains(t, result.Error, "missing recorder shutdown receipt")
	require.Equal(t, []string{"prepare-stop", "stop-verified", "stop-recovery", "start-recovered", "observe-recovered"}, f.service.callOrder)
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
}

func TestTransactionRechecksSavedDatabaseSettingsAfterShutdown(t *testing.T) {
	f := setupFixture(t)
	const secret = "private-database-password"
	changed := fmt.Sprintf("storage:\n  root_dir: %q\n  database_driver: postgres\n  database_dsn: %q\n",
		f.u.paths.DataDir, "postgres://user:"+secret+"@remote.invalid/nvr")
	f.service.stopHook = func() error {
		return os.WriteFile(f.u.paths.Config, []byte(changed), 0600)
	}
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateFailed)
	require.Contains(t, result.Error, "managed local SQLite database")
	require.NotContains(t, result.Error, secret)
	require.NotContains(t, f.service.callOrder, "start-target")
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
}

func TestTransactionCancelsWhilePreflighting(t *testing.T) {
	f := setupFixture(t)
	entered := make(chan struct{})
	f.service.inspect = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	job := f.submit(t)
	done := make(chan error, 1)
	go func() { done <- f.u.RunPending(t.Context()) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("preflight did not start")
	}
	require.NoError(t, f.u.Cancel(job.ID))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("preflight was not canceled")
	}
	f.status(t, job.ID, StateCanceled)
	require.Empty(t, f.service.callOrder)
}

func TestTransactionRollsBackWithTrialRecording(t *testing.T) {
	f := setupFixture(t)
	f.service.startHook = func(ctx context.Context, identity Identity) error {
		if identity != f.service.target {
			return nil
		}
		if err := os.WriteFile(f.u.paths.Config, []byte("trial configuration"), 0600); err != nil {
			return err
		}
		if err := os.WriteFile(f.u.paths.Config+".encryption-key", []byte("trial key"), 0600); err != nil {
			return err
		}
		media := filepath.Join(f.u.paths.DataDir, "plan-only", "clip.mp4")
		if err := os.MkdirAll(filepath.Dir(media), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(media, []byte("clip"), 0600); err != nil {
			return err
		}
		conn, err := openSQLite(filepath.Join(f.u.paths.DataDir, databaseName), "rw")
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, "UPDATE settings SET value='trial'"); err != nil {
			return err
		}
		now := time.Now().UTC().Format("2006-01-02 15:04:05.999999999")
		_, err = conn.ExecContext(ctx, "INSERT INTO recordings(id,camera_id,stream_id,file_path,format,started_at,ended_at,file_size) VALUES('first','','plan-only',?,'h264',?,?,4)", media, now, now)
		return err
	}
	f.service.observeHook = func(_ context.Context, _ Identity, _ Baseline, trial bool) error {
		if trial {
			if err := os.Remove(f.u.paths.Executable); err != nil {
				return err
			}
			return errors.New("recording observation failed")
		}
		return nil
	}
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(t.Context()))
	result := f.status(t, job.ID, StateRolledBack)
	require.Contains(t, result.Error, "recording observation failed")
	require.Equal(t, 1, result.Recovered)
	require.FileExists(t, filepath.Join(f.u.jobDir(job.ID), trialBackup))
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
	config, err := os.ReadFile(f.u.paths.Config)
	require.NoError(t, err)
	require.Equal(t, f.sourceConfig, config)
	key, err := os.ReadFile(f.u.paths.Config + ".encryption-key")
	require.NoError(t, err)
	require.Equal(t, "original key\n", string(key))
	conn, err := openSQLite(filepath.Join(f.u.paths.DataDir, databaseName), "ro")
	require.NoError(t, err)
	defer conn.Close()
	var setting string
	require.NoError(t, conn.QueryRow("SELECT value FROM settings").Scan(&setting))
	require.Equal(t, "original", setting)
	var stream string
	require.NoError(t, conn.QueryRow("SELECT stream_id FROM recordings").Scan(&stream))
	require.Equal(t, "plan-only", stream)
	_, err = f.u.Submit(f.tag, f.checksum, "admin")
	require.ErrorIs(t, err, ErrInvalid)
	f.tag = "v1.2.10"
	f.target = fakeELF(62, "other executable at the same version")
	f.checksum = hash(f.target)
	f.writeBundle(t, f.target)
	_, err = f.u.Submit(f.tag, f.checksum, "admin")
	require.ErrorIs(t, err, ErrInvalid, "the normalized version remains rejected even after using another package")
}

func (f fixture) checkpoint(t *testing.T, job Job, state string) *transaction {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, f.u.ensureJobDir(job.ID))
	report, instance, err := f.u.inspectBundle(ctx, job.Tag, job.Digest, f.u.jobDir(job.ID), nil)
	require.NoError(t, err)
	tx := &transaction{Job: job, Instance: instance}
	tx.Source, tx.Target = &report.Source, &report.Target
	tx.RecoveryMounts = report.recoveryMounts
	tx.RecoveryFilesystems = report.recoveryFilesystems
	if state != StateStopping && state != StateBackingUp {
		tx.Snapshot, err = f.u.snapshot(ctx, tx)
		require.NoError(t, err)
		tx.Armed, tx.TrialSince = true, time.Now().UTC()
		require.NoError(t, os.WriteFile(f.u.paths.TrialFile, []byte(tx.ID+"\n"), 0644))
		if state != StateSwitching {
			require.NoError(t, f.u.activate(ctx, tx, newBinary, report.Target.SHA256))
			tx.TrialMayHaveRun = true
		}
		tx.Accepted = state == StateCommitting
	}
	require.NoError(t, f.u.update(tx, state))
	return tx
}

func TestTransactionRecoveryAcrossDurabilityBoundaries(t *testing.T) {
	for _, state := range []string{StateStopping, StateBackingUp, StateSwitching, StateStarting, StateValidating, StateCommitting} {
		t.Run(state, func(t *testing.T) {
			f := setupFixture(t)
			job := f.submit(t)
			ctx := t.Context()
			tx := f.checkpoint(t, job, state)
			machine, err := New(f.u.paths, f.service, "amd64", []ed25519.PublicKey{f.pub})
			require.NoError(t, err)
			if state != StateCommitting {
				require.Error(t, machine.CheckStart())
			}
			require.NoError(t, machine.RecoverBeforeStart(ctx), "boot recovery repairs disks without invoking systemd")
			require.Empty(t, f.service.callOrder)
			require.NoError(t, machine.CheckStart())
			require.NoFileExists(t, f.u.paths.TrialFile)
			data, err := os.ReadFile(f.u.paths.Executable)
			require.NoError(t, err)
			if state == StateCommitting {
				f.status(t, job.ID, StateSucceeded)
				require.Equal(t, f.target, data)
				return
			}
			f.status(t, job.ID, StateRollbackStarting)
			require.Equal(t, f.source, data)
			require.NoError(t, machine.RecoverLive(ctx))
			result := StateFailed
			if tx.Armed {
				result = StateRolledBack
			}
			f.status(t, job.ID, result)
		})
	}
}

func TestBootRollbackVerifiesSourceRecordingsBeforeCompletion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		observe error
		wantJob string
	}{
		{name: "source recordings resume", wantJob: StateRolledBack},
		{name: "source is ready but recording has not resumed", observe: errors.New("waiting for new decodable recording segments"), wantJob: StateRecoveryRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFixture(t)
			ctx := t.Context()
			job := f.submit(t)
			tx := f.checkpoint(t, job, StateValidating)
			capturedAt := time.Now().UTC()
			baseline := Baseline{InvocationID: tx.Instance.InvocationID, CapturedAt: capturedAt, Streams: []Recording{{
				StreamID: "camera", RecordingID: "last-source-clip", EndedAt: capturedAt.Add(-time.Second), SegmentSeconds: 180,
			}}}
			tx.Baseline = &baseline
			require.NoError(t, f.u.update(tx, StateValidating))

			require.NoError(t, f.u.RecoverBeforeStart(ctx))
			f.status(t, job.ID, StateRollbackStarting)
			require.Empty(t, f.service.callOrder)
			require.NoFileExists(t, f.u.paths.TrialFile)

			f.service.observeHook = func(ctx context.Context, identity Identity, got Baseline, trial bool) error {
				require.Equal(t, f.service.orig, identity)
				require.Equal(t, baseline, got)
				require.False(t, trial)
				deadline, ok := ctx.Deadline()
				require.True(t, ok)
				require.Greater(t, time.Until(deadline), serviceTimeout)
				return tc.observe
			}
			err := f.u.RecoverLive(ctx)
			if tc.observe == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrRecoveryRequired)
				require.ErrorContains(t, err, tc.observe.Error())
			}
			f.status(t, job.ID, tc.wantJob)
			require.Equal(t, []string{"start-recovered", "observe-recovered"}, f.service.callOrder)
		})
	}
}

func TestInstallRejectsMissingRecoveryMountsBeforeStopping(t *testing.T) {
	f := setupFixture(t)
	f.service.recoveryMounts = func(context.Context, []string) ([]string, error) {
		return nil, errors.New("the OTA recovery unit must require and start after srv-data.mount")
	}
	ctx := t.Context()
	_, err := f.u.Preflight(ctx, f.tag, f.checksum)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "srv-data.mount")
	job := f.submit(t)
	require.NoError(t, f.u.RunPending(ctx))
	require.Contains(t, f.status(t, job.ID, StateFailed).Error, "srv-data.mount")
	require.Empty(t, f.service.callOrder)
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)
}

func TestInterruptedInstallRechecksRecoveryMountsBeforeBootWrites(t *testing.T) {
	for _, phase := range []string{StateValidating, StateCommitting} {
		t.Run(phase, func(t *testing.T) {
			f := setupFixture(t)
			mounts := []string{"srv-recordings.mount"}
			f.service.recoveryMounts = func(_ context.Context, previous []string) ([]string, error) {
				require.Empty(t, previous)
				return mounts, nil
			}
			job := f.submit(t)
			f.checkpoint(t, job, phase)
			f.service.recoveryMounts = func(_ context.Context, previous []string) ([]string, error) {
				require.Equal(t, mounts, previous)
				return nil, errors.New("srv-recordings.mount is not mounted")
			}

			ctx := t.Context()
			reopened, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
			require.NoError(t, err)
			require.ErrorContains(t, reopened.RecoverBeforeStart(ctx), "srv-recordings.mount")
			if phase == StateCommitting {
				require.ErrorContains(t, reopened.CheckStart(), "srv-recordings.mount")
			}
			f.status(t, job.ID, phase)
			require.Empty(t, f.service.callOrder)
			require.FileExists(t, f.u.paths.TrialFile)
			active, err := os.ReadFile(f.u.paths.Executable)
			require.NoError(t, err)
			require.Equal(t, f.target, active)

			f.service.recoveryMounts = func(_ context.Context, previous []string) ([]string, error) {
				require.Equal(t, mounts, previous)
				return previous, nil
			}
			require.NoError(t, reopened.RecoverBeforeStart(ctx))
			if phase == StateCommitting {
				f.status(t, job.ID, StateSucceeded)
			} else {
				f.status(t, job.ID, StateRollbackStarting)
			}
			require.NoError(t, reopened.CheckStart())
		})
	}
}

func TestLiveRecoveryRechecksMountsAfterStopping(t *testing.T) {
	f := setupFixture(t)
	mounts := []string{"srv-recordings.mount"}
	f.service.recoveryMounts = func(context.Context, []string) ([]string, error) {
		return mounts, nil
	}
	job := f.submit(t)
	f.checkpoint(t, job, StateValidating)
	f.service.recoveryMounts = func(_ context.Context, previous []string) ([]string, error) {
		require.Equal(t, mounts, previous)
		if len(f.service.callOrder) != 0 {
			return nil, errors.New("srv-recordings.mount is not mounted")
		}
		return mounts, nil
	}

	ctx := t.Context()
	require.ErrorContains(t, f.u.RecoverLive(ctx), "srv-recordings.mount")
	f.status(t, job.ID, StateRollingBack)
	require.Equal(t, []string{"stop-recovery"}, f.service.callOrder)
	require.FileExists(t, f.u.paths.TrialFile)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.target, active)

	f.service.recoveryMounts = func(_ context.Context, previous []string) ([]string, error) {
		require.Equal(t, mounts, previous)
		return previous, nil
	}
	require.NoError(t, f.u.RecoverLive(ctx))
	f.status(t, job.ID, StateRolledBack)
}

func TestRecoveryReplaysRollbackAfterRestoringDatabase(t *testing.T) {
	f := setupFixture(t)
	ctx := t.Context()
	job := f.submit(t)
	tx := f.checkpoint(t, job, StateValidating)
	activeDatabase := filepath.Join(f.u.paths.DataDir, databaseName)
	db, err := openSQLite(activeDatabase, "rw")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "UPDATE settings SET value = 'trial'")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	require.NoError(t, f.u.update(tx, StateRollingBack))
	require.NoError(t, f.u.saveTrialDatabase(ctx, tx))
	require.NoError(t, f.u.restoreSnapshot(ctx, tx))
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.target, active)
	require.FileExists(t, f.u.paths.TrialFile)

	restarted, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
	require.NoError(t, err)
	require.Error(t, restarted.CheckStart())
	require.NoError(t, restarted.RecoverBeforeStart(ctx))
	f.status(t, job.ID, StateRollbackStarting)
	require.Empty(t, f.service.callOrder)
	require.NoError(t, restarted.CheckStart())
	require.NoFileExists(t, f.u.paths.TrialFile)
	active, err = os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.source, active)

	for path, want := range map[string]string{
		activeDatabase: "original", filepath.Join(f.u.jobDir(job.ID), trialBackup): "trial",
	} {
		db, err := openSQLite(path, "ro")
		require.NoError(t, err)
		var setting string
		err = db.QueryRowContext(ctx, "SELECT value FROM settings").Scan(&setting)
		require.NoError(t, db.Close())
		require.NoError(t, err)
		require.Equal(t, want, setting)
	}
	require.NoError(t, restarted.RecoverLive(ctx))
	f.status(t, job.ID, StateRolledBack)
}

func TestTransactionRebootsWithoutConvertingInterruptedPhasesToFailures(t *testing.T) {
	t.Run("preflight", func(t *testing.T) {
		f := setupFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.service.inspect = func(attempt context.Context) error {
			cancel()
			return attempt.Err()
		}
		job := f.submit(t)
		require.ErrorIs(t, f.u.RunPending(ctx), context.Canceled)
		f.status(t, job.ID, StatePreflight)
		require.NoError(t, f.u.RecoverBeforeStart(t.Context()))
		f.status(t, job.ID, StateQueued)
	})
	t.Run("commit", func(t *testing.T) {
		f := setupFixture(t)
		job := f.submit(t)
		tx := f.checkpoint(t, job, StateCommitting)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, f.u.commit(ctx, tx), context.Canceled)
		f.status(t, job.ID, StateCommitting)
		require.FileExists(t, f.u.paths.TrialFile)
		require.NoError(t, f.u.RecoverBeforeStart(t.Context()))
		f.status(t, job.ID, StateSucceeded)
		require.NoFileExists(t, f.u.paths.TrialFile)
	})
	for _, phase := range []string{"source startup", "source verification"} {
		t.Run(phase, func(t *testing.T) {
			f := setupFixture(t)
			job := f.submit(t)
			f.checkpoint(t, job, StateStarting)
			require.NoError(t, f.u.RecoverBeforeStart(t.Context()))
			f.status(t, job.ID, StateRollbackStarting)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			interrupt := func(attempt context.Context) error {
				cancel()
				return attempt.Err()
			}
			if phase == "source startup" {
				f.service.startHook = func(ctx context.Context, _ Identity) error { return interrupt(ctx) }
			} else {
				f.service.observeHook = func(ctx context.Context, _ Identity, _ Baseline, _ bool) error { return interrupt(ctx) }
			}
			require.ErrorIs(t, f.u.RecoverLive(ctx), context.Canceled)
			f.status(t, job.ID, StateRollbackStarting)
			require.NoError(t, f.u.CheckStart())
			f.service.startHook, f.service.observeHook = nil, nil
			require.NoError(t, f.u.RecoverLive(t.Context()))
			f.status(t, job.ID, StateRolledBack)
		})
	}
}

func TestTransactionRejectsSymlinkStageAndOrphanedMarker(t *testing.T) {
	f := setupFixture(t)
	path := filepath.Join(f.u.paths.CacheDir, upgrade.StagedBundleName)
	require.NoError(t, os.Rename(path, path+".test"))
	require.NoError(t, os.Symlink(path+".test", path))
	_, err := f.u.Submit(f.tag, f.checksum, "admin")
	require.ErrorIs(t, err, ErrInvalid)
	require.NoError(t, os.WriteFile(f.u.paths.TrialFile, []byte("unmatched\n"), 0644))
	require.ErrorIs(t, f.u.CheckStart(), ErrRecoveryRequired)
}

func TestSnapshotPreservesCommittedWALPages(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	ctx := t.Context()
	source := filepath.Join(root, "source.db")
	conn, err := openSQLite(source, "rwc")
	require.NoError(t, err)
	defer conn.Close()
	for _, sql := range []string{
		"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE schema_meta(key TEXT PRIMARY KEY,value TEXT)",
		"INSERT INTO schema_meta VALUES('schema_version','35')",
		"CREATE TABLE example(value TEXT)", "INSERT INTO example VALUES('committed in WAL')",
	} {
		_, err := conn.ExecContext(ctx, sql)
		require.NoError(t, err)
	}
	require.FileExists(t, source+"-wal")
	copyPath := filepath.Join(root, "verified.sqlite")
	require.NoError(t, snapshotSQLite(ctx, source, copyPath, 35))
	copyDB, err := openSQLite(copyPath, "ro")
	require.NoError(t, err)
	defer copyDB.Close()
	var got string
	require.NoError(t, copyDB.QueryRow("SELECT value FROM example").Scan(&got))
	require.Equal(t, "committed in WAL", got)
}

func TestTransactionFailureWithUnusableBackupBlocksStartup(t *testing.T) {
	f := setupFixture(t)
	var original []byte
	f.service.observeHook = func(_ context.Context, _ Identity, _ Baseline, trial bool) error {
		if !trial {
			return nil
		}
		state, err := f.u.journal()
		if err != nil {
			return err
		}
		snapshot := filepath.Join(f.u.jobDir(state.Current.ID), databaseBackup)
		original, err = os.ReadFile(snapshot)
		if err != nil {
			return err
		}
		if err := os.WriteFile(snapshot, []byte("broken backup"), 0600); err != nil {
			return err
		}
		return fmt.Errorf("target unhealthy")
	}
	job := f.submit(t)
	require.ErrorIs(t, f.u.RunPending(t.Context()), ErrRecoveryRequired)
	result := f.status(t, job.ID, StateRecoveryRequired)
	require.Contains(t, result.Error, "checksum")
	require.ErrorIs(t, f.u.CheckStart(), ErrRecoveryRequired)
	require.FileExists(t, filepath.Join(f.u.jobDir(job.ID), sourceBinary))
	require.FileExists(t, f.u.paths.TrialFile)
	require.NoError(t, os.WriteFile(filepath.Join(f.u.jobDir(job.ID), databaseBackup), original, 0600))
	f.service.callOrder = nil
	waitingForMount := errors.New("recovery storage is temporarily unavailable")
	f.service.recoveryMounts = func(context.Context, []string) ([]string, error) {
		return nil, waitingForMount
	}
	require.ErrorIs(t, f.u.RecoverManuallyBeforeStart(t.Context()), waitingForMount)
	f.status(t, job.ID, StateRollingBack)
	require.ErrorIs(t, f.u.CheckStart(), ErrRecoveryRequired)
	require.FileExists(t, f.u.paths.TrialFile)
	require.Empty(t, f.service.callOrder)

	f.service.recoveryMounts = nil
	resumed, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
	require.NoError(t, err)
	require.NoError(t, resumed.RecoverManuallyBeforeStart(t.Context()))
	f.status(t, job.ID, StateRollbackStarting)
	require.NoError(t, resumed.RecoverManuallyBeforeStart(t.Context()), "a lost response at rollback_starting stays retryable")
	require.Empty(t, f.service.callOrder)
	require.NoError(t, resumed.CheckStart())
	require.NoError(t, resumed.RecoverLive(t.Context()))
	f.status(t, job.ID, StateRolledBack)
	require.NoError(t, resumed.RecoverManuallyBeforeStart(t.Context()))
	require.Equal(t, []string{"start-recovered", "observe-recovered"}, f.service.callOrder)
	state, err := resumed.journal()
	require.NoError(t, err)
	require.True(t, state.rejected(job.Tag, job.Digest))
}

func TestManualRecoveryResumesCommitAndAllowsCompletedRetry(t *testing.T) {
	f := setupFixture(t)
	job := f.submit(t)
	f.checkpoint(t, job, StateCommitting)
	resumed, err := New(f.u.paths, f.service, f.u.arch, []ed25519.PublicKey{f.pub})
	require.NoError(t, err)

	require.NoError(t, resumed.RecoverManuallyBeforeStart(t.Context()))
	f.status(t, job.ID, StateSucceeded)
	require.NoFileExists(t, f.u.paths.TrialFile)
	require.NoError(t, resumed.RecoverManuallyBeforeStart(t.Context()), "a lost response after commit stays retryable")
	require.Empty(t, f.service.callOrder)
	active, err := os.ReadFile(f.u.paths.Executable)
	require.NoError(t, err)
	require.Equal(t, f.target, active)
	state, err := resumed.journal()
	require.NoError(t, err)
	require.Equal(t, job.ID, state.LastGoodSnapshot)
	require.False(t, state.rejected(job.Tag, job.Digest))

	require.NoError(t, os.WriteFile(f.u.paths.TrialFile, []byte(job.ID+"\n"), 0644))
	require.ErrorIs(t, resumed.RecoverManuallyBeforeStart(t.Context()), ErrRecoveryRequired)
	require.FileExists(t, f.u.paths.TrialFile, "the terminal no-op must not clear a stray trial marker")
}

func TestManualRecoveryRejectsTasksOutsideRecovery(t *testing.T) {
	for _, phase := range []string{"no task", StateQueued, StatePreflight, StateStopping, StateBackingUp,
		StateSwitching, StateStarting, StateValidating, StateCanceled, StateFailed} {
		t.Run(phase, func(t *testing.T) {
			f := setupFixture(t)
			switch phase {
			case "no task":
			case StateQueued:
				f.submit(t)
			case StatePreflight, StateCanceled, StateFailed:
				job := f.submit(t)
				require.NoError(t, f.u.update(&transaction{Job: job}, phase))
			default:
				f.checkpoint(t, f.submit(t), phase)
			}
			require.ErrorIs(t, f.u.RecoverManuallyBeforeStart(t.Context()), ErrUnknown)
			require.Empty(t, f.service.callOrder)
		})
	}
}
