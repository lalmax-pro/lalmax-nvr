package recorder

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	maxlogic "github.com/q191201771/lalmax/logic"
	"github.com/q191201771/lalmax/recordaudio"
	"go.opentelemetry.io/otel/attribute"
)

const groupQueueSize = 2048

// segmentStore is the recording file layout used by storage.Manager.
type segmentStore interface {
	CreateSegment(cameraID, format string) (tempPath, finalPath string, err error)
	CloseSegment(tempPath, finalPath string) error
}

// recordingDB persists a finished segment. Nil skips the database row.
type recordingDB interface {
	InsertRecordingWithRetry(ctx context.Context, r *model.Recording, maxRetries int, backoff time.Duration) error
}

// subscribeGroup is the lalmax group surface the writer needs.
type subscribeGroup interface {
	AddSubscriber(info maxlogic.SubscriberInfo, subscriber maxlogic.Subscriber)
	RemoveSubscriber(subscriberID string)
}

// groupFinder locates in-process lalmax groups. Tests substitute a fake.
type groupFinder interface {
	Find(streamName string) (subscribeGroup, bool)
	Each(func(streamName string))
}

type lalmaxGroups struct{}

func (lalmaxGroups) Find(streamName string) (subscribeGroup, bool) {
	ok, group := maxlogic.GetGroupManagerInstance().GetGroup(maxlogic.NewStreamKey("live", streamName))
	if !ok || group == nil {
		return nil, false
	}
	return group, true
}

func (lalmaxGroups) Each(fn func(streamName string)) {
	maxlogic.GetGroupManagerInstance().Iterate(func(key maxlogic.StreamKey, _ *maxlogic.Group) bool {
		if key.StreamName != "" && (key.AppName == "" || key.AppName == "live") {
			fn(key.StreamName)
		}
		return true
	})
}

// GroupWriter subscribes to every managed camera that reaches a lalmax group.
// The subscription stays up while the group exists. Recording plans only flip
// the per-camera write switch.
type GroupWriter struct {
	g726Sources  map[string]string
	requireAudio bool
	store        segmentStore
	db           recordingDB
	bus          *event.EventBus
	engine       media.Engine
	metrics      *metrics.Metrics
	segDur       time.Duration
	groups       groupFinder
	lookup       func(string) (config.CameraConfig, bool)
	should       func(string) bool
	canWrite     func(cameraID, streamID string) bool
	accept       func(config.CameraConfig) bool

	// Lifecycle operations serialize replacement through Add/Remove and segment finalization.
	// Subscriber callbacks never acquire lifecycleMu.
	lifecycleMu sync.Mutex
	closed      bool
	nextSubID   uint64

	mu        sync.Mutex
	sessions  map[string]*recSession
	desired   map[string]groupWriteIntent
	closeOnce sync.Once
	cancel    context.CancelFunc
}

type groupWriteIntent struct {
	revision *string
	streamID string
	on       bool
}

// NewGroupWriter records from the in-process lalmax group manager.
// engine may be nil in tests; Run then only reconciles groups on its ticker.
func NewGroupWriter(store *storage.Manager, db RecordingDB, bus *event.EventBus, engine media.Engine, segDur time.Duration, metricsOpt ...*metrics.Metrics) *GroupWriter {
	if segDur <= 0 {
		segDur = DefaultSegmentDur
	}
	var recDB recordingDB
	if db != nil {
		recDB = db
	}
	var m *metrics.Metrics
	if len(metricsOpt) > 0 {
		m = metricsOpt[0]
	}
	return &GroupWriter{
		store:    store,
		db:       recDB,
		bus:      bus,
		engine:   engine,
		metrics:  m,
		segDur:   segDur,
		groups:   lalmaxGroups{},
		sessions: make(map[string]*recSession),
		desired:  make(map[string]groupWriteIntent),
	}
}

// SetG726Sources is configured before any subscriber is attached.
func (w *GroupWriter) SetG726Sources(profiles map[string]string) { w.g726Sources = profiles }

