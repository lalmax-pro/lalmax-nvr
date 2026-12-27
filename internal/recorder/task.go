package recorder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/recording"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"go.opentelemetry.io/otel/attribute"
)

var taskLogger = slog.Default().With("component", "record-task")

// ErrStreamCodecNotReady means the live stream has not exposed a video codec yet.
var ErrStreamCodecNotReady = errors.New("stream video codec not ready")

const (
	ReasonPlanInactive  = "plan_inactive"
	ReasonDeviceRemoved = "device_removed"
	ReasonDeviceStopped = "device_stopped"
	ReasonStreamDown    = "stream_down"
	ReasonUnbind        = "unbind"
	ReasonGroupHandoff  = "group_handoff"
	ReasonShutdown      = "shutdown"
)

// StreamOwner describes who a record task writes as.
type StreamOwner struct {
	BindingRevision string
	CameraID        string
	Name            string
	Encoding        string
	AudioEnabled    bool
	RTSPURL         string
}

// StreamOwnerFunc resolves a stream to a recording owner. CameraID may equal StreamID for plan-only streams.
type StreamOwnerFunc func(streamID string) StreamOwner

// TaskManager owns in-process record tasks keyed by stream_id.
// A task exists only while a plan (or event window) wants the stream written to disk.
type TaskManager struct {
	recordingEngine config.RecordingEngine
	recordingRoute  string
	allowVideoOnly  bool
	profiles        map[string]config.RecordingProfile
	engine          media.Engine
	store           SegmentStore
	db              RecordingDB
	metrics         *metrics.Metrics
	eventBus        *event.EventBus
	segmentDur      time.Duration
	ownerOf         StreamOwnerFunc
	sourceTime      func(context.Context, string) (bool, error)
	shouldRec       func(streamID string) bool
	playURL         func(ctx context.Context, streamID string) string
	planMode        func(streamID string) (string, bool)
	adaptEvery      func(streamID string) time.Duration
	skip            func(streamID string) bool
	onStart         func(streamID string, rec model.Recorder)
	onStop          func(streamID string, rec model.Recorder)

	mu              sync.Mutex
	tasks           map[string]model.Recorder
	explicitDerived map[string]bool // operator-owned derived recording tasks
	transitions     map[string]*taskTransition
	notifications   map[string][]taskNotification
}

// A transition reserves one stream through construction/start or through the
// end of Stop. The result is immutable once done is closed.
type taskTransition struct {
	done     chan struct{}
	stopping bool
	rec      model.Recorder
	err      error
}

