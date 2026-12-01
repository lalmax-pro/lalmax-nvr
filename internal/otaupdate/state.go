package otaupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	StateQueued           = "queued"
	StatePreflight        = "preflight"
	StateStopping         = "stopping"
	StateBackingUp        = "backing_up"
	StateSwitching        = "switching"
	StateStarting         = "starting"
	StateValidating       = "validating"
	StateCommitting       = "committing"
	StateSucceeded        = "succeeded"
	StateRollingBack      = "rolling_back"
	StateRollbackStarting = "rollback_starting"
	StateRolledBack       = "rolled_back"
	StateFailed           = "failed"
	StateCanceled         = "canceled"
	StateRecoveryRequired = "recovery_required"
)

var (
	ErrBusy             = errors.New("an update task is already running")
	ErrInvalid          = errors.New("invalid or incompatible update")
	ErrUnknown          = errors.New("unknown update task")
	ErrTooLate          = errors.New("this update task can no longer be canceled")
	ErrRecoveryRequired = errors.New("operator recovery is required")
	errAbandoned        = errors.New("update task was canceled")
	errUnchanged        = errors.New("existing transaction")
	idPattern           = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	digestPattern       = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type Identity struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	SHA256  string `json:"sha256"`
	Schema  int    `json:"schema"`
}

// Instance is a running NVR confirmed by the systemd adapter and the app probe.
type Instance struct {
	Identity
	InvocationID, Config, DataDir, Database, Media string
	MediaConfig, EncryptionKey                     string
	PID                                            int
	databaseTransition                             bool
}

// sameSourceBeforeStop compares the original process and executable. A live
// database transition can change the schema and driver while it is still
// the same invocation and has never entered OTA maintenance.
func (i Instance) sameSourceBeforeStop(source Instance) bool {
	if i.databaseTransition {
		i.databaseTransition = false
		i.Database, i.Schema = source.Database, source.Schema
	}
	return i == source
}

type Recording struct {
	StreamID       string    `json:"stream_id"`
	RecordingID    string    `json:"recording_id"`
	EndedAt        time.Time `json:"ended_at"`
	SegmentSeconds int       `json:"segment_seconds"`
}

type Baseline struct {
	CapturedAt   time.Time   `json:"captured_at"`
	InvocationID string      `json:"invocation_id"`
	Streams      []Recording `json:"streams,omitempty"`
}

type Status struct {
	Available bool `json:"available"`
	Job       *Job `json:"job,omitempty"`
}