// RequireAudio sets the embedded publication policy before attaching groups.
func (w *GroupWriter) RequireAudio(required bool) {
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	w.requireAudio = required
}

// SetLookup resolves a stream name to a camera. Called from the writer goroutine.
func (w *GroupWriter) SetLookup(fn func(string) (config.CameraConfig, bool)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.lookup = fn
	w.mu.Unlock()
}

// SetShouldWrite is the default write switch before SetWriting is called.
func (w *GroupWriter) SetShouldWrite(fn func(string) bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.should = fn
	w.mu.Unlock()
}

// SetWriteGuard checks runtime ownership, independently of plan intent.
func (w *GroupWriter) SetWriteGuard(fn func(cameraID, streamID string) bool) {
	w.mu.Lock()
	w.canWrite = fn
	w.mu.Unlock()
}

// SetAccept decides which cameras this writer owns.
func (w *GroupWriter) SetAccept(fn func(config.CameraConfig) bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.accept = fn
	w.mu.Unlock()
}

// Covers reports whether this writer owns cam, including cameras that are currently disabled.
func (w *GroupWriter) Covers(cam config.CameraConfig) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	fn := w.accept
	w.mu.Unlock()
	if fn != nil {
		return fn(cam)
	}
	return CameraUsesGroupRecording(cam)
}

// Accepts reports whether cam should be subscribed now.
func (w *GroupWriter) Accepts(cam config.CameraConfig) bool {
	return w.Covers(cam) && cam.Enabled
}

// SetWriting turns disk writing on or off for a same-ID stream.
func (w *GroupWriter) SetWriting(cameraID string, on bool) {
	w.SetStreamWriting(cameraID, cameraID, on)
}

// SetStreamWriting scopes the switch to the binding it was computed for.
func (w *GroupWriter) SetStreamWriting(cameraID, streamID string, on bool) {
	w.setWriting(cameraID, streamID, nil, on)
}

// SetBoundWriting prevents a deferred intent from crossing a rebind (including ABA).
func (w *GroupWriter) SetBoundWriting(cam config.CameraConfig, streamID string, on bool) {
	revision := cam.BindingRevision
	w.setWriting(cam.ID, streamID, &revision, on)
}

func (w *GroupWriter) setWriting(cameraID, streamID string, revision *string, on bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.desired[cameraID] = groupWriteIntent{streamID: streamID, revision: revision, on: on}
	if s := w.sessions[cameraID]; s != nil && s.streamID == streamID && (revision == nil || *revision == s.bindingRevision) {
		s.ingress.Lock()
		defer s.ingress.Unlock()
		if s.writing.Swap(on) != on {
			if on {
				s.obs.Mark("probing", "")
			} else {
				// The last slot is reserved for a pause. A completely full
				// queue therefore already ends in a pause, with no intervening media.
				select {
				case s.queue <- queuedMedia{pause: true}:
				default:
				}
				s.obs.Mark("paused", "")
			}
		}
	}
}

// Rotate closes the current segment and opens the next one on the following keyframe.
func (w *GroupWriter) Rotate(cameraID string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	s := w.sessions[cameraID]
	w.mu.Unlock()
	if s != nil {
		s.rotate.Store(true)
	}
}

// State reports whether a subscriber is attached and whether it is writing.
func (w *GroupWriter) State(cameraID string) (attached, writing bool) {
	if w == nil {
		return false, false
	}
	w.mu.Lock()
	s := w.sessions[cameraID]
	w.mu.Unlock()
	if s == nil || s.stopped() {
		return false, false
	}
	return true, s.writing.Load()
}