func (t *taskTransition) wait(ctx context.Context) error {
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type taskNotification struct {
	hook func(string, model.Recorder)
	rec  model.Recorder
}

func NewTaskManager(engine media.Engine, store SegmentStore, db RecordingDB, m *metrics.Metrics, bus *event.EventBus, segmentDur time.Duration) *TaskManager {
	if segmentDur <= 0 {
		segmentDur = DefaultSegmentDur
	}
	return &TaskManager{
		engine:          engine,
		store:           store,
		db:              db,
		metrics:         m,
		eventBus:        bus,
		segmentDur:      segmentDur,
		tasks:           make(map[string]model.Recorder),
		explicitDerived: make(map[string]bool),
		transitions:     make(map[string]*taskTransition),
		notifications:   make(map[string][]taskNotification),
	}
}

func (m *TaskManager) SetOwnerFunc(fn StreamOwnerFunc) {
	m.mu.Lock()
	m.ownerOf = fn
	m.mu.Unlock()
}

// SetSourceTimePolicy opts specific in-process streams into a shared source clock.
func (m *TaskManager) SetSourceTimePolicy(fn func(context.Context, string) (bool, error)) {
	m.mu.Lock()
	m.sourceTime = fn
	m.mu.Unlock()
}

func (m *TaskManager) SetShouldRecord(fn func(streamID string) bool) {
	m.mu.Lock()
	m.shouldRec = fn
	m.mu.Unlock()
}

// SetPlayURL supplies the RTSP loopback used when in-process frames are unavailable.
func (m *TaskManager) SetPlayURL(fn func(ctx context.Context, streamID string) string) {
	m.mu.Lock()
	m.playURL = fn
	m.mu.Unlock()
}

// SetPlanMode supplies the recording mode for a stream (adaptive gate, etc.).
func (m *TaskManager) SetPlanMode(fn func(streamID string) (string, bool)) {
	m.mu.Lock()
	m.planMode = fn
	m.mu.Unlock()
}

// SetAdaptiveInterval supplies the calm-state keyframe interval for adaptive plans.
func (m *TaskManager) SetAdaptiveInterval(fn func(streamID string) time.Duration) {
	m.mu.Lock()
	m.adaptEvery = fn
	m.mu.Unlock()
}

// SetSkip reports streams this manager must not record (MJPEG, Xiaomi, timelapse).
func (m *TaskManager) SetSkip(fn func(streamID string) bool) {
	m.mu.Lock()
	m.skip = fn
	m.mu.Unlock()
}

// SetLifecycleHooks observes completed task starts and stops. Notifications
// run in transition order per stream, outside the lifecycle reservation and
// manager mutex. A hook can call back into the manager; any notifications it
// causes for the same stream are delivered after the current hook returns.
// A notification describes its recorder, not necessarily the current task.
func (m *TaskManager) SetLifecycleHooks(onStart, onStop func(streamID string, rec model.Recorder)) {
	m.mu.Lock()
	m.onStart = onStart
	m.onStop = onStop
	m.mu.Unlock()
}

// Ensure starts a record task for streamID if one is not already running.
func (m *TaskManager) Ensure(ctx context.Context, streamID string) error {
	return m.ensure(ctx, streamID, false)
}

// EnsureDerived starts recording for an already-authorized derived stream.
// It bypasses the automatic-recording skip predicate but still uses the normal
// recorder lifecycle and duplicate-task protection.
func (m *TaskManager) EnsureDerived(ctx context.Context, streamID string) error {
	return m.ensure(ctx, streamID, true)
}

func (m *TaskManager) ensure(ctx context.Context, streamID string, explicitDerived bool) (retErr error) {
	if m == nil {
		return fmt.Errorf("record task manager not configured")
	}
	streamID = strings.TrimSpace(streamID)
	if strings.HasPrefix(streamID, "jt-playback-") {
		return nil
	}
	ctx, span := observability.StartBusinessSpan(ctx, "recording.task.ensure",
		attribute.String("nvr.stream.id", streamID),
	)
	defer func() { observability.EndBusinessSpan(span, retErr) }()
	if streamID == "" {
		return fmt.Errorf("stream ID is required")
	}
	if media.IsSubStreamID(streamID) {
		return nil
	}

	var transition *taskTransition
	var skip func(string) bool
	for {
		m.mu.Lock()
		if busy := m.transitions[streamID]; busy != nil {
			m.mu.Unlock()
			if err := busy.wait(ctx); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			continue
		}
		if current := m.tasks[streamID]; current != nil {
			if explicitDerived && !m.explicitDerived[streamID] && m.db != nil {
				// A plan writer cannot gain derived provenance by flipping a flag.
				// Validate before retiring it and fence the exact generation.
				m.mu.Unlock()
				if _, err := readDerived(ctx, m.db, m.streamOwner(streamID).CameraID, streamID); err != nil {
					return err
				}
				if err := m.stop(ctx, streamID, "derived_handoff", current); err != nil {
					return err
				}
				continue
			}
			if explicitDerived {
				m.explicitDerived[streamID] = true
			}
			m.mu.Unlock()
			return nil
		}
		transition = &taskTransition{done: make(chan struct{})}
		m.transitions[streamID] = transition
		skip = m.skip
		m.mu.Unlock()
		break
	}

	// Publish the transition before checking ownership. A simultaneous group
	// handoff either sees this transition or has already made Ensure ineligible.
	// Do not call skip with m.mu held: it consults the camera manager.
	if !explicitDerived && skip != nil && skip(streamID) {
		m.mu.Lock()
		m.finishTransitionLocked(streamID, transition, nil, nil)
		m.mu.Unlock()
		return nil
	}

	rec, err := m.startRecorder(ctx, streamID, explicitDerived)
	m.mu.Lock()
	drain := false
	if err == nil {
		m.tasks[streamID] = rec
		if explicitDerived {
			m.explicitDerived[streamID] = true
		}
		if m.metrics != nil {
			m.metrics.ActiveCameras.Inc()
		}
		drain = m.enqueueNotificationLocked(streamID, m.onStart, rec)
	}
	m.finishTransitionLocked(streamID, transition, rec, err)
	m.mu.Unlock()
	if drain {
		m.drainNotifications(streamID)
	}
	if err == nil {
		taskLogger.InfoContext(ctx, "record task started", "stream_id", streamID)
	}
	return err
}

func (m *TaskManager) startRecorder(ctx context.Context, streamID string, explicit bool) (model.Recorder, error) {
	rec, err := m.buildRecorder(ctx, streamID, explicit)
	if err != nil {
		return nil, err
	}
	recorderCtx, recorderSpan := observability.StartBusinessSpan(ctx, "recorder.start",
		attribute.String("nvr.stream.id", streamID),
	)
	err = rec.Start(recorderCtx)
	observability.EndBusinessSpan(recorderSpan, err)
	if err != nil {
		return nil, fmt.Errorf("start record task %q: %w", streamID, err)
	}
	return rec, nil
}

// Stop tears down the record task and closes the in-process frame subscription.
func (m *TaskManager) Stop(ctx context.Context, streamID, reason string) error {
	return m.stop(ctx, streamID, reason, nil)
}

func (m *TaskManager) stop(ctx context.Context, streamID, reason string, expected model.Recorder) (retErr error) {
	if m == nil {
		return nil
	}
	streamID = strings.TrimSpace(streamID)
	ctx, span := observability.StartBusinessSpan(ctx, "recording.task.stop",
		attribute.String("nvr.stream.id", streamID),
		attribute.String("nvr.recording.stop_reason", reason),
	)
	defer func() { observability.EndBusinessSpan(span, retErr) }()
	if streamID == "" {
		return nil
	}

	var rec model.Recorder
	var transition *taskTransition
	for {
		m.mu.Lock()
		rec = m.tasks[streamID]
		if expected != nil && rec != expected {
			m.mu.Unlock()
			return nil // the generation we waited for is already gone
		}
		if busy := m.transitions[streamID]; busy != nil {
			m.mu.Unlock()
			if err := busy.wait(ctx); err != nil {
				return err
			}
			if busy.stopping {
				return busy.err // join this stop, not a subsequent generation
			}
			expected = busy.rec
			if expected == nil {
				return nil // start failed
			}
			continue
		}
		if rec == nil {
			m.mu.Unlock()
			return nil
		}
		transition = &taskTransition{done: make(chan struct{}), stopping: true}
		m.transitions[streamID] = transition
		m.mu.Unlock()
		break
	}

	err := rec.Stop()
	m.mu.Lock()
	delete(m.tasks, streamID)
	delete(m.explicitDerived, streamID)
	if m.metrics != nil {
		m.metrics.ActiveCameras.Dec()
	}
	drain := m.enqueueNotificationLocked(streamID, m.onStop, rec)
	m.finishTransitionLocked(streamID, transition, rec, err)
	m.mu.Unlock()
	if drain {
		m.drainNotifications(streamID)
	}
	if err != nil {
		taskLogger.Warn("record task stop failed", "stream_id", streamID, "reason", reason, "error", err)
		return err
	}
	taskLogger.InfoContext(ctx, "record task stopped", "stream_id", streamID, "reason", reason)
	return nil
}

func (m *TaskManager) finishTransitionLocked(streamID string, t *taskTransition, rec model.Recorder, err error) {
	t.rec, t.err = rec, err
	delete(m.transitions, streamID)
	close(t.done)
}

// Map presence means a caller owns the drain, even while it is invoking the
// last callback. Publish each notification before releasing its transition so
// HasWriter includes an asynchronous start or stop still in progress.
func (m *TaskManager) HasWriter(streamID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tasks[streamID] != nil || m.transitions[streamID] != nil
}

// an older hook can never be delivered after the new generation's hook.
func (m *TaskManager) enqueueNotificationLocked(streamID string, hook func(string, model.Recorder), rec model.Recorder) bool {
	if hook == nil {
		return false
	}
	queue, draining := m.notifications[streamID]
	m.notifications[streamID] = append(queue, taskNotification{hook: hook, rec: rec})
	return !draining
}

func (m *TaskManager) drainNotifications(streamID string) {
	for {
		m.mu.Lock()
		queue := m.notifications[streamID]
		if len(queue) == 0 {
			delete(m.notifications, streamID)
			m.mu.Unlock()
			return
		}
		next := queue[0]
		queue[0] = taskNotification{}
		m.notifications[streamID] = queue[1:]
		m.mu.Unlock()
		next.hook(streamID, next.rec)
	}
}

func (m *TaskManager) Running(streamID string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.tasks[streamID]
	return ok
}

func (m *TaskManager) Recorder(streamID string) model.Recorder {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tasks[streamID]
}

func (m *TaskManager) Status() map[string]model.RecorderStatus {
	out := map[string]model.RecorderStatus{}
	if m == nil {
		return out
	}
	m.mu.Lock()
	tasks := make(map[string]model.Recorder, len(m.tasks))
	for id, rec := range m.tasks {
		tasks[id] = rec
	}
	m.mu.Unlock()
	for id, rec := range tasks {
		out[id] = rec.Status()
	}
	return out
}

// IsExplicitDerived reports whether a running recorder has an explicit
// operator owner, independent of a recording plan. Stream loss and an
// explicit stop still tear down the task and clear ownership.
func (m *TaskManager) IsExplicitDerived(streamID string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.explicitDerived[streamID] && m.tasks[streamID] != nil
}

// LastH264Write returns the last successful video sample write in Unix ms.
// Zero means there is no current H264 writer with confirmed progress.
func (m *TaskManager) LastH264Write(stream string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.tasks[stream].(*H264Recorder); ok {
		return r.lastVideoWrite.Load()
	}
	return 0
}

func (m *TaskManager) RunningIDs() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.tasks))
	for id := range m.tasks {
		ids = append(ids, id)
	}
	return ids
}

