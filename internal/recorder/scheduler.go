package recorder

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/recording"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"go.opentelemetry.io/otel/attribute"
)

var schedLogger = slog.Default().With("component", "recording-scheduler")

// RecordingScheduler reconciles recording plans with record tasks.
// A task runs only when the stream is in lalmax and a plan (or an event
// window) wants it written to disk. Device registration is not an input.
type RecordingScheduler struct {
	db      storage.RecordingStateRepository
	planner *RecordingPlanner
	tasks   *TaskManager

	mu               sync.Mutex
	stopCh           chan struct{}
	done             chan struct{}
	kick             chan struct{}
	alive            func(ctx context.Context) ([]string, error)
	eventActive      func(streamID string) bool
	deviceEvent      func(streamID, cameraID string) bool
	sourceReconciler func(ctx context.Context, desired map[string]bool, eventActive func(string) bool) bool
	// writeSwitch owns disk writing for a stream that is already in lalmax.
	// handled suppresses starting a separate task; retry requests a bounded recheck.
	writeSwitch func(ctx context.Context, streamID string, want bool) (handled, retry bool)
}

func NewRecordingScheduler(db storage.RecordingStateRepository) *RecordingScheduler {
	return &RecordingScheduler{
		db:     db,
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
		kick:   make(chan struct{}, 1),
	}
}

// SetPlanner supplies the desired recording state.
func (s *RecordingScheduler) SetPlanner(p *RecordingPlanner) {
	s.mu.Lock()
	s.planner = p
	s.mu.Unlock()
}

// SetTasks wires the record-task owner. Without it the scheduler does nothing.
func (s *RecordingScheduler) SetTasks(t *TaskManager) {
	s.mu.Lock()
	s.tasks = t
	s.mu.Unlock()
}

// SetAliveStreams supplies the stream IDs currently present in lalmax.
func (s *RecordingScheduler) SetAliveStreams(fn func(ctx context.Context) ([]string, error)) {
	s.mu.Lock()
	s.alive = fn
	s.mu.Unlock()
}

// SetEventActive reports streams whose event window should keep a task running.
func (s *RecordingScheduler) SetEventActive(fn func(streamID string) bool) {
	s.mu.Lock()
	s.eventActive = fn
	s.mu.Unlock()
}