// StreamInfo exposes the live codec parameters and frame hub for a subscribed group.
// It is used by the WebSocket endpoint when this camera is not owned by CameraManager's recorder map.
func (w *GroupWriter) StreamInfo(cameraID string) (model.Format, []byte, []byte, []byte, *model.StreamHub, bool) {
	if w == nil {
		return "", nil, nil, nil, nil, false
	}
	w.mu.Lock()
	s := w.sessions[cameraID]
	w.mu.Unlock()
	if s == nil || s.stopped() || s.hub == nil {
		return "", nil, nil, nil, nil, false
	}
	s.streamMu.RLock()
	defer s.streamMu.RUnlock()
	if s.liveCodec == "" || len(s.liveSPS) == 0 || len(s.livePPS) == 0 {
		return "", nil, nil, nil, s.hub, false
	}
	return model.Format(s.liveCodec), append([]byte(nil), s.liveSPS...), append([]byte(nil), s.livePPS...), append([]byte(nil), s.liveVPS...), s.hub, true
}

// Attach subscribes cameraID when its lalmax group already exists.
func (w *GroupWriter) Attach(cameraID string) {
	w.AttachContext(context.Background(), cameraID)
}

// AttachContext subscribes cameraID and carries the caller trace into the
// asynchronous group writer session.
func (w *GroupWriter) AttachContext(ctx context.Context, cameraID string) {
	if w == nil || cameraID == "" || media.IsSubStreamID(cameraID) {
		return
	}
	cam, ok := w.camera(cameraID)
	if !ok {
		return
	}
	w.AttachCameraContext(ctx, cam)
}

// AttachCamera subscribes cam when its group exists and the camera is accepted.
func (w *GroupWriter) AttachCamera(cam config.CameraConfig) {
	w.AttachCameraContext(context.Background(), cam)
}