// TriggerAdaptive promotes a running adaptive task to full-speed for hold.
func (m *TaskManager) TriggerAdaptive(streamID string, hold time.Duration) {
	rec := m.Recorder(streamID)
	if rec == nil {
		return
	}
	if t, ok := rec.(interface{ TriggerAdaptive(time.Duration) }); ok {
		t.TriggerAdaptive(hold)
	}
}

func (m *TaskManager) Count() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tasks)
}

func (m *TaskManager) StopAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.tasks)+len(m.transitions))
	for id := range m.tasks {
		ids = append(ids, id)
	}
	for id, t := range m.transitions {
		if !t.stopping {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		_ = m.Stop(context.Background(), id, ReasonShutdown)
	}
}

// OnDeviceRemoved stops the task for the device's ingest stream.
func (m *TaskManager) OnDeviceRemoved(ctx context.Context, _, streamID string) {
	_ = m.Stop(ctx, streamID, ReasonDeviceRemoved)
}

// OnDeviceStopped stops recording when ingest is torn down.
func (m *TaskManager) OnDeviceStopped(ctx context.Context, _, streamID string) {
	_ = m.Stop(ctx, streamID, ReasonDeviceStopped)
}

// StopObservedPublisher retires only the task sampled before confirming
// that its publisher disappeared. A missing task is not a wildcard.
func (m *TaskManager) StopObservedPublisher(ctx context.Context, streamID string, expected model.Recorder) {
	if expected != nil {
		_ = m.stop(ctx, streamID, ReasonStreamDown, expected)
	}
}

