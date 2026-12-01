// Package otaupdate coordinates the independent application update transaction.
package otaupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lalmax-pro/lalmax-nvr/internal/fsusage"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

const (
	sourceBinary       = "source.bin"
	newBinary          = "target.bin"
	preparationTimeout = 3 * time.Minute
	serviceTimeout     = 120 * time.Second
	snapshotTimeout    = 30 * time.Minute
	minimumFreeSpace   = 16 << 20
	markerFreeSpace    = 4096
	historyLimit       = 32
)

var errRecoveryMountChanged = errors.New("filesystems changed while stopping NVR for OTA recovery")

// Paths is supplied by the local service operator. The RPC client can select
// only a manifest tag and executable digest from the fixed cache.
type Paths struct {
	StateDir, CacheDir, Executable, Config, DataDir, EncryptionKey, MediaConfig, TrialFile string
}

type Service interface {
	Inspect(context.Context) (Instance, error)
	InspectServing(context.Context) (Instance, error)
	RecoveryMounts(context.Context, []string) ([]string, error)
	RecoveryFilesystems() (map[string]recoveryFilesystem, error)
	PrepareStop(context.Context, Instance) (Baseline, error)
	Stop(context.Context, Instance, bool) error
	Start(context.Context) error
	Observe(context.Context, Identity, Baseline, bool) error
}

type Updater struct {
	paths     Paths
	service   Service
	arch      string
	keys      []ed25519.PublicKey
	diskSpace func(string) (fsusage.Space, error)

	preflightMu     sync.Mutex
	preflightID     string
	preflightCancel context.CancelFunc
}

type Preflight struct {
	Source              Identity `json:"source"`
	Target              Identity `json:"target"`
	RequiredBytes       uint64   `json:"required_bytes"`
	StateFreeBytes      uint64   `json:"state_free_bytes"`
	BinaryFreeBytes     uint64   `json:"binary_free_bytes"`
	DataFreeBytes       uint64   `json:"data_free_bytes"`
	recoveryMounts      []string
	recoveryFilesystems map[string]recoveryFilesystem
}

func New(paths Paths, service Service, arch string, keys []ed25519.PublicKey) (*Updater, error) {
	if service == nil || (arch != "amd64" && arch != "arm64") || len(keys) == 0 {
		return nil, errors.New("updater requires a systemd service, supported Linux architecture and trusted release keys")
	}
	for _, key := range keys {
		if len(key) != ed25519.PublicKeySize {
			return nil, errors.New("invalid updater release key")
		}
	}
	for _, path := range []string{paths.StateDir, paths.CacheDir, paths.Executable, paths.Config, paths.DataDir, paths.TrialFile} {
		if !canonicalPath(path) {
			return nil, errors.New("updater paths must be canonical and absolute")
		}
	}
	for _, path := range []string{paths.MediaConfig, paths.EncryptionKey} {
		if path != "" && !canonicalPath(path) {
			return nil, errors.New("optional updater file paths must be canonical and absolute")
		}
	}
	directories := []string{paths.StateDir, paths.CacheDir, paths.DataDir}
	for a, path := range directories {
		for b, other := range directories {
			if a != b && pathContains(path, other) {
				return nil, errors.New("updater state, cache and configured data root must be separate")
			}
		}
		for _, file := range []string{paths.Executable, paths.TrialFile} {
			if pathContains(path, file) {
				return nil, errors.New("installed binary and trial marker must be outside updater state, cache and media data")
			}
		}
	}
	configPaths := []string{paths.Config, paths.MediaConfig, paths.EncryptionKey, paths.Config + ".target", paths.Config + ".encryption-key"}
	for _, path := range configPaths {
		if path != "" && (pathContains(paths.StateDir, path) || pathContains(paths.CacheDir, path) ||
			path == paths.Executable || path == paths.TrialFile) {
			return nil, errors.New("application configuration must be separate from executable and updater state")
		}
	}
	if paths.Executable == paths.TrialFile {
		return nil, errors.New("installed binary and trial marker must be separate")
	}
	if err := checkDirectory(paths.StateDir, true); err != nil {
		return nil, err
	}
	// The cache is only needed to prepare a new transaction. The startup
	// gate and recovery use files already copied into protected state.
	for _, dir := range []string{paths.DataDir, filepath.Dir(paths.Config)} {
		if err := checkDirectory(dir, false); err != nil {
			return nil, err
		}
	}
	for _, dir := range []string{filepath.Dir(paths.Executable), filepath.Dir(paths.TrialFile)} {
		if err := checkProtectedDirectory(dir); err != nil {
			return nil, err
		}
	}
	return &Updater{paths: paths, service: service, arch: arch, keys: keys, diskSpace: fsusage.MeasurePath}, nil
}