// AttachCameraContext subscribes cam and carries the caller trace into the
// asynchronous group writer session.
func (w *GroupWriter) AttachCameraContext(ctx context.Context, cam config.CameraConfig) {
	if w == nil || cam.ID == "" {
		return
	}
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	if w.closed {
		return
	}
	streamID := config.IngestStreamID(cam)
	if cam.Protocol != "voip" {
		// A stream event or scheduler pass may have captured the old binding.
		// Recheck after entering the lifecycle section; never replace the new
		// subscriber with a snapshot for a stream this camera no longer owns.
		w.mu.Lock()
		hasLookup := w.lookup != nil
		w.mu.Unlock()
		if hasLookup {
			current, ok := w.camera(streamID)
			if !ok || current.ID != cam.ID || config.IngestStreamID(current) != streamID {
				return
			}
			cam = current
		}
	}
	if media.IsSubStreamID(streamID) {
		return
	}
	ctx, span := observability.StartBusinessSpan(ctx, "recording.group.attach",
		attribute.String("nvr.camera.id", cam.ID),
		attribute.String("nvr.stream.id", streamID),
		attribute.String("nvr.media.protocol", string(cam.Protocol)),
		attribute.String("nvr.media.encoding", cam.Encoding),
	)
	defer span.End()

	w.mu.Lock()
	old := w.sessions[cam.ID]
	w.mu.Unlock()
	accepted := cam.Protocol == "voip" || w.Accepts(cam)
	var group subscribeGroup
	if !strings.HasPrefix(streamID, "jt-playback-") && w.groups != nil && (accepted || old != nil && old.canKeepLive(cam)) {
		group, _ = w.groups.Find(streamID)
	}
	var liveHub *model.StreamHub
	if old != nil {
		if old.streamID == streamID && old.bindingRevision == cam.BindingRevision && old.group == group && !old.stopped() && old.audio == cam.AudioEnabled {
			// Adaptive plans transfer disk ownership, not live subscribers.
			if !accepted {
				w.SetStreamWriting(cam.ID, streamID, false)
				return
			}
			if !old.obs.Retired() || !w.wantStreamWrite(cam.ID, streamID) {
				return
			}
			// Replace the retired disk generation, retaining existing live subscribers.
			liveHub = old.hub
		}
		w.detachHeld(cam.ID)
	}
	if group == nil || !accepted {
		return
	}
	w.nextSubID++
	s := &recSession{bindingRevision: cam.BindingRevision, obs: beginWriter(w.store, cam.ID, streamID, "embedded").ExpectRevision(cam.BindingRevision),
		requireAudio: w.requireAudio && cam.AudioEnabled,
		routeLog:     slog.With("camera_id", cam.ID, "stream_id", streamID, "route", "embedded", "generation", w.nextSubID),
		cameraID:     cam.ID,
		streamID:     streamID,
		subID:        fmt.Sprintf("nvr-record-%s-%d", cam.ID, w.nextSubID),
		audio:        cam.AudioEnabled,
		audioOnly:    cam.Encoding == "audio",
		traceCtx:     observability.DetachedContext(ctx),
		segDur:       w.segDur,
		store:        w.store,
		db:           w.db,
		bus:          w.bus,
		metrics:      w.metrics,
		group:        group,
		voip:         cam.Protocol == "voip",
		hub:          model.NewStreamHub(),
		queue:        recordQueue(groupQueueSize),
		liveQueue:    make(chan queuedMedia, 128),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
	if liveHub != nil {
		s.hub = liveHub
	} else {
		s.hub.SetCameraID(cam.ID)
	}
	on := w.wantStreamWrite(cam.ID, streamID)
	w.mu.Lock()
	guard := w.canWrite
	w.mu.Unlock()
	allowed := cam.Protocol == "voip" || guard == nil || guard(cam.ID, streamID)
	w.mu.Lock()
	if intent, ok := w.desired[cam.ID]; ok && intent.streamID == streamID {
		on = intent.on && (intent.revision == nil || *intent.revision == cam.BindingRevision)
	}
	s.writing.Store(on && allowed)
	if p, ok := recordaudio.Parse(w.g726Sources[streamID]); ok && s.audio && !s.audioOnly {
		s.attachRaw(p)
	}
	w.sessions[cam.ID] = s
	w.mu.Unlock()
	go s.liveLoop()
	go s.loop()
	group.AddSubscriber(maxlogic.SubscriberInfo{
		SubscriberID: s.subID,
		Protocol:     "nvr-record",
	}, &recSubscriber{s: s, continuingLive: liveHub != nil})
	slog.Info("recording subscriber attached", "camera_id", cam.ID, "stream_id", streamID, "writing", s.writing.Load())
}

// Detach removes the subscriber. Stream stop and camera deletion use this.
func (w *GroupWriter) Detach(cameraID string) {
	if w == nil {
		return
	}
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	w.detachHeld(cameraID)
}

// detachHeld retires exactly one generation before the next can subscribe.
func (w *GroupWriter) detachHeld(cameraID string) {
	w.mu.Lock()
	s := w.sessions[cameraID]
	delete(w.sessions, cameraID)
	w.mu.Unlock()
	if s == nil {
		return
	}
	if s.group != nil {
		s.group.RemoveSubscriber(s.subID)
	}
	s.halt()
	<-s.done
}

// Only retain an existing live subscription, never start another disk
// generation for a plan owned by the frame task.
func (s *recSession) canKeepLive(cam config.CameraConfig) bool {
	return cam.Enabled && CameraUsesGroupRecording(cam) && cam.ID == s.cameraID &&
		config.IngestStreamID(cam) == s.streamID && cam.BindingRevision == s.bindingRevision && cam.AudioEnabled == s.audio
}

// Sync attaches groups that already exist and drops subscribers whose group is gone.
func (w *GroupWriter) Sync() {
	w.SyncContext(context.Background())
}

// SyncContext reconciles subscriptions and uses ctx as the parent for any
// sessions attached during this pass.
func (w *GroupWriter) SyncContext(ctx context.Context) {
	if w == nil || w.groups == nil {
		return
	}
	w.groups.Each(func(streamName string) {
		if media.IsSubStreamID(streamName) {
			return
		}
		w.AttachContext(ctx, streamName)
	})
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	w.mu.Lock()
	sessions := make([]*recSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sessions = append(sessions, s)
	}
	hasLookup := w.lookup != nil
	w.mu.Unlock()
	for _, s := range sessions {
		group, ok := w.groups.Find(s.streamID)
		present := ok && group == s.group
		current := true
		if !s.voip && hasLookup {
			cam, ok := w.camera(s.streamID)
			current = ok && cam.ID == s.cameraID && config.IngestStreamID(cam) == s.streamID && cam.BindingRevision == s.bindingRevision && (w.Accepts(cam) || s.canKeepLive(cam))
		}
		if !present || !current || s.stopped() {
			w.detachHeld(s.cameraID)
		}
	}
}

// Run subscribes to engine stream events and reconciles groups until ctx is cancelled.
func (w *GroupWriter) Run(ctx context.Context) {
	if w == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	w.mu.Lock()
	w.cancel = cancel
	w.mu.Unlock()
	defer w.Close()

	w.SyncContext(ctx)
	var events <-chan media.Event
	var retryTimer *time.Timer
	var retry <-chan time.Time
	retryDelay := time.Second
	if w.engine != nil {
		retryTimer = time.NewTimer(0)
		retry = retryTimer.C
		defer retryTimer.Stop()
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			w.SyncContext(ctx)
		case <-retry:
			retry = nil
			ch, err := w.engine.SubscribeEvents(ctx, media.EventFilter{Types: []media.EventType{
				media.EventPublisherStarted, media.EventPublisherStopped,
				media.EventRelayPullStarted, media.EventRelayPullStopped,
				media.EventStreamActive, media.EventStreamStopped,
			}})
			if err != nil || ch == nil {
				slog.Warn("group recorder failed to subscribe to stream events; retrying", "error", err, "delay", retryDelay)
				retryTimer.Reset(retryDelay)
				retry = retryTimer.C
				retryDelay *= 2
				if retryDelay > 30*time.Second {
					retryDelay = 30 * time.Second
				}
				continue
			}
			events = ch
			retryDelay = time.Second
			// Events during a disconnection are not replayed.
			w.SyncContext(ctx)
		case ev, ok := <-events:
			if !ok {
				events = nil
				retryTimer.Reset(retryDelay)
				retry = retryTimer.C
				continue
			}
			w.onEvent(ctx, ev)
		}
	}
}