// OnStreamDown stops recording for a departed publisher.
func (m *TaskManager) OnStreamDown(ctx context.Context, streamID string) {
	m.ObservePublisher(ctx, streamID, recording.StreamDown)
}

// OnStreamUp starts an eligible task immediately instead of waiting for a tick.
func (m *TaskManager) OnStreamUp(ctx context.Context, streamID string) {
	m.ObservePublisher(ctx, streamID, recording.StreamLive)
}

// ObservePublisher is the fast path for task-backed streams. A stop also
// fences a writer still starting; do not rely on a RunningIDs snapshot here.
// Group disk switches are reconciled separately by the scheduler.
func (m *TaskManager) ObservePublisher(ctx context.Context, streamID string, state recording.StreamState) {
	if state == recording.StreamDown {
		_ = m.Stop(ctx, streamID, ReasonStreamDown)
		return
	}
	m.mu.Lock()
	fn := m.shouldRec
	m.mu.Unlock()
	// The callback combines plan and device event demand. Snapshot before
	// evaluating it; buildRecorder checks the same binding after any waits.
	// The publisher hook also kicks reconciliation for the new owner.
	if fn == nil {
		return
	}
	owner := m.streamOwner(streamID)
	ctx = context.WithValue(ctx, eventBindingKey{}, eventBinding{owner.CameraID, owner.BindingRevision})
	if !recording.Decide(recording.Input{Stream: state, PlanActive: fn(streamID)}).EnsureTask {
		return
	}
	if err := m.Ensure(ctx, streamID); err != nil {
		taskLogger.Debug("record task ensure after stream up failed", "stream_id", streamID, "error", err)
	}
}

