package recorder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtplpcm"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"
	"github.com/q191201771/lal/pkg/audiopipe"

	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/model/nalutil"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"go.opentelemetry.io/otel/attribute"
)

var h264Logger = slog.Default().With("component", "h264-recorder")

// SegmentStore abstracts the storage operations needed by the recorder.
// *storage.Manager satisfies this interface.
type SegmentStore interface {
	CreateSegment(cameraID string, fmt string) (tempPath string, finalPath string, err error)
	WriteFrame(tempPath string, data []byte) (int, error)
	CloseSegment(tempPath, finalPath string) error
}

// RecordingDB abstracts database operations needed by the recorder.
type RecordingDB interface {
	InsertRecording(ctx context.Context, r *model.Recording) error
	InsertRecordingWithRetry(ctx context.Context, r *model.Recording, maxRetries int, backoff time.Duration) error
}

const (
	DefaultSegmentDur           = 10 * time.Minute
	DefaultRingBufCap           = 300
	DefaultMaxBackoff           = 60 * time.Second // Deprecated: no longer used, kept for config backward compatibility
	DefaultInitBackoff          = 1 * time.Second  // Deprecated: no longer used, kept for config backward compatibility
	defaultFrameWatchdogTimeout = 30 * time.Second // Max wait for frame data before reconnecting
)

// H264Config holds configuration for the H264 recorder.
type H264Config struct {
	derived         *storage.DerivedRecordingSource
	BindingRevision string
	CameraID        string
	// StreamID is the lalmax stream being recorded. Empty means CameraID.
	StreamID             string
	RTSPURL              string
	RTSPTransport        string
	Username             string
	Password             string
	SegmentDur           time.Duration
	RingBufCap           int
	MaxBackoff           time.Duration // Deprecated: no longer used, tiered backoff is used instead
	InitBackoff          time.Duration // Deprecated: no longer used, tiered backoff is used instead
	DB                   RecordingDB
	AudioEnabled         bool
	RequireAudio         bool
	ExpectedAudio        string
	FrameWatchdogTimeout time.Duration // default 30s (0 = use constant default)
	EventBus             *event.EventBus
	Adaptive             *AdaptiveGate
	// FrameSource, when set, records from in-process lalmax frames instead of RTSP.
	FrameSource func(ctx context.Context) (media.FrameSubscription, error)
	// PreserveSourceTimestamps requires audio and video frames to share a clock.
	PreserveSourceTimestamps bool
	rtspSourceClock          bool
}

type videoQueuedFrame struct {
	received      time.Time
	audio         *media.MediaFrame
	nalus         [][]byte
	pts           time.Duration
	dts           time.Duration
	hasDTS        bool
	sourceTime    bool
	discontinuity bool
}

// H264Recorder records H.264 video from an RTSP source.
type H264Recorder struct {
	source       *model.RecordingSource
	captureStart time.Time
	obs          *storage.WriterObservation
	lostVideo    bool // owned by the single frame producer
	rawAudio     *g726Source
	cfg          H264Config
	store        SegmentStore
	metrics      *metrics.Metrics

	mu      sync.Mutex
	status  model.RecorderStatus
	cancel  context.CancelFunc
	done    chan struct{}
	runCtx  context.Context
	paused  atomic.Bool // when true, frames are consumed but not written to disk
	preroll *prerollRing

	muxer        *muxer.MP4Muxer
	trackID      int
	audioTrackID int
	frameAudioState

	curFinalPath          string
	curTempPath           string
	segStart              time.Time
	segmentSourceStart    time.Duration
	segmentUsesSourceTime bool
	lastSourceDTS         time.Duration
	sourceFrameStep       time.Duration
	frameCount            int
	lastFrameTime         time.Time

	sps []byte
	pps []byte

	frameCh        chan videoQueuedFrame
	lastVideoWrite atomic.Int64
	dropped        atomic.Int64
	lastPTS        atomic.Int64 // tracks last RTP PTS for monotonicity check

	Hub *model.StreamHub // Frame fan-out to multiple consumers (HLS, WebRTC, etc.)

	// Reconnect tracking — populated on disconnect, consumed on first segment after recovery.
	disconnectedAt      time.Time // when the connection was lost (zero = not reconnecting)
	reconnectTime       time.Time // when the connection was restored
	retryCount          int       // number of reconnect attempts at recovery point
	gapReason           string    // why the disconnect happened
	pendingFrameGap     string
	hasPendingReconnect bool // true if next segment should carry reconnection metadata
	pendingRotate       bool // rotate at next IDR after segment duration is reached
}

// GetHub returns the StreamHub for frame fan-out.
func (r *H264Recorder) GetHub() *model.StreamHub { return r.Hub }

// SPS returns the current H264 Sequence Parameter Set NAL unit (without start bytes).
func (r *H264Recorder) SPS() []byte { return r.sps }

// PPS returns the current H264 Picture Parameter Set NAL unit (without start bytes).
func (r *H264Recorder) PPS() []byte { return r.pps }

// AudioEnabled returns whether this recorder has audio configured.
func (r *H264Recorder) AudioEnabled() bool { return r.cfg.AudioEnabled }

// AudioCodec returns the audio codec type, or empty string if no audio.
func (r *H264Recorder) AudioCodec() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.audioCodec
}

// AudioMuxerConfig returns the AudioSpecificConfig bytes for AAC, or nil if no audio.
func (r *H264Recorder) AudioMuxerConfig() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.audioMuxerConfig...)
}

// SourceURL returns the configured RTSP source URL.
func (r *H264Recorder) SourceURL() string { return r.cfg.RTSPURL }

// incActive increments the active recordings gauge if metrics is available.
func (r *H264Recorder) incActive() {
	if r.metrics != nil {
		r.metrics.ActiveRecordings.Inc()
	}
}

// decActive decrements the active recordings gauge if metrics is available.
func (r *H264Recorder) decActive() {
	if r.metrics != nil {
		r.metrics.ActiveRecordings.Dec()
	}
}

// recordSegmentCreated increments the segments created counter if metrics is available.
func (r *H264Recorder) recordSegmentCreated() {
	if r.metrics != nil {
		r.metrics.SegmentsCreated.WithLabelValues(r.cfg.CameraID, "h264").Inc()
	}
}