func (w *GroupWriter) onEvent(ctx context.Context, ev media.Event) {
	if media.IsSubStreamID(ev.StreamID) {
		return
	}
	switch ev.Type {
	case media.EventPublisherStopped, media.EventRelayPullStopped, media.EventStreamStopped:
		return
	default:
		w.AttachContext(ctx, ev.StreamID)
	}
}

// Close detaches every subscriber and waits briefly for segments to finish.
func (w *GroupWriter) Close() {
	if w == nil {
		return
	}
	w.closeOnce.Do(func() {
		w.lifecycleMu.Lock()
		w.closed = true
		w.mu.Lock()
		cancel := w.cancel
		sessions := w.sessions
		w.sessions = make(map[string]*recSession)
		w.mu.Unlock()
		w.lifecycleMu.Unlock()
		if cancel != nil {
			cancel()
		}
		var dones []<-chan struct{}
		for _, s := range sessions {
			if s.group != nil {
				s.group.RemoveSubscriber(s.subID)
			}
			s.halt()
			dones = append(dones, s.done)
		}
		deadline := time.After(5 * time.Second)
		for _, done := range dones {
			select {
			case <-done:
			case <-deadline:
				return
			}
		}
	})
}

func (w *GroupWriter) camera(id string) (config.CameraConfig, bool) {
	w.mu.Lock()
	fn := w.lookup
	w.mu.Unlock()
	if fn == nil {
		return config.CameraConfig{}, false
	}
	return fn(id)
}

func (w *GroupWriter) wantWrite(id string) bool { return w.wantStreamWrite(id, id) }

func (w *GroupWriter) wantStreamWrite(id, streamID string) bool {
	w.mu.Lock()
	intent, set := w.desired[id]
	fn := w.should
	w.mu.Unlock()
	if set && intent.streamID == streamID {
		return intent.on
	}
	if fn != nil {
		return fn(id)
	}
	return true
}

type recSubscriber struct {
	s              *recSession
	continuingLive bool
	replaying      bool
}