// retireStaleOwner returns true when a running automatic task was selected
// for replacement. A stream can retain its own plan after it leaves a camera,
// but new segments must no longer be indexed under the former camera.
func (m *TaskManager) retireStaleOwner(ctx context.Context, streamID string) (bool, error) {
	m.mu.Lock()
	rec, explicit := m.tasks[streamID], m.explicitDerived[streamID]
	modeFn := m.planMode
	m.mu.Unlock()
	if rec == nil || explicit {
		return false, nil
	}
	var ownerID, revision string
	var adaptive bool
	switch r := rec.(type) {
	case *pullRecorder:
		ownerID, revision = r.owner.CameraID, r.owner.BindingRevision
	case *H264Recorder:
		ownerID, revision = r.cfg.CameraID, r.cfg.BindingRevision
		adaptive = r.cfg.Adaptive != nil
	case *H265Recorder:
		ownerID, revision = r.cfg.CameraID, r.cfg.BindingRevision
		adaptive = r.cfg.Adaptive != nil
	default:
		return false, nil
	}
	// The gate belongs to the writer, not the upstream publisher. Replace
	// only the observed writer when the plan crosses the adaptive boundary.
	if current := m.streamOwner(streamID); ownerID == current.CameraID && revision == current.BindingRevision {
		if modeFn != nil {
			if mode, known := modeFn(streamID); known && adaptive != (mode == storage.RecordingModeAdaptive) {
				return true, m.stop(ctx, streamID, "plan_mode_changed", rec)
			}
		}
		return false, nil
	}
	return true, m.stop(ctx, streamID, ReasonUnbind, rec)
}

func (m *TaskManager) streamOwner(streamID string) StreamOwner {
	owner := StreamOwner{CameraID: streamID, Name: streamID, AudioEnabled: true}
	m.mu.Lock()
	ownerFn := m.ownerOf
	m.mu.Unlock()
	if ownerFn != nil {
		owner = ownerFn(streamID)
	}
	if owner.CameraID == "" {
		owner.CameraID = streamID
	}
	return owner
}

func (m *TaskManager) SetRecordingProfiles(profiles map[string]config.RecordingProfile) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.profiles = profiles
}

// SetRecordingRoute selects external recording transports before tasks start.
func (m *TaskManager) SetRecordingRoute(engine config.RecordingEngine, route string, allowVideoOnly bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordingEngine = engine
	m.recordingRoute = route
	m.allowVideoOnly = allowVideoOnly
}

func (m *TaskManager) newRecorder(ctx context.Context, streamID string) (model.Recorder, error) {
	return m.buildRecorder(ctx, streamID, false)
}

// A missing audio codec alone can also mean a failed input. Only the exact
// template revision that produced this stream may opt out of audio.
func derivedMuted(ctx context.Context, db RecordingDB, origin storage.DerivedRecordingSource) (bool, error) {
	reader, ok := db.(interface {
		ListTranscodeProfiles(context.Context) ([]transcode.Profile, error)
	})
	if !ok || origin.ProfileID == "" || origin.ProfileRevision == 0 {
		return false, nil
	}
	profiles, err := reader.ListTranscodeProfiles(ctx)
	if err != nil {
		return false, fmt.Errorf("read derived recording profile: %w", err)
	}
	for _, p := range profiles {
		if p.ID == origin.ProfileID && p.Revision == origin.ProfileRevision {
			return p.Audio.Codec == "none", nil
		}
	}
	return false, nil
}

var errEventRebound = errors.New("recording event binding changed")