// recordBytes adds to the recording bytes counter if metrics is available.
func (r *H264Recorder) recordBytes(bytes int64) {
	if r.metrics != nil {
		r.metrics.RecordingBytesTotal.WithLabelValues(r.cfg.CameraID, "h264").Add(float64(bytes))
	}
}

// recordError increments the camera errors counter if metrics is available.
func (r *H264Recorder) recordError(errorType string) {
	if r.metrics != nil {
		r.metrics.CameraErrors.WithLabelValues(r.cfg.CameraID, errorType).Inc()
	}
}

var _ model.Recorder = (*H264Recorder)(nil)
var _ model.PausableRecorder = (*H264Recorder)(nil)

func NewH264Recorder(cfg H264Config, store SegmentStore, opts ...*metrics.Metrics) *H264Recorder {
	var m *metrics.Metrics
	if len(opts) > 0 {
		m = opts[0]
	}
	if cfg.SegmentDur == 0 {
		cfg.SegmentDur = DefaultSegmentDur
	}
	if cfg.RingBufCap == 0 {
		cfg.RingBufCap = DefaultRingBufCap
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = DefaultMaxBackoff
	}
	if cfg.InitBackoff == 0 {
		cfg.InitBackoff = DefaultInitBackoff
	}
	if cfg.FrameWatchdogTimeout == 0 {
		cfg.FrameWatchdogTimeout = defaultFrameWatchdogTimeout
	}
	return &H264Recorder{
		cfg:     cfg,
		store:   store,
		metrics: m,
		status:  model.StatusStopped,
		preroll: newPrerollRing(2),
	}
}

func (r *H264Recorder) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == model.StatusRecording || r.status == model.StatusReconnecting {
		return fmt.Errorf("recorder for %q already running", r.cfg.CameraID)
	}
	ctx, cancel := context.WithCancel(observability.DetachedContext(ctx))
	r.cancel = cancel
	r.runCtx = ctx
	r.done = make(chan struct{})
	r.status = model.StatusRecording
	r.incActive()
	go r.run(ctx)
	return nil
}

func (r *H264Recorder) Stop() error {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	if r.done != nil {
		<-r.done
	}
	r.decActive()
	return nil
}

// Pause stops writing frames to disk but keeps the RTSP connection and StreamHub broadcasting alive.
func (r *H264Recorder) Pause() {
	r.paused.Store(true)
	r.mu.Lock()
	if r.muxer != nil {
		r.closeCurrentSegmentLocked()
	}
	if r.rawAudio != nil {
		r.rawAudio.pause()
	}
	r.mu.Unlock()
	r.setStatus(model.StatusPaused)
	h264Logger.Info("recording paused", "camera_id", r.cfg.CameraID)
}

// Resume restarts writing frames to disk.
func (r *H264Recorder) Resume() {
	r.paused.Store(false)
	r.setStatus(model.StatusRecording)
	for _, data := range r.preroll.Drain() {
		var nalus h264.AnnexB
		if nalus.Unmarshal(data) != nil {
			continue
		}
		select {
		case r.frameCh <- videoQueuedFrame{nalus: nalus}:
		default:
		}
	}
	h264Logger.Info("recording resumed", "camera_id", r.cfg.CameraID)
}

// TriggerAdaptive promotes sparse recording to full-speed for hold.
func (r *H264Recorder) TriggerAdaptive(hold time.Duration) {
	r.cfg.Adaptive.Trigger(hold)
}

// IsPaused returns true if recording is paused.
func (r *H264Recorder) IsPaused() bool {
	return r.paused.Load()
}

func (r *H264Recorder) Status() model.RecorderStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *H264Recorder) setStatus(s model.RecorderStatus) {
	r.mu.Lock()
	r.status = s
	r.mu.Unlock()
}