// SetDeviceEventActive evaluates the window for the exact writer owner.
func (s *RecordingScheduler) SetDeviceEventActive(fn func(string, string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deviceEvent = fn
}

type eventBindingKey struct{}
type eventBinding struct{ camera, revision string }

// EventBindingMatches fences both group and task writers. Continuous plans
// carry no event decision and remain scoped to the stream.
func EventBindingMatches(ctx context.Context, camera, revision string) bool {
	b, ok := ctx.Value(eventBindingKey{}).(eventBinding)
	return !ok || b.camera == camera && b.revision == revision
}

// SetWriteSwitch flips disk writing for streams the group recorder already subscribes to.
// A true return tells the scheduler not to start a second record task for that stream.
func (s *RecordingScheduler) SetWriteSwitch(fn func(context.Context, string, bool) (bool, bool)) {
	s.mu.Lock()
	s.writeSwitch = fn
	s.mu.Unlock()
}

// SetSourceReconciler wires external HLS sources whose streams must be started
// before the recorder can observe them. It returns true when a source was
// started and the scheduler should check stream liveness again shortly.
func (s *RecordingScheduler) SetSourceReconciler(fn func(context.Context, map[string]bool, func(string) bool) bool) {
	s.mu.Lock()
	s.sourceReconciler = fn
	s.mu.Unlock()
}

// Start begins the scheduler loop. It reconciles immediately, then every 30 seconds.
func (s *RecordingScheduler) Start(ctx context.Context) {
	go s.run(ctx)
}

// ReconcileNow asks the loop to reconcile without waiting for the next tick.
func (s *RecordingScheduler) ReconcileNow() {
	if s == nil {
		return
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *RecordingScheduler) Stop() {
	close(s.stopCh)
	<-s.done
}

func (s *RecordingScheduler) run(ctx context.Context) {
	defer close(s.done)

	schedLogger.Info("recording scheduler started")
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	var retryTimer *time.Timer
	var retryC <-chan time.Time
	retryDelay := time.Second
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	reconcile := func() {
		if !s.check(ctx) {
			if retryTimer != nil {
				retryTimer.Stop()
			}
			retryC = nil
			retryDelay = time.Second
			return
		}
		if retryC == nil {
			if retryTimer == nil {
				retryTimer = time.NewTimer(retryDelay)
			} else {
				retryTimer.Reset(retryDelay)
			}
			retryC = retryTimer.C
		}
	}
	reconcile()

	for {
		select {
		case <-s.stopCh:
			schedLogger.Info("recording scheduler stopped")
			return
		case <-ctx.Done():
			schedLogger.Info("recording scheduler stopped (context cancelled)")
			return
		case <-ticker.C:
			reconcile()
		case <-s.kick:
			// A new plan or stream event deserves a prompt retry even if a
			// different stream has already reached the backoff ceiling.
			if retryTimer != nil {
				retryTimer.Stop()
			}
			retryC = nil
			retryDelay = time.Second
			reconcile()
		case <-retryC:
			retryC = nil
			retryDelay *= 2
			if retryDelay > 30*time.Second {
				retryDelay = 30 * time.Second
			}
			reconcile()
		}
	}
}

// check reports whether a codec or a writer handoff is still pending.
func (s *RecordingScheduler) check(ctx context.Context) bool {
	ctx, span := observability.StartBusinessSpan(ctx, "recording.scheduler.reconcile")
	var checkErr error
	defer func() { observability.EndBusinessSpan(span, checkErr) }()

	s.mu.Lock()
	planner := s.planner
	tasks := s.tasks
	aliveFn := s.alive
	eventActive := s.eventActive
	deviceEvent := s.deviceEvent
	sourceReconciler := s.sourceReconciler
	writeSwitch := s.writeSwitch
	s.mu.Unlock()

	if tasks == nil {
		return false
	}
	// Pin instances before reading plans and publisher state: a stale scan
	// is never authority to stop a task created during either remote read.
	tasks.mu.Lock()
	running := maps.Clone(tasks.tasks)
	tasks.mu.Unlock()
	if planner != nil {
		if err := planner.Refresh(ctx); err != nil {
			schedLogger.Error("failed to refresh recording plans", "error", err)
			checkErr = err
			return false
		}
	}
	desired, err := s.desiredState(ctx, planner)
	if err != nil {
		schedLogger.Error("failed to get desired recording state", "error", err)
		checkErr = err
		return false
	}
	if sourceReconciler != nil && sourceReconciler(ctx, desired, eventActive) {
		time.AfterFunc(time.Second, s.ReconcileNow)
	}

	aliveKnown := false
	aliveSet := map[string]bool{}
	if aliveFn != nil {
		ids, err := aliveFn(ctx)
		if err != nil {
			schedLogger.Error("failed to list lalmax streams", "error", err)
			checkErr = err
		} else {
			aliveKnown = true
			for _, id := range ids {
				if id != "" {
					aliveSet[id] = true
				}
			}
		}
	}

	span.SetAttributes(
		attribute.Int("nvr.recording.desired_stream_count", len(desired)),
		attribute.Int("nvr.media.alive_stream_count", len(aliveSet)),
		attribute.Int("nvr.recording.running_task_count", len(running)),
	)

	streams := make(map[string]bool, len(aliveSet)+len(running))
	for id := range aliveSet {
		streams[id] = false
	}
	for id := range running {
		streams[id] = true
	}

	retry := false
	for id, taskRunning := range streams {
		if tasks.Recorder(id) != running[id] {
			retry = true
			continue
		}
		state := recording.StreamUnknown
		if aliveKnown {
			state = recording.StreamDown
			if aliveSet[id] {
				state = recording.StreamLive
			}
		}
		in := recording.Input{
			Stream: state, PlanActive: desired[id], TaskRunning: taskRunning,
			ExplicitDerived: taskRunning && tasks.IsExplicitDerived(id),
		}
		writeCtx := ctx
		if !in.PlanActive && state != recording.StreamDown && (deviceEvent != nil || eventActive != nil) {
			owner := tasks.streamOwner(id)
			if deviceEvent != nil {
				in.EventActive = deviceEvent(id, owner.CameraID)
			} else {
				in.EventActive = eventActive(id)
			}
			writeCtx = context.WithValue(ctx, eventBindingKey{}, eventBinding{owner.CameraID, owner.BindingRevision})
			current := tasks.streamOwner(id)
			if !EventBindingMatches(writeCtx, current.CameraID, current.BindingRevision) {
				retry = true
				continue
			}
		}
		d := recording.Decide(in)
		handled := false
		if d.UpdateGroup && writeSwitch != nil {
			var pending bool
			handled, pending = writeSwitch(writeCtx, id, d.GroupWrites)
			retry = retry || pending
		}
		ensure := d.EnsureTask
		if d.GroupWrites && !handled && taskRunning && !in.ExplicitDerived {
			changed, err := tasks.retireStaleOwner(ctx, id)
			if err != nil {
				schedLogger.Warn("record task owner handoff pending", "stream_id", id, "error", err)
				retry = true
				continue
			}
			ensure = ensure || changed
		}
		if ensure && !handled {
			if err := tasks.Ensure(writeCtx, id); err != nil {
				schedLogger.Debug("record task ensure failed", "stream_id", id, "error", err)
				if errors.Is(err, ErrStreamCodecNotReady) || errors.Is(err, errEventRebound) {
					retry = true
				}
			}
		}

		var reason string
		switch d.StopTask {
		case recording.PublisherDown:
			reason = ReasonStreamDown
		case recording.RecordingInactive:
			reason = ReasonPlanInactive
		}
		if reason != "" && running[id] != nil {
			if err := tasks.stop(ctx, id, reason, running[id]); err != nil {
				schedLogger.Debug("record task stop failed", "stream_id", id, "reason", reason, "error", err)
			}
		}
	}
	return retry
}

func (s *RecordingScheduler) desiredState(ctx context.Context, planner *RecordingPlanner) (map[string]bool, error) {
	if planner != nil {
		return planner.Desired(), nil
	}
	if s.db == nil {
		return nil, nil
	}
	return s.db.DesiredRecordingStreams(ctx)
}