type Job struct {
	ID         string     `json:"id"`
	Tag        string     `json:"tag"`
	Digest     string     `json:"digest"`
	Actor      string     `json:"actor"`
	Channel    string     `json:"channel"`
	State      string     `json:"state"`
	Error      string     `json:"error,omitempty"`
	Warning    string     `json:"warning,omitempty"`
	Source     *Identity  `json:"source,omitempty"`
	Target     *Identity  `json:"target,omitempty"`
	Baseline   *Baseline  `json:"baseline,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Recovered  int        `json:"recovered_recordings,omitempty"`
}

func (j Job) Terminal() bool {
	switch j.State {
	case StateSucceeded, StateRolledBack, StateFailed, StateCanceled, StateRecoveryRequired:
		return true
	}
	return false
}

type transaction struct {
	Job
	Instance            Instance                      `json:"source_instance"`
	Armed               bool                          `json:"switch_armed"`
	Accepted            bool                          `json:"target_accepted"`
	Restored            bool                          `json:"restored"`
	TrialMayHaveRun     bool                          `json:"trial_may_have_run"`
	TrialCaptured       bool                          `json:"trial_captured"`
	TrialSince          time.Time                     `json:"trial_since,omitzero"`
	Snapshot            []backupFile                  `json:"snapshot,omitempty"`
	RecoveryMounts      []string                      `json:"recovery_mounts"`
	RecoveryFilesystems map[string]recoveryFilesystem `json:"recovery_filesystems,omitempty"`
}

type recoveryFilesystem struct {
	Type       string `json:"type"`
	Identity   string `json:"identity"`
	MountRoot  string `json:"mount_root"`
	MountPoint string `json:"mount_point"`
}

type journal struct {
	Format           int             `json:"format"`
	LastGoodSnapshot string          `json:"last_good_snapshot,omitempty"`
	Current          *transaction    `json:"current,omitempty"`
	Rejected         map[string]bool `json:"rejected,omitempty"`
	RejectedVersions map[string]bool `json:"rejected_versions,omitempty"`
	History          map[string]Job  `json:"history,omitempty"`
	Retained         map[string]bool `json:"retained_snapshots,omitempty"`
}

const maxJournalBytes = 4 << 20

func (u *Updater) journal() (*journal, error) {
	path := filepath.Join(u.paths.StateDir, "state.json")
	file, err := openRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return &journal{Format: 1}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open updater state: %w", err)
	}
	defer file.Close()
	if err := validatePrivateStateFile(file); err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || info.Size() > maxJournalBytes {
		return nil, errors.New("invalid updater state size")
	}
	dec := json.NewDecoder(io.LimitReader(file, maxJournalBytes))
	dec.DisallowUnknownFields()
	var value journal
	if err := dec.Decode(&value); err != nil || dec.Decode(new(any)) != io.EOF || value.Format != 1 {
		return nil, errors.New("invalid updater state")
	}
	if tx := value.Current; tx != nil {
		if !idPattern.MatchString(tx.ID) || !digestPattern.MatchString(tx.Digest) {
			return nil, errors.New("invalid task identity in updater state")
		}
		if err := u.validateTransaction(tx); err != nil {
			return nil, err
		}
	}
	return &value, nil
}

func (u *Updater) validateTransaction(tx *transaction) error {
	switch tx.State {
	case StateQueued, StatePreflight, StateCanceled, StateFailed:
		// These can be recorded before reading the source service.
	case StateStopping, StateBackingUp, StateSwitching, StateStarting, StateValidating, StateCommitting,
		StateSucceeded, StateRollingBack, StateRollbackStarting, StateRolledBack, StateRecoveryRequired:
		if tx.Source == nil || tx.Target == nil || !digestPattern.MatchString(tx.Source.SHA256) || tx.Target.SHA256 != tx.Digest {
			return errors.New("incomplete source or target identity in updater state")
		}
	default:
		return errors.New("unknown phase in updater state")
	}
	if tx.Armed && (len(tx.Snapshot) == 0 || tx.TrialSince.IsZero()) {
		return errors.New("missing snapshot metadata in active updater state")
	}
	if tx.Accepted && !tx.Armed {
		return errors.New("target acceptance has no durable backup")
	}
	return nil
}

func (u *Updater) mutateJournal(fn func(*journal) error) error {
	lock, err := acquireLock(filepath.Join(u.paths.StateDir, "state.lock"), false)
	if err != nil {
		return err
	}
	defer lock.Close()
	value, err := u.journal()
	if err != nil {
		return err
	}
	if err := fn(value); err != nil {
		return err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(encoded) > maxJournalBytes {
		return errors.New("updater transaction exceeds journal size limit")
	}
	return atomicWrite(filepath.Join(u.paths.StateDir, "state.json"), privateFile, func(w io.Writer) error {
		_, err := w.Write(encoded)
		return err
	})
}

func (u *Updater) update(tx *transaction, state string) error {
	err := u.mutateJournal(func(j *journal) error {
		if j.Current == nil || j.Current.ID != tx.ID {
			return ErrUnknown
		}
		if j.Current.State == StateCanceled {
			return errAbandoned
		}
		tx.State = state
		tx.UpdatedAt = time.Now().UTC()
		if tx.Terminal() {
			tx.FinishedAt = &tx.UpdatedAt
		}
		if tx.State == StateRolledBack || (tx.State == StateRecoveryRequired && tx.Armed) {
			if j.Rejected == nil {
				j.Rejected = make(map[string]bool)
			}
			j.Rejected[tx.Digest] = true
			if j.RejectedVersions == nil {
				j.RejectedVersions = make(map[string]bool)
			}
			j.RejectedVersions[releaseVersionKey(tx.Tag)] = true
		}
		if state == StateSucceeded {
			j.LastGoodSnapshot = tx.ID
		}
		if tx.Terminal() && tx.Warning != "" && tx.Armed {
			if j.Retained == nil {
				j.Retained = make(map[string]bool)
			}
			j.Retained[tx.ID] = true
		}
		j.Current = tx
		return nil
	})
	if err == nil && tx.Terminal() {
		recordJobOutcome(tx.Job)
	}
	return err
}

func releaseVersionKey(tag string) string {
	return strings.TrimLeft(tag, "vV")
}

func (j *journal) rejected(tag, digest string) bool {
	return j.Rejected[digest] || j.RejectedVersions[releaseVersionKey(tag)]
}

func recordJobOutcome(job Job) {
	source := ""
	if job.Source != nil {
		source = job.Source.Version
	}
	slog.Info("application update outcome", "task", job.ID, "actor", job.Actor, "channel", job.Channel,
		"source_version", source, "target_version", job.Tag, "state", job.State,
		"duration_ms", job.UpdatedAt.Sub(job.CreatedAt).Milliseconds(), "error", job.Error,
		"warning", job.Warning, "recordings_recovered", job.Recovered)
}

func (u *Updater) Status() (Status, error) {
	j, err := u.journal()
	if err != nil {
		return Status{}, err
	}
	status := Status{Available: true}
	if j.Current != nil {
		status.Job = &j.Current.Job
		status.Available = status.Job.State != StateRecoveryRequired
	}
	return status, nil
}

func (u *Updater) Lookup(id string) (Job, error) {
	if !idPattern.MatchString(id) {
		return Job{}, ErrUnknown
	}
	j, err := u.journal()
	if err != nil {
		return Job{}, err
	}
	if j.Current != nil && j.Current.ID == id {
		return j.Current.Job, nil
	}
	if job, ok := j.History[id]; ok {
		return job, nil
	}
	return Job{}, ErrUnknown
}

func (u *Updater) Cancel(id string) error {
	var canceled bool
	var job Job
	err := u.mutateJournal(func(j *journal) error {
		tx := j.Current
		if tx == nil || tx.ID != id {
			return ErrUnknown
		}
		switch tx.State {
		case StateCanceled:
			return errAbandoned
		case StateQueued, StatePreflight:
			now := time.Now().UTC()
			tx.State, tx.UpdatedAt, tx.FinishedAt = StateCanceled, now, &now
			canceled = true
			job = tx.Job
			return nil
		default:
			return ErrTooLate
		}
	})
	if errors.Is(err, errAbandoned) {
		return nil
	}
	if err == nil && canceled {
		recordJobOutcome(job)
		u.preflightMu.Lock()
		if u.preflightID == id && u.preflightCancel != nil {
			u.preflightCancel()
		}
		u.preflightMu.Unlock()
	}
	return err
}

func (u *Updater) preflightContext(ctx context.Context, id string) (context.Context, func()) {
	u.preflightMu.Lock()
	defer u.preflightMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, preparationTimeout)
	u.preflightID, u.preflightCancel = id, cancel
	return ctx, func() {
		cancel()
		u.preflightMu.Lock()
		defer u.preflightMu.Unlock()
		if u.preflightID == id {
			u.preflightID, u.preflightCancel = "", nil
		}
	}
}