func (r *H264Recorder) run(ctx context.Context) {
	defer func() {
		if panicErr := recover(); panicErr != nil {
			buf := make([]byte, 4096)
			buf = buf[:runtime.Stack(buf, false)]
			h264Logger.Error("PANIC recovered in run", "camera_id", r.cfg.CameraID, "panic", panicErr, "stack", string(buf))
		}
	}()
	defer close(r.done)
	defer r.setStatus(model.StatusStopped)
	var retryCount int
	for {
		r.retryCount = retryCount
		err, connected := r.connectAndRecord(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			retryCount = 0
			if r.metrics != nil {
				r.metrics.CameraReconnectBackoffSeconds.WithLabelValues(r.cfg.CameraID).Set(0)
			}
		}
		retryCount++
		backoff := TieredBackoffWithJitter(retryCount)
		if r.metrics != nil {
			r.metrics.CameraReconnectBackoffSeconds.WithLabelValues(r.cfg.CameraID).Set(backoff.Seconds())
		}
		h264Logger.ErrorContext(ctx, "connection error, reconnecting", "camera_id", r.cfg.CameraID, "error", err, "backoff", backoff, "attempt", retryCount)
		r.recordError("connection")

		// Track disconnect info for the first segment after recovery.
		if r.disconnectedAt.IsZero() {
			r.disconnectedAt = time.Now()
			r.gapReason = classifyDisconnectReason(err)
		}
		r.retryCount = retryCount

		r.setStatus(model.StatusReconnecting)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

func (r *H264Recorder) connectionSpanAttributes(protocol string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("nvr.camera.id", r.cfg.CameraID),
		attribute.String("nvr.stream.id", streamIDOrCameraID(r.cfg.StreamID, r.cfg.CameraID)),
		attribute.String("nvr.media.protocol", protocol),
		attribute.String("nvr.media.encoding", "h264"),
		attribute.Int("nvr.connection.retry_count", r.retryCount),
	}
}

func (r *H264Recorder) connectAndRecord(ctx context.Context) (error, bool) {
	if r.cfg.FrameSource != nil {
		err, connected := r.connectAndRecordFrames(ctx)
		if connected || r.cfg.RTSPURL == "" || ctx.Err() != nil {
			return err, connected
		}
		if errors.Is(err, media.ErrFramesNotSupported) {
			h264Logger.Info("in-process frames unavailable, falling back to RTSP", "camera_id", r.cfg.CameraID)
			return r.connectAndRecordRTSP(ctx)
		}
		return err, connected
	}
	return r.connectAndRecordRTSP(ctx)
}

func (r *H264Recorder) connectAndRecordFrames(ctx context.Context) (error, bool) {
	r.obs = beginWriter(r.store, r.cfg.CameraID, r.cfg.StreamID, "frames").ExpectRevision(r.cfg.BindingRevision)
	defer r.obs.Release()
	defer func() {
		if ctx.Err() != nil {
			r.obs.Mark("stopped", "")
		} else {
			r.obs.Mark("gap", "input_ended")
		}
	}()
	attrs := r.connectionSpanAttributes("frames")
	var sub media.FrameSubscription
	ctx, err := observability.RunBusinessOperation(ctx, "recorder.frames.subscribe", func(opCtx context.Context) error {
		var err error
		sub, err = r.cfg.FrameSource(opCtx)
		return err
	}, attrs...)
	if err != nil {
		return err, false
	}
	defer sub.Close()

	h264Logger.Info("recording via in-process lalmax frames", "camera_id", r.cfg.CameraID)

	r.mu.Lock()
	r.frameAudioState = frameAudioState{}
	r.mu.Unlock()
	r.sourceFrameStep = 0
	r.rawAudio = nil
	r.obs.Mark("waiting_keyframe", "")
	frameAlive := make(chan struct{}, 1)
	r.frameCh = make(chan videoQueuedFrame, r.cfg.RingBufCap)
	r.dropped.Store(0)
	r.lostVideo = false
	r.sourceFrameStep = 0
	writerDone := make(chan struct{})
	go r.writeFrames(writerDone)

	if !r.disconnectedAt.IsZero() {
		r.reconnectTime = time.Now()
		r.hasPendingReconnect = true
		h264Logger.Info("connection restored after reconnection",
			"camera_id", r.cfg.CameraID,
			"downtime", r.reconnectTime.Sub(r.disconnectedAt).String(),
			"retry_count", r.retryCount)
	}
	r.setStatus(model.StatusRecording)

	stopWatchdog := make(chan struct{})
	watchdogDone := make(chan struct{})
	go runFrameWatchdog(ctx, r.cfg.FrameWatchdogTimeout, frameAlive, stopWatchdog, watchdogDone, func() {
		h264Logger.Warn("frame watchdog timeout, closing in-process subscription",
			"camera_id", r.cfg.CameraID, "timeout", r.cfg.FrameWatchdogTimeout)
		_ = sub.Close()
	})

	connected := false
	errCh := make(chan error, 1)
	go func() {
		errCh <- r.consumeVideoFrames(ctx, sub, "h264", frameAlive, &connected)
	}()

	select {
	case err := <-errCh:
		close(stopWatchdog)
		<-watchdogDone
		close(r.frameCh)
		<-writerDone
		r.closeCurrentSegment()
		return err, connected
	case <-ctx.Done():
		_ = sub.Close()
		<-errCh
		close(stopWatchdog)
		<-watchdogDone
		close(r.frameCh)
		<-writerDone
		r.closeCurrentSegment()
		return ctx.Err(), connected
	}
}

func (r *H264Recorder) consumeVideoFrames(ctx context.Context, sub media.FrameSubscription, wantCodec string, alive chan struct{}, connected *bool) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-sub.Err():
			// Publisher EOF can precede the last buffered frames. Let Frames
			// close after the embedded converter has drained its queue.
			if ok && err != nil && !errors.Is(err, media.ErrStreamStopped) {
				return err
			}
		case frame, ok := <-sub.Frames():
			if !ok {
				if *connected {
					return fmt.Errorf("frame subscription ended")
				}
				return fmt.Errorf("frame subscription ended before first frame")
			}
			if frame.Kind == media.FrameAudio {
				if !frame.ReceivedAt.IsZero() {
					// Keep embedded audio in the same FIFO as its keyframe. Broadcast
					// before enqueue so a slow writer cannot stall the live audio hub.
					if r.cfg.AudioEnabled {
						publishFrameAudio(r.Hub, frame)
					}
					if r.cfg.AudioEnabled || frame.GapBefore {
						select {
						case r.frameCh <- videoQueuedFrame{audio: &frame, received: frame.ReceivedAt, discontinuity: frame.GapBefore || r.lostVideo}:
							r.lostVideo = false
						default:
							r.lostVideo = true
							r.dropped.Add(1)
						}
					}
				} else if r.cfg.AudioEnabled {
					r.handleMediaAudioFrame(frame)
				}
				continue
			}
			if frame.Kind != media.FrameVideo || (len(frame.NALUs) == 0 && len(frame.Data) < 5) {
				continue
			}
			if frame.Codec != "" && frame.Codec != wantCodec {
				continue
			}
			*connected = true
			select {
			case alive <- struct{}{}:
			default:
			}
			nalus := frame.NALUs
			if len(nalus) == 0 {
				nalus = [][]byte{frame.Data[4:]}
			}
			if r.Hub != nil {
				r.Hub.Broadcast(frame.PTS.Milliseconds(), nalus, frame.IsKey || nalutil.IsIDR(nalus, false))
			}
			dts := frame.PTS // legacy sources only supply a single monotonic clock
			timed := frame.HasDTS && r.cfg.Adaptive == nil
			if timed {
				dts = frame.DTS
			}
			r.enqueueVideo(videoQueuedFrame{received: frame.ReceivedAt, discontinuity: frame.GapBefore, nalus: nalus, dts: dts, pts: frame.PTS, hasDTS: timed, sourceTime: timed || r.cfg.PreserveSourceTimestamps})
		}
	}
}

func (r *H264Recorder) enqueueVideo(frame videoQueuedFrame) {
	if frame.received.IsZero() {
		frame.received = time.Now()
	}
	frame.discontinuity = frame.discontinuity || r.lostVideo
	select {
	case r.frameCh <- frame:
		r.lostVideo = false
	default:
		r.lostVideo = true
		dropped := r.dropped.Add(1)
		if r.metrics != nil {
			r.metrics.RecorderRingBufferDropsTotal.WithLabelValues(r.cfg.CameraID).Inc()
		}
		if dropped%100 == 1 {
			h264Logger.Warn("ring buffer full, dropped frames", "camera_id", r.cfg.CameraID, "dropped", dropped)
		}
	}
}