func checkProtectedDirectory(path string) error {
	if err := checkDirectory(path, false); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	owner, _, _, err := statMetadata(info)
	if err != nil || owner.UID != os.Geteuid() || owner.Mode&0022 != 0 {
		return fmt.Errorf("updater must own non-writable-by-others directory %s", path)
	}
	return nil
}

func (u *Updater) jobDir(id string) string {
	return filepath.Join(u.paths.StateDir, "jobs", id)
}

func (u *Updater) ensureJobDir(id string) error {
	dir := u.jobDir(id)
	if err := makeDirectory(filepath.Dir(dir)); err != nil {
		return err
	}
	return makeDirectory(dir)
}

func (u *Updater) stage(tag, digest string) (*os.File, upgrade.Manifest, upgrade.Artifact, error) {
	if !digestPattern.MatchString(digest) {
		return nil, upgrade.Manifest{}, upgrade.Artifact{}, fmt.Errorf("%w: expected executable SHA-256", ErrInvalid)
	}
	if err := checkDirectory(u.paths.CacheDir, false); err != nil {
		return nil, upgrade.Manifest{}, upgrade.Artifact{}, fmt.Errorf("%w: prepared bundle is unavailable because the update cache is unavailable", ErrInvalid)
	}
	file, err := openRegular(filepath.Join(u.paths.CacheDir, upgrade.StagedBundleName))
	if err != nil {
		return nil, upgrade.Manifest{}, upgrade.Artifact{}, fmt.Errorf("%w: prepared bundle is unavailable", ErrInvalid)
	}
	ok := false
	defer func() {
		if !ok {
			file.Close()
		}
	}()
	payload, err := upgrade.ReadBundleManifest(file)
	if err != nil {
		return nil, upgrade.Manifest{}, upgrade.Artifact{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	manifest, err := upgrade.VerifyManifest(payload, u.keys)
	if err != nil {
		return nil, upgrade.Manifest{}, upgrade.Artifact{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	artifact, found := manifest.ArtifactFor("linux", u.arch)
	if !found || manifest.Tag != tag || artifact.SHA256 != digest {
		return nil, upgrade.Manifest{}, upgrade.Artifact{}, fmt.Errorf("%w: prepared bundle does not match the confirmed release", ErrInvalid)
	}
	ok = true
	return file, manifest, artifact, nil
}

func (u *Updater) Submit(tag, digest, actor string) (Job, error) {
	if actor == "" || len(actor) > 256 || strings.ContainsFunc(actor, unicode.IsControl) {
		return Job{}, fmt.Errorf("%w: invalid update actor", ErrInvalid)
	}
	var job Job
	err := u.mutateJournal(func(state *journal) error {
		current := state.Current
		if current != nil {
			if current.State == StateRecoveryRequired {
				return ErrRecoveryRequired
			}
			if current.Digest == digest && current.Tag == tag &&
				(!current.Terminal() || current.State == StateSucceeded) {
				job = current.Job
				return errUnchanged
			}
			if !current.Terminal() {
				return ErrBusy
			}
		}
		if state.rejected(tag, digest) {
			return fmt.Errorf("%w: this release failed an earlier installation", ErrInvalid)
		}
		file, manifest, _, err := u.stage(tag, digest)
		if err != nil {
			return err
		}
		file.Close()
		if current != nil {
			state.addHistory(current.Job)
		}
		now := time.Now().UTC()
		job = Job{ID: rand.Text(), Tag: tag, Digest: digest, Actor: actor, Channel: manifest.Channel, State: StateQueued, CreatedAt: now, UpdatedAt: now}
		state.Current = &transaction{Job: job}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return job, nil
	}
	if err == nil {
		slog.Info("application update queued", "task", job.ID, "actor", job.Actor, "target_version", job.Tag)
	}
	return job, err
}

func (j *journal) addHistory(job Job) {
	if j.History == nil {
		j.History = make(map[string]Job)
	}
	// The most recent job retains its recording baseline. Historical jobs
	// keep the result and audit identity without duplicating the stream list.
	job.Baseline = nil
	j.History[job.ID] = job
	if len(j.History) > historyLimit {
		keys := make([]string, 0, len(j.History))
		for id := range j.History {
			keys = append(keys, id)
		}
		sort.Slice(keys, func(i, k int) bool { return j.History[keys[i]].CreatedAt.Before(j.History[keys[k]].CreatedAt) })
		delete(j.History, keys[0])
	}
}

func (u *Updater) Preflight(ctx context.Context, tag, digest string) (Preflight, error) {
	state, err := u.journal()
	if err != nil {
		return Preflight{}, err
	}
	if current := state.Current; current != nil {
		if current.State == StateRecoveryRequired {
			return Preflight{}, ErrRecoveryRequired
		}
		if !current.Terminal() {
			return Preflight{}, ErrBusy
		}
	}
	if state.rejected(tag, digest) {
		return Preflight{}, fmt.Errorf("%w: this release failed an earlier installation", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, preparationTimeout)
	defer cancel()
	report, _, err := u.inspectBundle(ctx, tag, digest, "", nil)
	return report, err
}

func (u *Updater) inspectBundle(ctx context.Context, tag, digest, jobDir string, tx *transaction) (Preflight, Instance, error) {
	pack, manifest, artifact, err := u.stage(tag, digest)
	if err != nil {
		return Preflight{}, Instance{}, err
	}
	defer pack.Close()
	instance, err := u.service.Inspect(ctx)
	if err != nil {
		return Preflight{}, Instance{}, fmt.Errorf("inspect running service: %w", err)
	}
	if instance.InvocationID == "" || instance.PID <= 0 || !digestPattern.MatchString(instance.SHA256) {
		return Preflight{}, Instance{}, fmt.Errorf("%w: cannot resolve the running service identity", ErrInvalid)
	}
	if err := upgrade.ValidateCompatibility(instance.Version, instance.Schema, manifest); err != nil {
		return Preflight{}, Instance{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	files, cleanupThreshold, err := u.sourceFiles(instance)
	if err != nil {
		return Preflight{}, Instance{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	mounts, filesystems, err := u.verifyRecoveryStorage(ctx, tx)
	if err != nil {
		return Preflight{}, Instance{}, fmt.Errorf("%w: verify recovery mount dependencies: %v", ErrInvalid, err)
	}
	report, err := u.storagePreflight(files, uint64(artifact.Size), cleanupThreshold, false)
	if err != nil {
		return Preflight{}, Instance{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	report.Source = instance.Identity
	report.recoveryMounts = mounts
	report.recoveryFilesystems = filesystems
	report.Target = Identity{Version: manifest.Tag, Commit: manifest.Commit, SHA256: artifact.SHA256, Schema: manifest.TargetSchema}

	capture := func(w io.Writer) error {
		input := contextReader{ctx, io.LimitReader(pack, artifact.Size+1)}
		n, checksum, err := upgrade.BinaryDigest(io.TeeReader(input, w), u.arch)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if n != artifact.Size || checksum != artifact.SHA256 {
			return fmt.Errorf("%w: staged bundle checksum or size mismatch", ErrInvalid)
		}
		return ctx.Err()
	}
	oldPath := ""
	if jobDir == "" {
		err = capture(io.Discard)
	} else {
		err = atomicWrite(filepath.Join(jobDir, newBinary), privateFile, capture)
		oldPath = filepath.Join(jobDir, sourceBinary)
	}
	if err != nil {
		return Preflight{}, Instance{}, err
	}
	if _, err := copyChecked(ctx, u.paths.Executable, oldPath, upgrade.MaxBinarySize, instance.SHA256, privateOwner()); err != nil {
		return Preflight{}, Instance{}, fmt.Errorf("verify current executable for recovery: %w", err)
	}
	return report, instance, nil
}

func (u *Updater) storagePreflight(files []backupFile, target uint64, cleanupThreshold int, binariesStaged bool) (Preflight, error) {
	if target == 0 || target > upgrade.MaxBinarySize {
		return Preflight{}, errors.New("target executable size exceeds update limits")
	}
	var current backupFile
	current.Path, current.Name, current.Required = u.paths.Executable, "executable", true
	if err := inspectBackupFile(&current); err != nil {
		return Preflight{}, err
	}
	if current.Size < 1 || current.Size > upgrade.MaxBinarySize || current.Owner.Mode&0111 == 0 ||
		current.Owner.Mode&0022 != 0 || current.Owner.UID != os.Geteuid() {
		return Preflight{}, errors.New("current executable must be protected, executable and owned by the updater")
	}

	type diskNeed struct {
		path     string
		label    string
		required uint64
		space    fsusage.Space
	}
	// Reserve space for copying and verifying both binaries, building the
	// SQLite snapshots, replacing files during rollback, and creating the
	// trial marker. Several paths may be on one filesystem.
	stateDisk := diskNeed{path: u.paths.StateDir, label: "updater state", required: minimumFreeSpace}
	if !binariesStaged {
		stateDisk.required += uint64(current.Size) + target
	}
	dataDisk := diskNeed{path: u.paths.DataDir, label: "database and recordings", required: minimumFreeSpace}
	binaryDisk := diskNeed{path: filepath.Dir(u.paths.Executable), label: "executable", required: target + uint64(current.Size) + minimumFreeSpace}
	markerDisk := diskNeed{path: filepath.Dir(u.paths.TrialFile), label: "trial marker", required: markerFreeSpace}
	diskNeeds := []*diskNeed{&stateDisk, &binaryDisk, &dataDisk, &markerDisk}
	for _, file := range files {
		if err := inspectBackupFile(&file); err != nil {
			return Preflight{}, err
		}
		size := uint64(file.Size)
		if file.Name == databaseBackup {
			for _, suffix := range []string{"-wal", "-journal"} {
				metadata := backupFile{Name: databaseBackup + suffix, Path: file.Path + suffix}
				if err := inspectBackupFile(&metadata); err != nil {
					return Preflight{}, err
				}
				size += uint64(metadata.Size)
			}
			if size > maxDatabaseBytes {
				return Preflight{}, errors.New("database exceeds supported snapshot size")
			}
			stateDisk.required += 4 * size
			dataDisk.required += 2 * size
		} else {
			if size > maxConfigBytes {
				return Preflight{}, errors.New("configuration exceeds supported snapshot size")
			}
			stateDisk.required += size
			diskNeeds = append(diskNeeds, &diskNeed{path: filepath.Dir(file.Path), label: file.Name + " destination", required: size})
		}
	}
	required := make(map[fsusage.PoolID]uint64)
	var total uint64
	for _, need := range diskNeeds {
		space, err := u.diskSpace(need.path)
		if err != nil {
			return Preflight{}, fmt.Errorf("inspect %s disk: %w", need.label, err)
		}
		if space.ReadOnly {
			return Preflight{}, fmt.Errorf("inspect %s disk: filesystem is read-only", need.label)
		}
		need.space = space
		required[space.Pool] += need.required
		total += need.required
	}
	for _, need := range diskNeeds {
		if need.space.Available < required[need.space.Pool] {
			return Preflight{}, fmt.Errorf("insufficient space on the %s filesystem", need.label)
		}
	}
	reserve := upgrade.RecordingDiskReserve(dataDisk.space.Total, cleanupThreshold)
	remaining := dataDisk.space.Available - required[dataDisk.space.Pool]
	if remaining < reserve {
		return Preflight{}, fmt.Errorf("insufficient free space on the recording filesystem to stay below the disk usage limit during update (need %d more bytes)", reserve-remaining)
	}
	return Preflight{
		RequiredBytes: total, StateFreeBytes: stateDisk.space.Available,
		BinaryFreeBytes: binaryDisk.space.Available, DataFreeBytes: dataDisk.space.Available,
	}, nil
}

func (u *Updater) runLock() (*os.File, error) {
	return acquireLock(filepath.Join(u.paths.StateDir, "execution.lock"), true)
}

func (u *Updater) RunPending(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := u.runLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := u.journal()
	if err != nil {
		return err
	}
	tx := state.Current
	if tx == nil || tx.Terminal() {
		return nil
	}
	defer u.pruneJobs(ctx)
	if tx.State != StateQueued {
		return u.recoverLocked(ctx, true, "")
	}
	// Staging and installation can spend the same recording disk space.
	// Keep the task cancelable while staging owns the cache directory lock.
	cacheLock, err := upgrade.LockCache(u.paths.CacheDir)
	if errors.Is(err, upgrade.ErrBusy) {
		return nil
	}
	if err != nil {
		return u.failPreflight(tx, err)
	}
	defer cacheLock.Close()
	mounts, filesystems, err := u.verifyRecoveryStorage(ctx, tx)
	if err != nil {
		return u.failPreflight(tx, fmt.Errorf("verify filesystems before staging the update: %w", err))
	}
	tx.RecoveryMounts, tx.RecoveryFilesystems = mounts, filesystems
	if err := u.update(tx, StatePreflight); err != nil {
		return canceledOK(err)
	}
	if err := u.ensureJobDir(tx.ID); err != nil {
		return u.failPreflight(tx, err)
	}
	pctx, done := u.preflightContext(ctx, tx.ID)
	current, err := u.journal()
	if err != nil || current.Current == nil || current.Current.ID != tx.ID || current.Current.State != StatePreflight {
		done()
		return err
	}
	report, instance, err := u.inspectBundle(pctx, tx.Tag, tx.Digest, u.jobDir(tx.ID), tx)
	done()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return u.failPreflight(tx, err)
	}
	tx.Instance, tx.Source, tx.Target = instance, &report.Source, &report.Target
	tx.RecoveryMounts = report.recoveryMounts
	tx.RecoveryFilesystems = report.recoveryFilesystems

	// Persist the original identity before maintenance can affect that
	// instance. Cancellation and the maintenance transition share the lock.
	if err := u.update(tx, StateStopping); err != nil {
		return canceledOK(err)
	}
	if err := u.install(ctx, tx); err != nil {
		slog.Error("application update stopped", "task", tx.ID, "phase", tx.State, "error", err)
		if ctx.Err() != nil {
			return err
		}
		return u.recoverLocked(ctx, true, err.Error())
	}
	return nil
}

func canceledOK(err error) error {
	if errors.Is(err, errAbandoned) {
		return nil
	}
	return err
}

func (u *Updater) failPreflight(tx *transaction, cause error) error {
	tx.Error = cause.Error()
	if err := u.update(tx, StateFailed); err != nil {
		return canceledOK(err)
	}
	slog.Warn("application update preflight failed", "task", tx.ID, "error", cause)
	return nil
}

func (u *Updater) install(ctx context.Context, tx *transaction) error {
	stopCtx, done := context.WithTimeout(ctx, serviceTimeout)
	defer done()
	baseline, err := u.service.PrepareStop(stopCtx, tx.Instance)
	if err == nil && (baseline.InvocationID != tx.Instance.InvocationID || baseline.CapturedAt.IsZero() || len(baseline.Streams) > 4096) {
		err = errors.New("invalid recording baseline from running NVR")
	}
	if err != nil {
		cause := fmt.Errorf("prepare the source service for shutdown: %w", err)
		// Leave the original invocation alone when it is serving or has
		// switched databases outside OTA maintenance.
		current, inspectErr := u.service.InspectServing(stopCtx)
		if inspectErr == nil && current.sameSourceBeforeStop(tx.Instance) && ctx.Err() == nil {
			return u.failPreflight(tx, cause)
		}
		return cause
	}
	tx.Baseline = &baseline
	if err := u.update(tx, StateStopping); err != nil {
		return err
	}
	err = u.service.Stop(stopCtx, tx.Instance, true)
	done()
	if err != nil {
		return fmt.Errorf("drain and stop the source service: %w", err)
	}
	if _, _, err := u.verifyRecoveryStorage(ctx, tx); err != nil {
		return fmt.Errorf("verify filesystems before OTA snapshot: %w", err)
	}
	if err := u.update(tx, StateBackingUp); err != nil {
		return err
	}
	backupCtx, done := context.WithTimeout(ctx, snapshotTimeout)
	tx.Snapshot, err = u.snapshot(backupCtx, tx)
	done()
	if err != nil {
		return fmt.Errorf("snapshot stopped instance: %w", err)
	}
	if _, err := copyChecked(ctx, u.paths.Executable, "", upgrade.MaxBinarySize, tx.Source.SHA256, ownership{}); err != nil {
		return fmt.Errorf("current executable changed before switching: %w", err)
	}
	if _, _, err := u.verifyRecoveryStorage(ctx, tx); err != nil {
		return fmt.Errorf("verify filesystems before OTA switch: %w", err)
	}

	// The durable arm is written before the marker and before touching the
	// active executable. Any uncertainty from this point restores snapshots.
	tx.Armed, tx.TrialSince = true, time.Now().UTC()
	if err := u.update(tx, StateSwitching); err != nil {
		return err
	}
	if err := atomicWrite(u.paths.TrialFile, 0644, func(w io.Writer) error {
		_, err := io.WriteString(w, tx.ID+"\n")
		return err
	}); err != nil {
		return err
	}
	if err := u.activate(ctx, tx, newBinary, tx.Target.SHA256); err != nil {
		return fmt.Errorf("activate new executable: %w", err)
	}
	tx.TrialMayHaveRun = true
	if err := u.update(tx, StateStarting); err != nil {
		return err
	}
	if err := u.start(ctx); err != nil {
		return fmt.Errorf("start new service: %w", err)
	}
	if err := u.update(tx, StateValidating); err != nil {
		return err
	}
	observeCtx, done := context.WithTimeout(ctx, observationBudget(baseline))
	err = u.service.Observe(observeCtx, *tx.Target, baseline, true)
	done()
	if err != nil {
		return fmt.Errorf("verify new service and recording: %w", err)
	}
	if _, _, err := u.verifyRecoveryStorage(ctx, tx); err != nil {
		return fmt.Errorf("verify filesystems before OTA commit: %w", err)
	}

	tx.Accepted = true
	return u.commit(ctx, tx)
}

func observationBudget(baseline Baseline) time.Duration {
	interval := 0
	for _, stream := range baseline.Streams {
		if stream.SegmentSeconds > interval {
			interval = stream.SegmentSeconds
		}
	}
	return 3*time.Minute + time.Duration(2*min(interval, 1800))*time.Second
}

func (u *Updater) activate(ctx context.Context, tx *transaction, name, checksum string) error {
	_, err := copyChecked(ctx, filepath.Join(u.jobDir(tx.ID), name), u.paths.Executable,
		upgrade.MaxBinarySize, checksum, ownership{UID: -1, GID: -1, Mode: 0755})
	return err
}

func (u *Updater) start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, serviceTimeout)
	defer cancel()
	return u.service.Start(ctx)
}

func (u *Updater) commit(ctx context.Context, tx *transaction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A resumed decision can be visible after a journal rename even if its
	// directory sync failed. Persist it again before ordinary writes can
	// resume, so a later reboot cannot interpret them as part of a trial.
	if err := u.update(tx, StateCommitting); err != nil {
		return err
	}
	if _, err := copyChecked(ctx, u.paths.Executable, "", upgrade.MaxBinarySize, tx.Target.SHA256, ownership{}); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return u.requireRecovery(tx, fmt.Errorf("verify committed executable: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unlinkDurable(u.paths.TrialFile); err != nil {
		return u.requireRecovery(tx, fmt.Errorf("remove completed trial marker: %w", err))
	}
	return u.update(tx, StateSucceeded)
}

func (u *Updater) RecoverBeforeStart(ctx context.Context) error {
	return u.recover(ctx, false)
}

func (u *Updater) RecoverLive(ctx context.Context) error {
	return u.recover(ctx, true)
}

// RecoverManuallyBeforeStart retries a failed recovery or resumes a durable
// recovery phase. The caller must establish that the service is stopped.
func (u *Updater) RecoverManuallyBeforeStart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := u.runLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := u.journal()
	if err != nil {
		return err
	}
	tx := state.Current
	if tx == nil {
		return ErrUnknown
	}
	switch tx.State {
	case StateRecoveryRequired:
		tx.FinishedAt = nil
		phase := StateRollingBack
		if tx.Accepted {
			phase = StateCommitting
		} else if tx.Restored {
			phase = StateRollbackStarting
		}
		if err := u.update(tx, phase); err != nil {
			return err
		}
	case StateRollingBack, StateCommitting, StateRollbackStarting:
		// Keep the recovery decision already recorded by the updater.
	case StateSucceeded, StateRolledBack:
		return u.noTrialMarker()
	case StateFailed:
		if tx.Restored {
			return u.noTrialMarker()
		}
		return ErrUnknown
	default:
		return ErrUnknown
	}
	return u.recoverLocked(ctx, false, "")
}

func (u *Updater) recover(ctx context.Context, start bool) error {
	lock, err := u.runLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	defer u.pruneJobs(ctx)
	return u.recoverLocked(ctx, start, "")
}

func (u *Updater) recoverLocked(ctx context.Context, start bool, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	state, err := u.journal()
	if err != nil {
		return err
	}
	tx := state.Current
	if tx == nil || tx.State == StateQueued {
		return u.noTrialMarker()
	}
	switch tx.State {
	case StatePreflight:
		if err := u.noTrialMarker(); err != nil {
			return err
		}
		return u.update(tx, StateQueued)
	case StateRecoveryRequired:
		return ErrRecoveryRequired
	}
	if tx.Terminal() {
		return u.noTrialMarker()
	}
	mounts, filesystems, err := u.verifyRecoveryStorage(ctx, tx)
	if err != nil {
		return fmt.Errorf("verify filesystems before OTA recovery: %w", err)
	}
	tx.RecoveryMounts = mounts
	tx.RecoveryFilesystems = filesystems
	if tx.State == StateCommitting {
		return u.commit(ctx, tx)
	}
	if tx.Error == "" {
		if reason == "" {
			reason = "Updater interrupted during " + tx.State + "."
		}
		tx.Error = reason
	}
	// The stop command is issued only after the shutdown baseline was
	// persisted. A daemon crash before that boundary must not interrupt the
	// exact source invocation if it is still serving or switching databases
	// outside OTA maintenance.
	if start && tx.State == StateStopping && !tx.Armed && tx.Baseline == nil {
		inspectCtx, done := context.WithTimeout(ctx, serviceTimeout)
		current, inspectErr := u.service.InspectServing(inspectCtx)
		done()
		if err := ctx.Err(); err != nil {
			return err
		}
		if inspectErr == nil && current.sameSourceBeforeStop(tx.Instance) {
			if err := u.noTrialMarker(); err != nil {
				return u.requireRecovery(tx, err)
			}
			return u.update(tx, StateFailed)
		}
	}
	if !tx.Restored {
		if err := u.restore(ctx, tx, start); err != nil {
			if ctx.Err() != nil || errors.Is(err, errRecoveryMountChanged) {
				return err
			}
			return u.requireRecovery(tx, err)
		}
	}
	if !start {
		// systemd can start the verified source only after this one-shot exits.
		return nil
	}
	if err := u.start(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return u.requireRecovery(tx, fmt.Errorf("restart the known-good service: %w", err))
	}
	baseline := Baseline{InvocationID: tx.Instance.InvocationID}
	if tx.Baseline != nil {
		baseline = *tx.Baseline
	}
	verifyCtx, done := context.WithTimeout(ctx, observationBudget(baseline))
	err = u.service.Observe(verifyCtx, *tx.Source, baseline, false)
	done()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return u.requireRecovery(tx, fmt.Errorf("verify recovered service and recording: %w", err))
	}
	result := StateFailed
	if tx.Armed {
		result = StateRolledBack
	}
	return u.update(tx, result)
}

func (u *Updater) restore(ctx context.Context, tx *transaction, stop bool) error {
	if tx.State == StateStarting || tx.State == StateValidating {
		tx.TrialMayHaveRun = true
	}
	if err := u.update(tx, StateRollingBack); err != nil {
		return err
	}
	if stop {
		stopCtx, done := context.WithTimeout(ctx, serviceTimeout)
		err := u.service.Stop(stopCtx, Instance{}, false)
		done()
		if err != nil {
			return fmt.Errorf("cannot establish an inactive service for recovery: %w", err)
		}
		if _, _, err := u.verifyRecoveryStorage(ctx, tx); err != nil {
			return fmt.Errorf("%w: %w", errRecoveryMountChanged, err)
		}
	}
	if tx.Armed {
		backupCtx, done := context.WithTimeout(ctx, snapshotTimeout)
		defer done()
		if _, err := copyChecked(backupCtx, filepath.Join(u.jobDir(tx.ID), sourceBinary), "",
			upgrade.MaxBinarySize, tx.Source.SHA256, ownership{}); err != nil {
			return fmt.Errorf("verify retained old executable: %w", err)
		}
		if err := u.saveTrialDatabase(backupCtx, tx); err != nil {
			return err
		}
		if err := u.restoreSnapshot(backupCtx, tx); err != nil {
			return err
		}
		if err := u.activate(ctx, tx, sourceBinary, tx.Source.SHA256); err != nil {
			return fmt.Errorf("restore verified source executable: %w", err)
		}
	} else if _, err := copyChecked(ctx, u.paths.Executable, "", upgrade.MaxBinarySize, tx.Source.SHA256, ownership{}); err != nil {
		return fmt.Errorf("previous executable no longer matches the known-good instance: %w", err)
	}
	if err := unlinkDurable(u.paths.TrialFile); err != nil {
		return err
	}
	tx.Restored = true
	return u.update(tx, StateRollbackStarting)
}

func (u *Updater) saveTrialDatabase(ctx context.Context, tx *transaction) error {
	if tx.TrialCaptured {
		return nil
	}
	// Capture the trial index once the target could have started, even if its
	// installed executable is now missing or damaged. The digest fallback
	// handles existing journals that reached rollback before this flag existed.
	capture := tx.TrialMayHaveRun
	if !capture {
		active, err := copyChecked(ctx, u.paths.Executable, "", upgrade.MaxBinarySize, "", ownership{})
		capture = err != nil || active != tx.Source.SHA256
	}
	if capture {
		source := filepath.Join(u.paths.DataDir, databaseName)
		target := filepath.Join(u.jobDir(tx.ID), trialBackup)
		if err := snapshotSQLite(ctx, source, target, tx.Target.Schema); err != nil {
			slog.Warn("could not preserve trial recording index", "task", tx.ID, "error", err)
			tx.Warning = "The latest trial recording index could not be saved. Recording files remain on disk."
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tx.TrialCaptured = true
	return u.update(tx, StateRollingBack)
}

func (u *Updater) requireRecovery(tx *transaction, cause error) error {
	slog.Error("application update requires operator recovery",
		"task", tx.ID, "error", cause, "executable", u.paths.Executable, "task_directory", u.jobDir(tx.ID),
		"operator_action", "Preserve the task directory. Stop the configured NVR and updater services. "+
			"Correct the reported fault and run the installed updater with retry-recovery and the same --config option. "+
			"After it succeeds, restart the recovery unit and start the NVR service.")
	if tx.Error == "" {
		tx.Error = cause.Error()
	} else {
		tx.Error += "; recovery failed: " + cause.Error()
	}
	if err := u.update(tx, StateRecoveryRequired); err != nil {
		return errors.Join(ErrRecoveryRequired, cause, err)
	}
	return errors.Join(ErrRecoveryRequired, cause)
}

// CheckStart gates systemd startup during persistent update phases. The boot
// recovery unit resolves unfinished switches before this command is invoked.
func (u *Updater) CheckStart() error {
	state, err := u.journal()
	if err != nil {
		return err
	}
	tx := state.Current
	if tx == nil {
		return u.noTrialMarker()
	}
	var checksum string
	switch tx.State {
	case StateQueued, StatePreflight, StateCanceled, StateFailed, StateSucceeded, StateRolledBack:
		return u.noTrialMarker()
	case StateStarting, StateValidating:
		lock, err := u.runLock()
		if err == nil {
			lock.Close()
			return ErrRecoveryRequired
		}
		if !errors.Is(err, ErrBusy) {
			return err
		}
		marker, err := readSmallFile(u.paths.TrialFile, 128)
		if err != nil || strings.TrimSpace(string(marker)) != tx.ID {
			return ErrRecoveryRequired
		}
		checksum = tx.Target.SHA256
	case StateCommitting:
		checksum = tx.Target.SHA256
	case StateRollbackStarting:
		if !tx.Restored {
			return ErrRecoveryRequired
		}
		if err := u.noTrialMarker(); err != nil {
			return err
		}
		checksum = tx.Source.SHA256
	default:
		return ErrRecoveryRequired
	}
	ctx, done := context.WithTimeout(context.Background(), serviceTimeout)
	defer done()
	if _, _, err := u.verifyRecoveryStorage(ctx, tx); err != nil {
		return fmt.Errorf("verify filesystems before NVR startup: %w", err)
	}
	_, err = copyChecked(ctx, u.paths.Executable, "", upgrade.MaxBinarySize, checksum, ownership{})
	return err
}

func (u *Updater) noTrialMarker() error {
	_, err := os.Lstat(u.paths.TrialFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: trial marker has no active journal entry", ErrRecoveryRequired)
}

func (u *Updater) pruneJobs(ctx context.Context) {
	state, err := u.journal()
	if err != nil || state.Current == nil || state.Current.State == StateRecoveryRequired ||
		len(state.Current.RecoveryFilesystems) == 0 || ctx.Err() != nil {
		return
	}
	if _, _, err := u.verifyRecoveryStorage(ctx, state.Current); err != nil {
		return
	}
	dir := filepath.Dir(u.jobDir(state.Current.ID))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		id := entry.Name()
		keepCurrent := id == state.Current.ID && state.Current.State != StateCanceled &&
			(state.Current.State != StateFailed || state.Current.Armed)
		if idPattern.MatchString(id) && !keepCurrent && id != state.LastGoodSnapshot && !state.Retained[id] {
			if err := os.RemoveAll(filepath.Join(dir, id)); err != nil {
				slog.Warn("could not prune old OTA files", "task", id, "error", err)
			}
		}
	}
}