func (m *TaskManager) buildRecorder(ctx context.Context, streamID string, explicit bool) (model.Recorder, error) {
	owner := m.streamOwner(streamID)
	if !EventBindingMatches(ctx, owner.CameraID, owner.BindingRevision) {
		return nil, errEventRebound
	}
	var derived *storage.DerivedRecordingSource
	if explicit && m.db != nil {
		origin, err := readDerived(ctx, m.db, owner.CameraID, streamID)
		if err != nil {
			return nil, err
		}
		derived = &origin
	}
	m.mu.Lock()
	engine := m.recordingEngine
	route := m.recordingRoute
	profile, pinned := m.profiles[streamID]
	allowVideoOnly := m.allowVideoOnly
	playURL := m.playURL
	modeFn := m.planMode
	adaptFn := m.adaptEvery
	sourceTimeFn := m.sourceTime
	m.mu.Unlock()
	if derived != nil {
		muted, err := derivedMuted(ctx, m.db, *derived)
		if err != nil {
			return nil, err
		}
		if muted {
			owner.AudioEnabled = false
			allowVideoOnly = true
		}
	}
	preserveSourceTime := false
	if sourceTimeFn != nil {
		var err error
		preserveSourceTime, err = sourceTimeFn(ctx, streamID)
		if err != nil {
			return nil, fmt.Errorf("source clock for stream %q: %w", streamID, err)
		}
	}
	if owner.RTSPURL == "" && playURL != nil {
		owner.RTSPURL = playURL(ctx, streamID)
	}

	var gate *AdaptiveGate
	if modeFn != nil {
		if mode, ok := modeFn(streamID); ok && mode == storage.RecordingModeAdaptive {
			interval := time.Duration(0)
			if adaptFn != nil {
				interval = adaptFn(streamID)
			}
			gate = NewAdaptiveGate(interval)
		}
	}

	encoding := strings.ToLower(strings.TrimSpace(owner.Encoding))
	if m.engine != nil {
		if info, err := m.engine.GetStream(ctx, streamID); err == nil && info != nil {
			if c := strings.ToLower(strings.TrimSpace(info.VideoCodec)); c != "" {
				encoding = c
			}
		}
	}
	if encoding == "" {
		return nil, fmt.Errorf("stream %q: %w", streamID, ErrStreamCodecNotReady)
	}
	if encoding != string(model.FormatH264) && encoding != string(model.FormatH265) {
		return nil, fmt.Errorf("stream %q codec %q is not recordable", streamID, encoding)
	}

	var frameSource func(context.Context) (media.FrameSubscription, error)
	if m.engine != nil {
		sid := streamID
		frameSource = func(ctx context.Context) (media.FrameSubscription, error) {
			return m.engine.SubscribeFrames(ctx, media.SubscribeFramesRequest{
				StreamID:         sid,
				AppName:          "live",
				VideoAccessUnits: true,
			})
		}
	}

	// External transport selection is explicit. Never fall through to RTSP on a failed probe.
	_, external := m.engine.(*media.LalmaxHTTP)
	if pinned {
		if !external || !profile.ValidFor(engine) || !owner.AudioEnabled || profile.Video != encoding {
			return nil, errors.New("stream does not match recording profile")
		}
		route = profile.Route
		allowVideoOnly = false
	}
	if external {
		frameSource = nil
	}
	if external && route != "rtsp" {
		if gate != nil || preserveSourceTime {
			return nil, errors.New("adaptive or source-clock recording needs an explicitly validated RTSP route")
		}
		routes := engine.Routes(route, profile.Audio)
		if len(routes) == 0 {
			return nil, errors.New("no compatible recording route for engine and tracks")
		}
		return &pullRecorder{derived: derived, expectedAudio: profile.Audio, manager: m, allowVideoOnly: allowVideoOnly, owner: owner, stream: streamID, codec: encoding, routes: routes}, nil
	}
	switch encoding {
	case string(model.FormatH264):
		return NewH264Recorder(H264Config{derived: derived, BindingRevision: owner.BindingRevision, RequireAudio: !allowVideoOnly, ExpectedAudio: profile.Audio,
			CameraID:                 owner.CameraID,
			StreamID:                 streamID,
			RTSPURL:                  owner.RTSPURL,
			SegmentDur:               m.segmentDur,
			DB:                       m.db,
			AudioEnabled:             owner.AudioEnabled,
			EventBus:                 m.eventBus,
			FrameSource:              frameSource,
			PreserveSourceTimestamps: preserveSourceTime,
			rtspSourceClock:          external,
			Adaptive:                 gate,
		}, m.store, m.metrics), nil
	case string(model.FormatH265):
		return NewH265Recorder(H265Config{derived: derived, BindingRevision: owner.BindingRevision, RequireAudio: !allowVideoOnly, ExpectedAudio: profile.Audio,
			CameraID:        owner.CameraID,
			StreamID:        streamID,
			RTSPURL:         owner.RTSPURL,
			SegmentDur:      m.segmentDur,
			DB:              m.db,
			AudioEnabled:    owner.AudioEnabled,
			EventBus:        m.eventBus,
			FrameSource:     frameSource,
			rtspSourceClock: external,
			Adaptive:        gate,
		}, m.store, m.metrics), nil
	default:
		return nil, fmt.Errorf("unsupported encoding %q", encoding)
	}
}