func (r *H264Recorder) handleMediaAudioFrame(frame media.MediaFrame) {
	if frame.ReceivedAt.IsZero() {
		publishFrameAudio(r.Hub, frame)
	}
	r.mu.Lock()
	dur := r.frameAudioState.prepare(frame)
	r.mu.Unlock()
	if dur > 0 {
		r.writeMediaAudioSample(frame.Data, dur, frame.PTS, frame.Audio)
	}
}

func (r *H264Recorder) writeMediaAudioSample(data []byte, dur, sourcePTS time.Duration, shared *audiopipe.Frame) {
	r.mu.Lock()
	m := r.muxer
	if m != nil && r.audioTrackID == 0 && r.audioCodec != "" && r.obs.Owns() {
		id, err := m.AddAudioTrack(r.audioCodec, r.audioMuxerConfig)
		if err != nil {
			r.mu.Unlock()
			r.obs.Mark("gap", "audio_track_failed")
			return
		}
		r.audioTrackID = id
	}
	aid := r.audioTrackID
	start := r.segStart
	base, sourceTime := r.segmentSourceStart, r.segmentUsesSourceTime
	codec := r.audioCodec
	r.mu.Unlock()
	if m == nil || aid <= 0 || !r.obs.Owns() {
		return
	}
	pts := time.Since(start)
	if sourceTime {
		pts = sourcePTS - base
		if pts < 0 {
			return
		}
	}
	if sourceTime && codec == "opus" {
		unfilled, err := m.WriteOpusSampleWithGapFill(aid, data, pts, dur)
		if err != nil && err.Error() != "muxer is closed" {
			h264Logger.Error("failed to write Opus sample", "camera_id", r.cfg.CameraID, "error", err)
		} else if unfilled > 0 {
			h264Logger.Warn("Opus timestamp gap could not be filled", "camera_id", r.cfg.CameraID, "gap", unfilled)
		}
		return
	}
	if err := m.WriteSourceAudio(aid, data, pts, dur, shared); errors.Is(err, audiopipe.ErrDiscontinuity) {
		r.mu.Lock()
		if r.muxer == m {
			r.pendingRotate = true
			r.pendingFrameGap = "audio_discontinuity"
		}
		r.mu.Unlock()
	} else if err != nil && err.Error() != "muxer is closed" {
		h264Logger.Error("failed to write audio sample", "camera_id", r.cfg.CameraID, "error", err)
	}
}