// lalmax serializes these callbacks with OnMsg under the subscriber write lock.
func (r *recSubscriber) OnReplayStart() { r.replaying = true }
func (r *recSubscriber) OnReplayStop()  { r.replaying = false }

func (r *recSubscriber) forwardSample(msg base.RtmpMsg) bool {
	if !r.continuingLive || !r.replaying {
		return true
	}
	// The cached GOP may already be in the adaptive MP4. There is no
	// safe sample boundary within it: seed both decoders with headers only
	// and let the new segment start on the next live random access frame.
	return len(msg.Payload) >= 5 && msg.IsVideoKeySeqHeader() || len(msg.Payload) >= 2 && msg.IsAacSeqHeader()
}

func (r *recSubscriber) OnMsg(msg base.RtmpMsg) {
	if r == nil || r.s == nil || r.s.stopped() || !r.forwardSample(msg) {
		return
	}
	// Serialize only the nonblocking sends. A drop belongs AFTER every
	// packet already queued, independently for live and recording.
	packet := queuedMedia{received: time.Now(), msg: msg.Clone()}
	r.s.ingress.Lock()
	if r.s.stopped() {
		r.s.ingress.Unlock()
		return
	}
	if r.s.liveQueue != nil {
		packet.gapBefore = r.s.liveLoss
		select {
		case r.s.liveQueue <- packet:
			r.s.liveLoss = false
		default:
			r.s.liveLoss = true
		}
	}
	packet.gapBefore = r.s.mediaGap
	packet.writing = r.s.writing.Load()
	// Only producers take ingress. The consumer can only free more space.
	if len(r.s.queue) < cap(r.s.queue)-1 {
		r.s.queue <- packet
		r.s.mediaGap = false
		r.s.ingress.Unlock()
		return
	}
	r.s.mediaGap = true
	r.s.ingress.Unlock()
	count := r.s.queueDrops.Add(1)

	if !packet.gapBefore {
		r.s.obs.Mark("gap", "queue_overflow")
	}
	if r.s.metrics != nil && r.s.metrics.RecorderGroupQueueDropsTotal != nil {
		r.s.metrics.RecorderGroupQueueDropsTotal.WithLabelValues(r.s.cameraID).Inc()
	}
	// Log the first overflow and periodic milestones, not every frame on the hot path.
	if count == 1 || count%1024 == 0 {
		slog.Warn("recording subscriber queue overflow: media messages dropped",
			"camera_id", r.s.cameraID, "dropped_total", count,
			"queue_capacity", cap(r.s.queue)-1)
	}
}

func (r *recSubscriber) OnStop() {
	if r == nil || r.s == nil {
		return
	}
	// Group shutdown can hold group locks; signal only this generation.
	// Never take the writer lifecycle lock or detach by camera ID here.
	r.s.halt()
}

// AttachVoIP records one call without creating a persistent per-call plan.
func (w *GroupWriter) AttachVoIP(id string, audioOnly bool) {
	if w == nil {
		return
	}
	w.DetachVoIP(id)
	w.SetWriting(id, true)
	encoding := "h264"
	if audioOnly {
		encoding = "audio"
	}
	w.AttachCamera(config.CameraConfig{ID: id, Protocol: "voip", Encoding: encoding, Enabled: true, AudioEnabled: true})
}
func (w *GroupWriter) DetachVoIP(id string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	s := w.sessions[id]
	w.mu.Unlock()
	w.Detach(id)
	if s != nil {
		<-s.done
	}
	w.mu.Lock()
	delete(w.desired, id)
	w.mu.Unlock()
}

// LiveAudioInfo pairs the description with the exact hub selected by the player.
func (w *GroupWriter) LiveAudioInfo(id string, hub *model.StreamHub) (string, []byte) {
	w.mu.Lock()
	s := w.sessions[id]
	w.mu.Unlock()
	if s == nil || s.hub != hub || s.stopped() {
		return "", nil
	}
	s.streamMu.RLock()
	defer s.streamMu.RUnlock()
	return s.liveAudio, append([]byte(nil), s.liveAudioConfig...)
}