func (r *H264Recorder) connectAndRecordRTSP(ctx context.Context) (error, bool) {
	r.obs = beginWriter(r.store, r.cfg.CameraID, r.cfg.StreamID, "rtsp").ExpectRevision(r.cfg.BindingRevision)
	defer r.obs.Release()
	defer func() {
		if ctx.Err() != nil {
			r.obs.Mark("stopped", "")
		} else {
			r.obs.Mark("gap", "input_ended")
		}
	}()
	attrs := r.connectionSpanAttributes("rtsp")
	u, err := base.ParseURL(r.cfg.RTSPURL)
	if err != nil {
		return fmt.Errorf("invalid RTSP URL: %w", err), false
	}
	// Inject credentials from config if URL doesn't have them.
	if u.User == nil && r.cfg.Username != "" {
		u.User = url.UserPassword(r.cfg.Username, r.cfg.Password)
	}
	client := &gortsplib.Client{
		Scheme:       u.Scheme,
		Host:         u.Host,
		Protocol:     rtspTransportProtocol(r.cfg.RTSPTransport),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	ctx, err = observability.RunBusinessOperation(ctx, "recorder.rtsp.connect", func(context.Context) error { return client.Start() }, attrs...)
	if err != nil {
		return fmt.Errorf("client start: %w", err), false
	}
	defer client.Close()

	var desc *description.Session
	ctx, err = observability.RunBusinessOperation(ctx, "recorder.rtsp.describe", func(context.Context) error {
		var err error
		desc, _, err = client.Describe(u)
		return err
	}, attrs...)
	if err != nil {
		return fmt.Errorf("DESCRIBE: %w", err), false
	}
	var forma *format.H264
	medi := desc.FindFormat(&forma)
	if medi == nil {
		return fmt.Errorf("H264 media not found in stream"), false
	}
	rtpDec, err := forma.CreateDecoder()
	if err != nil {
		return fmt.Errorf("create RTP decoder: %w", err), false
	}
	ctx, err = observability.RunBusinessOperation(ctx, "recorder.rtsp.setup_video", func(context.Context) error {
		_, err := client.Setup(desc.BaseURL, medi, 0, 0)
		return err
	}, attrs...)
	if err != nil {
		return fmt.Errorf("SETUP: %w", err), false
	}

	// Store initial parameter sets from SDP.
	// This ensures SPS/PPS are available even if the RTSP source does not
	// repeat them in-band before each IDR frame (common in lightweight implementations).
	if forma.SPS != nil {
		r.sps = append([]byte(nil), forma.SPS...)
	}
	if forma.PPS != nil {
		r.pps = append([]byte(nil), forma.PPS...)
	}

	// Audio setup: find AAC or G.711 format if AudioEnabled.
	var audioDec *rtpmpeg4audio.Decoder
	var audioForma *format.MPEG4Audio
	var g711Dec *rtplpcm.Decoder
	r.mu.Lock()
	r.rawAudio = nil
	r.audioCodec = ""
	r.audioMuxerConfig = nil
	r.mu.Unlock()
	var g711Forma *format.G711
	var audioMedi *description.Media
	audioAlive := make(chan struct{}, 1)
	noteAudio := func() {
		select {
		case audioAlive <- struct{}{}:
		default:
		}
	}
	if r.cfg.AudioEnabled {
		// Try AAC first
		if r.cfg.ExpectedAudio == "" || r.cfg.ExpectedAudio == "aac" {
			audioMedi = desc.FindFormat(&audioForma)
		}
		if audioMedi != nil {
			ad, err := audioForma.CreateDecoder()
			if err != nil {
				h264Logger.Warn("audio decoder creation failed, continuing video-only", "camera_id", r.cfg.CameraID, "error", err)
			} else {
				audioDec = ad
				if _, err := client.Setup(desc.BaseURL, audioMedi, 0, 1); err != nil {
					h264Logger.Warn("audio SETUP failed, continuing video-only", "camera_id", r.cfg.CameraID, "error", err)
					audioDec = nil
				} else {
					if audioForma.Config != nil {
						if enc, err := audioForma.Config.Marshal(); err == nil {
							r.audioMuxerConfig = enc
						}
					}
					r.audioCodec = "aac"
					h264Logger.Info("AAC audio track detected", "camera_id", r.cfg.CameraID)
				}
			}
		}
		// If no AAC, try G.711
		if audioDec == nil && (r.cfg.ExpectedAudio == "" || r.cfg.ExpectedAudio == "pcma" || r.cfg.ExpectedAudio == "pcmu") {
			audioMedi = desc.FindFormat(&g711Forma)
			if audioMedi != nil {
				dec := &rtplpcm.Decoder{BitDepth: 8, ChannelCount: 1}
				if err := dec.Init(); err != nil {
					h264Logger.Warn("G.711 decoder init failed", "camera_id", r.cfg.CameraID, "error", err)
				} else {
					g711Dec = dec
					if _, err := client.Setup(desc.BaseURL, audioMedi, 0, 1); err != nil {
						h264Logger.Warn("G.711 audio SETUP failed, continuing video-only", "camera_id", r.cfg.CameraID, "error", err)
						g711Dec = nil
					} else {
						r.audioCodec = "g711"
						r.g711MULaw = g711Forma.MULaw
						r.g711SampleRate = g711Forma.SampleRate
						muLawByte := byte(0)
						if g711Forma.MULaw {
							muLawByte = 1
						}
						rate := g711Forma.SampleRate
						r.audioMuxerConfig = []byte{muLawByte, byte(rate >> 24), byte(rate >> 16), byte(rate >> 8), byte(rate)}
						h264Logger.Info("G.711 audio track detected", "camera_id", r.cfg.CameraID, "mulaw", g711Forma.MULaw, "rate", rate)
					}
				}
			}
		}
		if audioDec == nil && g711Dec == nil {
			src, setupErr := setupG726(client, desc, r.paused.Load, noteAudio)
			if setupErr != nil {
				return fmt.Errorf("G.726 SETUP: %w", setupErr), false
			}
			r.mu.Lock()
			r.rawAudio = src
			r.mu.Unlock()
			if src != nil {
				h264Logger.Info("preserving G.726 packet archive", "camera_id", r.cfg.CameraID)
			} else {
				h264Logger.Warn("no supported audio format found in stream", "camera_id", r.cfg.CameraID)
			}
		}
		if err := admitRTSPAudio(desc, r.cfg.RequireAudio, r.cfg.ExpectedAudio, r.audioCodec, r.audioMuxerConfig, r.rawAudio, g711Forma, audioForma); err != nil {
			return err, false
		}
	}

	r.obs.Mark("waiting_keyframe", "")
	frameAlive := make(chan struct{}, 1)
	r.frameCh = make(chan videoQueuedFrame, r.cfg.RingBufCap)
	r.dropped.Store(0)
	r.lostVideo = false
	r.sourceFrameStep = 0
	writerDone := make(chan struct{})
	go r.writeFrames(writerDone)

	aacClock := newAACSampleClock(r.audioMuxerConfig)
	timedRTSP := r.rawAudio != nil || (r.cfg.rtspSourceClock || (r.cfg.RequireAudio && r.cfg.AudioEnabled)) &&
		(r.audioCodec == "" || g711Dec != nil || (audioDec != nil && aacClock.rate == audioForma.ClockRate()))
	clock := rtspVideoClock{sps: r.sps}
	client.OnPacketRTP(medi, forma, func(pkt *rtp.Packet) {
		// A fragmented IDR ends on a continuation packet. Prime the shared
		// clock on the start fragment, where the format recognizes an IDR.
		if timedRTSP && forma.PTSEqualsDTS(pkt) {
			client.PacketPTS(medi, pkt)
		}
		au, err := rtpDec.Decode(pkt)
		if err != nil {
			if err != rtph264.ErrMorePacketsNeeded {
				r.lostVideo = true
			}
			if err != rtph264.ErrNonStartingPacketAndNoPrevious && err != rtph264.ErrMorePacketsNeeded {
				h264Logger.Error("RTP decode error", "camera_id", r.cfg.CameraID, "error", err)
			}
			return
		}
		// Signal frame received for watchdog
		select {
		case frameAlive <- struct{}{}:
		default:
		}
		// PTS monotonicity check — warn only, never drop frames
		if prevPTS := r.lastPTS.Load(); prevPTS > 0 {
			if result := checkPTSMonotonicity(prevPTS, int64(pkt.Timestamp)); result.Anomaly != ptsAnomalyNone {
				logPTSAnomaly(h264Logger, r.cfg.CameraID, result)
			}
		}
		r.lastPTS.Store(int64(pkt.Timestamp))
		// Fan-out to all stream consumers (HLS, WebRTC, etc.)
		if r.Hub != nil {
			r.Hub.Broadcast(int64(pkt.Timestamp), au, nalutil.IsIDR(au, false))
		}
		owned := make([][]byte, len(au))
		for i, nalu := range au {
			owned[i] = bytes.Clone(nalu)
		}
		frame := videoQueuedFrame{nalus: owned}
		if !timedRTSP || clock.timeFrame(&frame, client, medi, pkt, forma.ClockRate(), h264Logger, r.cfg.CameraID) {
			r.enqueueVideo(frame)
		}
	})

	// Audio RTP handler.
	if audioDec != nil {
		// AAC handler
		client.OnPacketRTP(audioMedi, audioForma, func(pkt *rtp.Packet) {
			aus, err := audioDec.Decode(pkt)
			if err != nil {
				if err != rtpmpeg4audio.ErrMorePacketsNeeded {
					h264Logger.Error("audio RTP decode error", "camera_id", r.cfg.CameraID, "error", err)
				}
				return
			}
			var packetPTS int64
			var hasPTS bool
			if timedRTSP {
				packetPTS, hasPTS = client.PacketPTS(audioMedi, pkt)
			}
			for i, aacData := range aus {
				if len(aacData) > 0 && (!timedRTSP || hasPTS) {
					noteAudio()
				}
				if r.Hub != nil {
					r.Hub.BroadcastAudio(int64(pkt.Timestamp), model.AudioAAC, aacData)
				}
				if timedRTSP {
					if hasPTS {
						samplePTS := packetPTS + int64(i)*int64(aacClock.samples)
						r.writeMediaAudioSample(aacData, aacClock.next(), rtpTime(samplePTS, aacClock.rate), nil)
					}
					continue
				}
				r.mu.Lock()
				m := r.muxer
				aid := r.audioTrackID
				start := r.segStart
				r.mu.Unlock()
				if m != nil && aid > 0 && r.obs.Owns() {
					pts := time.Since(start)
					dur := 1024 * time.Second / time.Duration(audioForma.ClockRate())
					if err := m.WriteAudioSample(aid, aacData, pts, dur); err != nil {
						if err.Error() != "muxer is closed" {
							h264Logger.Error("failed to write audio sample", "camera_id", r.cfg.CameraID, "error", err)
						}
					}
				}
			}
		})
	} else if g711Dec != nil {
		// G.711 handler
		client.OnPacketRTP(audioMedi, g711Forma, func(pkt *rtp.Packet) {
			data, err := g711Dec.Decode(pkt)
			if err != nil {
				h264Logger.Error("G.711 RTP decode error", "camera_id", r.cfg.CameraID, "error", err)
				return
			}
			if r.Hub != nil {
				r.Hub.BroadcastAudio(int64(pkt.Timestamp), model.AudioG711, data)
			}
			if len(data) > 0 {
				noteAudio()
			}
			if timedRTSP {
				if pts, ok := client.PacketPTS(audioMedi, pkt); ok {
					r.writeMediaAudioSample(data, rtpTime(int64(len(data)), g711Forma.SampleRate), rtpTime(pts, g711Forma.SampleRate), nil)
				}
				return
			}
			r.writeMediaAudioSample(data, rtpTime(int64(len(data)), g711Forma.SampleRate), 0, nil)
		})
	}

	// Mark reconnect info for the first segment after recovery.
	if !r.disconnectedAt.IsZero() {
		r.reconnectTime = time.Now()
		r.hasPendingReconnect = true
		h264Logger.Info("connection restored after reconnection",
			"camera_id", r.cfg.CameraID,
			"downtime", r.reconnectTime.Sub(r.disconnectedAt).String(),
			"retry_count", r.retryCount)
	}

	r.setStatus(model.StatusRecording)
	_, err = observability.RunBusinessOperation(ctx, "recorder.rtsp.play", func(context.Context) error {
		_, err := client.Play(nil)
		return err
	}, attrs...)
	if err != nil {
		client.Close()
		close(r.frameCh)
		<-writerDone
		return fmt.Errorf("PLAY: %w", err), false
	}
	errCh := make(chan error, 1)
	go func() { errCh <- client.Wait() }()

	// Frame watchdog: detect "RTSP alive but no data" state.
	// When gortsplib receives RTSP keep-alives (GET_PARAMETER), it resets the
	// ReadTimeout, so client.Wait() can block indefinitely even with no frames.
	// The watchdog closes the connection if no frame arrives within the timeout.
	stopWatchdog := make(chan struct{})
	watchdogDone := make(chan struct{})
	go watchRTSP(ctx, r.cfg.FrameWatchdogTimeout, frameAlive, audioAlive, stopWatchdog, watchdogDone, r.cfg.AudioEnabled && r.cfg.RequireAudio, r.paused.Load, func(reason string) {
		r.obs.Mark("gap", reason)
		h264Logger.Warn("RTSP track watchdog timeout", "camera_id", r.cfg.CameraID, "reason", reason)
		client.Close()
	})

	select {
	case err := <-errCh:
		close(stopWatchdog)
		<-watchdogDone
		close(r.frameCh)
		<-writerDone
		r.closeCurrentSegment()
		return err, true
	case <-ctx.Done():
		close(stopWatchdog)
		<-watchdogDone
		client.Close()
		close(r.frameCh)
		<-writerDone
		r.closeCurrentSegment()
		return ctx.Err(), true
	}
}

func (r *H264Recorder) writeFrames(done chan struct{}) {
	defer func() {
		if panicErr := recover(); panicErr != nil {
			buf := make([]byte, 4096)
			buf = buf[:runtime.Stack(buf, false)]
			h264Logger.Error("PANIC recovered in writeFrames", "camera_id", r.cfg.CameraID, "panic", panicErr, "stack", string(buf))
		}
	}()

	defer close(done)
	var anchor time.Time
	var anchorDTS time.Duration
	fullGOP := false
	for queued := range r.frameCh {

		if r.muxer != nil && !r.obs.Owns() {
			r.closeCurrentSegment()
		}
		if queued.discontinuity {
			anchor = time.Time{}
			r.closeCurrentSegment()
			r.obs.Mark("gap", "video_discontinuity")
			r.pendingFrameGap = "video_discontinuity"
			r.sourceFrameStep = 0
			fullGOP = false
		}
		if queued.audio != nil {
			if r.cfg.AudioEnabled && (!r.paused.Load() || queued.audio.IsSeqHeader) {
				f := *queued.audio
				if frameAudioChanged(f, r.audioCodec, r.audioMuxerConfig) {
					r.closeCurrentSegment()
					r.mu.Lock()
					r.frameAudioState = frameAudioState{}
					r.mu.Unlock()
				}

				r.handleMediaAudioFrame(f)
			}
			continue
		}
		if !queued.hasDTS {
			queued.dts = queued.pts
		}
		paused := r.paused.Load()
		vclNALUs := make([][]byte, 0, len(queued.nalus))
		key, pictureSize := false, 0
		for _, nalu := range queued.nalus {
			if len(nalu) == 0 {
				continue
			}
			switch nalu[0] & 0x1f {
			case 1, 5:
				vclNALUs = append(vclNALUs, nalu)
				key = key || nalu[0]&0x1f == 5
				pictureSize += len(nalu)
			case 7:
				if !paused {
					if r.sps != nil && !bytes.Equal(r.sps, nalu) {
						h264Logger.Info("SPS change detected, rotating segment", "camera_id", r.cfg.CameraID)
						r.closeCurrentSegment()
					}
					r.sps = bytes.Clone(nalu)
				}
			case 8:
				if !paused {
					if r.pps != nil && !bytes.Equal(r.pps, nalu) {
						h264Logger.Info("PPS change detected, rotating segment", "camera_id", r.cfg.CameraID)
						r.closeCurrentSegment()
					}
					r.pps = bytes.Clone(nalu)
				}
			}
		}
		if len(vclNALUs) == 0 {
			continue
		}
		if paused {
			// Timestamp-less preroll cannot be mixed into the RTSP source clock.
			if queued.sourceTime && (r.cfg.rtspSourceClock || r.rawAudio != nil) {
				continue
			}
			data, err := h264.AnnexB(vclNALUs).Marshal()
			if err == nil {
				r.preroll.Push(data, key)
			}
			continue
		}
		if !key {
			r.cfg.Adaptive.ObservePFrame(pictureSize)
		}
		adaptiveRTSP := r.cfg.rtspSourceClock && queued.sourceTime && r.cfg.Adaptive != nil
		if !adaptiveRTSP && !r.cfg.Adaptive.ShouldWrite(key, time.Now()) {
			continue
		}
		if r.sps == nil || r.pps == nil {
			continue
		}

		rotateMode := false
		if adaptiveRTSP {
			write, nextFull := r.cfg.Adaptive.selectRTSPFrame(key, fullGOP, time.Now())
			if !write {
				// Hold the last sparse picture on the source clock while audio
				// continues. Include skipped pictures up to EOF or shutdown.
				if r.muxer != nil && r.segmentUsesSourceTime && queued.dts > r.lastSourceDTS {
					if err := r.muxer.SetLastVideoSampleDuration(r.trackID, queued.dts-r.lastSourceDTS); err != nil {
						h264Logger.Error("failed to extend sparse picture", "camera_id", r.cfg.CameraID, "error", err)
					}
				}
				continue
			}
			rotateMode = fullGOP != nextFull
			fullGOP = nextFull
		}

		if queued.sourceTime && r.muxer != nil && r.segmentUsesSourceTime {
			delta := queued.dts - r.lastSourceDTS
			if delta < 0 {
				anchor = time.Time{}
				if !queued.hasDTS {
					h264Logger.Warn("dropping regressed source timestamp", "camera_id", r.cfg.CameraID)
					continue
				}
				r.closeCurrentSegment()
				r.pendingFrameGap = "timestamp_regression"
				r.sourceFrameStep = 0
			} else if delta > 0 {
				if err := r.muxer.SetLastVideoSampleDuration(r.trackID, delta); err != nil {
					h264Logger.Error("failed to update source video duration", "camera_id", r.cfg.CameraID, "error", err)
					continue
				}
				r.sourceFrameStep = delta
				if r.source != nil {
					r.source.TailEstimated = false
				}
			}
		}
		// Rotate at IDR boundary once segment duration is reached. This avoids
		// closing mid-GOP and dropping frames until the next keyframe.
		if r.muxer != nil && key && (r.pendingRotate || rotateMode || (queued.sourceTime && r.cfg.SegmentDur > 0 && queued.dts-r.segmentSourceStart >= r.cfg.SegmentDur) ||
			(adaptiveRTSP && time.Since(r.segStart) >= r.cfg.SegmentDur)) {
			r.closeCurrentSegment()
		}
		if rotateMode {
			// A sparse hold must not become the first full-rate sample's
			// provisional duration when the new segment has no next sample yet.
			r.sourceFrameStep = 0
		}

		// Wait for an IDR frame before starting a new segment.
		// Without this, segments may start with P-frames that have no reference,
		// causing black/gray output until the first IDR appears.
		if r.muxer == nil && !key {
			continue
		}
		if r.muxer == nil {
			source, e := sourceForTask(r.obs, r.cfg.DB, r.cfg.CameraID, r.cfg.StreamID, r.cfg.derived)
			if e != nil {
				r.obs.Mark("gap", "binding_unconfirmed")
				continue
			}
			if !r.obs.Admit() {
				continue
			}
			tempPath, finalPath, err := r.store.CreateSegment(r.cfg.CameraID, string(model.FormatH264))
			if err != nil {
				h264Logger.Error("failed to create segment", "camera_id", r.cfg.CameraID, "error", err)
				continue
			}
			m := muxer.NewRecordingMuxer(tempPath)
			trackID, err := m.AddH264Track(r.sps, r.pps)
			if err != nil {
				h264Logger.Error("failed to add H264 track", "camera_id", r.cfg.CameraID, "error", err)
				// Clean up empty temp file on muxer init failure
				os.Remove(tempPath)
				continue
			}
			r.trackID = trackID
			// Add audio track if its configuration is available. Opus uses
			// the muxer's fixed RTP Opus configuration and needs no sequence header.
			r.mu.Lock()
			audioTrackID := 0
			if r.audioCodec == "opus" || (len(r.audioMuxerConfig) > 0 && r.audioCodec != "") {
				aID, err := m.AddAudioTrack(r.audioCodec, r.audioMuxerConfig)
				if err != nil {
					h264Logger.Error("failed to add audio track", "camera_id", r.cfg.CameraID, "codec", r.audioCodec, "error", err)
				} else {
					audioTrackID = aID
				}
			}
			r.audioTrackID = audioTrackID
			r.muxer = m
			r.source = source
			r.segStart = time.Now()
			r.captureStart = queued.received
			if r.captureStart.IsZero() {
				r.captureStart = r.segStart
			}
			if queued.sourceTime {
				if anchor.IsZero() || queued.dts < anchorDTS {
					anchor = r.captureStart
					anchorDTS = queued.dts
				}
				r.captureStart = anchor.Add(queued.dts - anchorDTS)
				if r.source != nil {
					r.source.Clock = "mapped_dts"
				}
			}
			r.segmentUsesSourceTime = queued.sourceTime
			r.segmentSourceStart = queued.dts
			r.lastSourceDTS = queued.dts
			r.mu.Unlock()
			r.curTempPath = tempPath
			r.curFinalPath = finalPath
			r.lastFrameTime = r.segStart
			r.frameCount = 0
		}
		now := time.Now()
		pts := now.Sub(r.segStart)
		duration := now.Sub(r.lastFrameTime)
		dts := pts
		if queued.sourceTime && r.segmentUsesSourceTime {
			dts = queued.dts - r.segmentSourceStart
			pts = queued.pts - r.segmentSourceStart
			duration = r.sourceFrameStep
			r.lastSourceDTS = queued.dts
		}
		r.lastFrameTime = now
		if err := r.muxer.WriteTimedVideoAccessUnit(r.trackID, vclNALUs, dts, pts, duration); err != nil {
			h264Logger.Error("failed to write sample", "camera_id", r.cfg.CameraID, "error", err)
			continue
		}
		r.lastVideoWrite.Store(time.Now().UnixMilli())
		if r.frameCount == 0 {
			r.obs.Mark("media_ready", "")
			r.obs.Mark("writing", "")
		}
		r.frameCount++
		if r.source != nil {
			r.source.TailEstimated = true
		}
		if !r.pendingRotate && time.Since(r.segStart) >= r.cfg.SegmentDur {
			r.pendingRotate = true
		}
	}
}

func (r *H264Recorder) closeCurrentSegment() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeCurrentSegmentLocked()
}

// closeCurrentSegmentLocked finalizes the active segment. Caller must hold r.mu.
func (r *H264Recorder) closeCurrentSegmentLocked() {
	if r.muxer == nil {
		return
	}
	defer func() {
		r.curTempPath, r.curFinalPath = "", ""
		r.frameCount = 0
		r.muxer = nil
		r.audioTrackID = 0
		r.pendingRotate = false
	}()

	baseCtx := observability.DetachedContext(r.runCtx)
	_, span := observability.StartBusinessSpan(baseCtx, "recording.segment.finalize",
		attribute.String("nvr.camera.id", r.cfg.CameraID),
		attribute.String("nvr.stream.id", streamIDOrCameraID(r.cfg.StreamID, r.cfg.CameraID)),
		attribute.String("nvr.recording.format", "h264"),
		attribute.Int("nvr.recording.frame_count", r.frameCount),
	)
	var finalizeErr error
	defer func() { observability.EndBusinessSpan(span, finalizeErr) }()
	if err := r.muxer.Close(); err != nil {
		finalizeErr = err
		h264Logger.ErrorContext(baseCtx, "failed to close muxer", "camera_id", r.cfg.CameraID, "error", err)
		if r.curTempPath != "" {
			os.Remove(r.curTempPath)
		}
		return
	}

	if r.cfg.AudioEnabled && r.rawAudio == nil && !r.muxer.HasAudioSamples() {
		h264Logger.Warn("segment missing audio", "camera_id", r.cfg.CameraID, "required", r.cfg.RequireAudio, "state", "missing_audio")
		if r.cfg.RequireAudio {
			r.obs.Mark("gap", "required_audio_missing")
			finalizeErr = fmt.Errorf("required audio missing")
			os.Remove(r.curTempPath)
			return
		}
	}
	if err := r.rawAudio.commit(r.curTempPath, r.segmentSourceStart, r.segmentUsesSourceTime); err != nil {
		finalizeErr = err
		h264Logger.ErrorContext(baseCtx, "incomplete G.726 recording, not publishing", "camera_id", r.cfg.CameraID, "error", err)
		os.Remove(r.curTempPath)
		return
	}
	rec := segmentMetadata(r.cfg.CameraID, streamIDOrCameraID(r.cfg.StreamID, r.cfg.CameraID), r.curFinalPath, model.FormatH264, r.segStart, r.frameCount)
	if !r.captureStart.IsZero() {
		rec.StartedAt = r.captureStart
	}
	rec.Source = r.source
	rec.GapReason = r.pendingFrameGap
	if rec.Source != nil {
		snapshotTracks(rec.Source, r.muxer, r.rawAudio != nil)
	}
	duration := r.muxer.IndexDuration()
	rec.Duration = duration.Seconds()
	rec.EndedAt = rec.StartedAt.Add(duration)
	if r.hasPendingReconnect {
		rec.ReconnectedAt = r.reconnectTime
		rec.GapReason = r.gapReason
	}
	if r.rawAudio != nil {
		r.obs.Mark("audio", "g726")
	} else if r.muxer.HasAudioSamples() {
		r.obs.Mark("audio", r.muxer.OutputAudioCodec(r.audioCodec))
	} else if r.cfg.AudioEnabled {
		r.obs.Mark("audio", "video_only")
	}
	if err := commitSegment(baseCtx, r.store, r.cfg.DB, r.cfg.EventBus, r.curTempPath, rec); err != nil {
		markCommitError(r.obs, rec.FilePath)
		finalizeErr = err
		h264Logger.ErrorContext(baseCtx, "failed to commit recording segment", "camera_id", r.cfg.CameraID, "error", err)
		return
	}

	if r.cfg.DB != nil {
		r.obs.Mark("indexed", rec.ID)
	}
	// Publish RecorderReconnected event if this was the first segment after recovery.
	r.pendingFrameGap = ""
	if r.hasPendingReconnect && r.cfg.DB != nil {
		if r.cfg.EventBus != nil {
			downtime := r.reconnectTime.Sub(r.disconnectedAt)
			r.cfg.EventBus.Publish(context.Background(), event.TopicRecorderReconnected, event.RecorderReconnected{
				CameraID:       r.cfg.CameraID,
				DisconnectedAt: r.disconnectedAt.Format(time.RFC3339Nano),
				ReconnectedAt:  r.reconnectTime.Format(time.RFC3339Nano),
				Downtime:       downtime.String(),
				RetryCount:     r.retryCount,
				GapReason:      r.gapReason,
				RecordingID:    rec.ID,
			})
			// Clear pending state — only the first segment carries reconnection metadata.
		}
		r.hasPendingReconnect = false
		r.disconnectedAt = time.Time{}
		r.reconnectTime = time.Time{}
		r.retryCount = 0
		r.gapReason = ""
	}

	// Update metrics for completed segment
	if r.frameCount > 0 && r.curFinalPath != "" {
		r.recordSegmentCreated()
		if rec.FileSize > 0 {
			r.recordBytes(rec.FileSize)
		}
	}

}
