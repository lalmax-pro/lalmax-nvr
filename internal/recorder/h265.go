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
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtplpcm"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"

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

var h265Logger = slog.Default().With("component", "h265-recorder")

// H265Config holds configuration for the H265 recorder.
type H265Config struct {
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
	FrameSource     func(ctx context.Context) (media.FrameSubscription, error)
	rtspSourceClock bool
}

// H265Recorder records H.265/HEVC video from an RTSP source.
type H265Recorder struct {
	source       *model.RecordingSource
	captureStart time.Time
	obs          *storage.WriterObservation
	lostVideo    bool // owned by the single frame producer
	rawAudio     *g726Source
	cfg          H265Config
	store        SegmentStore
	metrics      *metrics.Metrics

	mu      sync.Mutex
	status  model.RecorderStatus
	cancel  context.CancelFunc
	done    chan struct{}
	runCtx  context.Context
	paused  atomic.Bool
	preroll *prerollRing

	muxer        *muxer.MP4Muxer
	trackID      int
	audioTrackID int
	frameAudioState
	curFinalPath          string
	curTempPath           string
	segStart              time.Time
	frameCount            int
	lastFrameTime         time.Time
	segmentSourceStart    time.Duration
	segmentUsesSourceTime bool
	lastSourceDTS         time.Duration
	sourceFrameStep       time.Duration

	vps []byte
	sps []byte
	pps []byte
	Hub *model.StreamHub // Frame fan-out to multiple consumers (HLS, WebRTC, etc.)

	frameCh chan videoQueuedFrame
	dropped atomic.Int64
	lastPTS atomic.Int64 // tracks last RTP PTS for monotonicity check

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
func (r *H265Recorder) GetHub() *model.StreamHub { return r.Hub }

// VPS returns the current H265 Video Parameter Set NAL unit (without start bytes).
func (r *H265Recorder) VPS() []byte { return r.vps }

// SPS returns the current H265 Sequence Parameter Set NAL unit (without start bytes).
func (r *H265Recorder) SPS() []byte { return r.sps }

// PPS returns the current H265 Picture Parameter Set NAL unit (without start bytes).
func (r *H265Recorder) PPS() []byte { return r.pps }

// AudioEnabled returns whether this recorder has audio configured.
func (r *H265Recorder) AudioEnabled() bool { return r.cfg.AudioEnabled }

// AudioCodec returns the audio codec type ("aac" or "g711"), or empty string if no audio.
func (r *H265Recorder) AudioCodec() string { r.mu.Lock(); defer r.mu.Unlock(); return r.audioCodec }

// AudioMuxerConfig returns the AudioSpecificConfig bytes for AAC, or nil if no audio.
func (r *H265Recorder) AudioMuxerConfig() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Clone(r.audioMuxerConfig)
}

// SourceURL returns the configured RTSP source URL.
func (r *H265Recorder) SourceURL() string { return r.cfg.RTSPURL }

// incActive increments the active recordings gauge if metrics is available.
func (r *H265Recorder) incActive() {
	if r.metrics != nil {
		r.metrics.ActiveRecordings.Inc()
	}
}

// decActive decrements the active recordings gauge if metrics is available.
func (r *H265Recorder) decActive() {
	if r.metrics != nil {
		r.metrics.ActiveRecordings.Dec()
	}
}

// recordSegmentCreated increments the segments created counter if metrics is available.
func (r *H265Recorder) recordSegmentCreated() {
	if r.metrics != nil {
		r.metrics.SegmentsCreated.WithLabelValues(r.cfg.CameraID, "h265").Inc()
	}
}

// recordBytes adds to the recording bytes counter if metrics is available.
func (r *H265Recorder) recordBytes(bytes int64) {
	if r.metrics != nil {
		r.metrics.RecordingBytesTotal.WithLabelValues(r.cfg.CameraID, "h265").Add(float64(bytes))
	}
}

// recordError increments the camera errors counter if metrics is available.
func (r *H265Recorder) recordError(errorType string) {
	if r.metrics != nil {
		r.metrics.CameraErrors.WithLabelValues(r.cfg.CameraID, errorType).Inc()
	}
}

var _ model.Recorder = (*H265Recorder)(nil)
var _ model.PausableRecorder = (*H265Recorder)(nil)

func NewH265Recorder(cfg H265Config, store SegmentStore, opts ...*metrics.Metrics) *H265Recorder {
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
	return &H265Recorder{
		cfg:     cfg,
		store:   store,
		metrics: m,
		status:  model.StatusStopped,
		preroll: newPrerollRing(2),
	}
}

func (r *H265Recorder) Start(ctx context.Context) error {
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

func (r *H265Recorder) Stop() error {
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
func (r *H265Recorder) Pause() {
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
	h265Logger.Info("recording paused", "camera_id", r.cfg.CameraID)
}

// Resume restarts writing frames to disk.
func (r *H265Recorder) Resume() {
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
	h265Logger.Info("recording resumed", "camera_id", r.cfg.CameraID)
}

// TriggerAdaptive promotes sparse recording to full-speed for hold.
func (r *H265Recorder) TriggerAdaptive(hold time.Duration) {
	r.cfg.Adaptive.Trigger(hold)
}

// IsPaused returns true if recording is paused.
func (r *H265Recorder) IsPaused() bool {
	return r.paused.Load()
}

func (r *H265Recorder) Status() model.RecorderStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *H265Recorder) setStatus(s model.RecorderStatus) {
	r.mu.Lock()
	r.status = s
	r.mu.Unlock()
}

func (r *H265Recorder) run(ctx context.Context) {
	defer func() {
		if panicErr := recover(); panicErr != nil {
			buf := make([]byte, 4096)
			buf = buf[:runtime.Stack(buf, false)]
			h265Logger.Error("PANIC recovered in run", "camera_id", r.cfg.CameraID, "panic", panicErr, "stack", string(buf))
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
		h265Logger.ErrorContext(ctx, "connection error, reconnecting", "camera_id", r.cfg.CameraID, "error", err, "backoff", backoff, "attempt", retryCount)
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

func (r *H265Recorder) connectionSpanAttributes(protocol string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("nvr.camera.id", r.cfg.CameraID),
		attribute.String("nvr.stream.id", streamIDOrCameraID(r.cfg.StreamID, r.cfg.CameraID)),
		attribute.String("nvr.media.protocol", protocol),
		attribute.String("nvr.media.encoding", "h265"),
		attribute.Int("nvr.connection.retry_count", r.retryCount),
	}
}

func (r *H265Recorder) connectAndRecord(ctx context.Context) (error, bool) {
	if r.cfg.FrameSource != nil {
		err, connected := r.connectAndRecordFrames(ctx)
		if connected || r.cfg.RTSPURL == "" || ctx.Err() != nil {
			return err, connected
		}
		if errors.Is(err, media.ErrFramesNotSupported) {
			h265Logger.Info("in-process frames unavailable, falling back to RTSP", "camera_id", r.cfg.CameraID)
			return r.connectAndRecordRTSP(ctx)
		}
		return err, connected
	}
	return r.connectAndRecordRTSP(ctx)
}

func (r *H265Recorder) connectAndRecordFrames(ctx context.Context) (error, bool) {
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

	h265Logger.Info("recording via in-process lalmax frames", "camera_id", r.cfg.CameraID)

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
	writerDone := make(chan struct{})
	go r.writeFrames(writerDone)

	if !r.disconnectedAt.IsZero() {
		r.reconnectTime = time.Now()
		r.hasPendingReconnect = true
		h265Logger.Info("connection restored after reconnection",
			"camera_id", r.cfg.CameraID,
			"downtime", r.reconnectTime.Sub(r.disconnectedAt).String(),
			"retry_count", r.retryCount)
	}
	r.setStatus(model.StatusRecording)

	stopWatchdog := make(chan struct{})
	watchdogDone := make(chan struct{})
	go runFrameWatchdog(ctx, r.cfg.FrameWatchdogTimeout, frameAlive, stopWatchdog, watchdogDone, func() {
		h265Logger.Warn("frame watchdog timeout, closing in-process subscription",
			"camera_id", r.cfg.CameraID, "timeout", r.cfg.FrameWatchdogTimeout)
		_ = sub.Close()
	})

	connected := false
	errCh := make(chan error, 1)
	go func() {
		errCh <- r.consumeVideoFrames(ctx, sub, frameAlive, &connected)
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

func (r *H265Recorder) consumeVideoFrames(ctx context.Context, sub media.FrameSubscription, alive chan struct{}, connected *bool) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-sub.Err():
			if ok && err != nil {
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
			if frame.Kind != media.FrameVideo || (len(frame.NALUs) == 0 && len(frame.Data) < 6) {
				continue
			}
			if frame.Codec != "" && frame.Codec != "h265" {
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
				r.Hub.Broadcast(frame.PTS.Milliseconds(), nalus, frame.IsKey || nalutil.IsIDR(nalus, true))
			}
			timed := frame.HasDTS && r.cfg.Adaptive == nil
			if frame.ReceivedAt.IsZero() {
				frame.ReceivedAt = time.Now()
			}
			select {
			case r.frameCh <- videoQueuedFrame{received: frame.ReceivedAt, nalus: nalus, dts: frame.DTS, pts: frame.PTS, hasDTS: timed, sourceTime: timed, discontinuity: r.lostVideo || frame.GapBefore}:
				r.lostVideo = false
			default:
				r.lostVideo = true
				d := r.dropped.Add(1)
				if r.metrics != nil {
					r.metrics.RecorderRingBufferDropsTotal.WithLabelValues(r.cfg.CameraID).Inc()
				}
				if d%100 == 1 {
					h265Logger.Warn("ring buffer full, dropped frames", "camera_id", r.cfg.CameraID, "dropped", d)
				}
			}
		}
	}
}

func (r *H265Recorder) handleMediaAudioFrame(frame media.MediaFrame) {
	if frame.ReceivedAt.IsZero() {
		publishFrameAudio(r.Hub, frame)
	}
	r.mu.Lock()
	dur := r.frameAudioState.prepare(frame)
	r.mu.Unlock()
	if dur > 0 {
		r.writeAudioSample(frame.Data, dur, frame.PTS)
	}
}

func (r *H265Recorder) writeAudioSample(data []byte, dur, sourcePTS time.Duration) {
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
			h265Logger.Error("failed to write Opus sample", "camera_id", r.cfg.CameraID, "error", err)
		} else if unfilled > 0 {
			h265Logger.Warn("Opus timestamp gap could not be filled", "camera_id", r.cfg.CameraID, "gap", unfilled)
		}
		return
	}
	if err := m.WriteAudioSample(aid, data, pts, dur); err != nil && err.Error() != "muxer is closed" {
		h265Logger.Error("failed to write audio sample", "camera_id", r.cfg.CameraID, "error", err)
	}
}

func (r *H265Recorder) connectAndRecordRTSP(ctx context.Context) (error, bool) {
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
	var forma *format.H265
	medi := desc.FindFormat(&forma)
	if medi == nil {
		return fmt.Errorf("H265 media not found in stream"), false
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
				h265Logger.Warn("audio decoder creation failed, continuing video-only", "camera_id", r.cfg.CameraID, "error", err)
			} else {
				audioDec = ad
				if _, err := client.Setup(desc.BaseURL, audioMedi, 0, 1); err != nil {
					h265Logger.Warn("audio SETUP failed, continuing video-only", "camera_id", r.cfg.CameraID, "error", err)
					audioDec = nil
				} else {
					if audioForma.Config != nil {
						if enc, err := audioForma.Config.Marshal(); err == nil {
							r.audioMuxerConfig = enc
						}
					}
					r.audioCodec = "aac"
					h265Logger.Info("AAC audio track detected", "camera_id", r.cfg.CameraID)
				}
			}
		}
		// If no AAC, try G.711
		if audioDec == nil && (r.cfg.ExpectedAudio == "" || r.cfg.ExpectedAudio == "pcma" || r.cfg.ExpectedAudio == "pcmu") {
			audioMedi = desc.FindFormat(&g711Forma)
			if audioMedi != nil {
				dec := &rtplpcm.Decoder{BitDepth: 8, ChannelCount: 1}
				if err := dec.Init(); err != nil {
					h265Logger.Warn("G.711 decoder init failed", "camera_id", r.cfg.CameraID, "error", err)
				} else {
					g711Dec = dec
					if _, err := client.Setup(desc.BaseURL, audioMedi, 0, 1); err != nil {
						h265Logger.Warn("G.711 audio SETUP failed, continuing video-only", "camera_id", r.cfg.CameraID, "error", err)
						g711Dec = nil
					} else {
						r.audioCodec = "g711"
						r.g711MULaw = g711Forma.MULaw
						r.g711SampleRate = g711Forma.SampleRate
						// Build config for muxer: 1 byte muLaw flag + 4 bytes sample rate
						muLawByte := byte(0)
						if g711Forma.MULaw {
							muLawByte = 1
						}
						rate := g711Forma.SampleRate
						r.audioMuxerConfig = []byte{muLawByte, byte(rate >> 24), byte(rate >> 16), byte(rate >> 8), byte(rate)}
						h265Logger.Info("G.711 audio track detected", "camera_id", r.cfg.CameraID, "mulaw", g711Forma.MULaw, "rate", rate)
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
				h265Logger.Info("preserving G.726 packet archive", "camera_id", r.cfg.CameraID)
			} else {
				h265Logger.Warn("no supported audio format found in stream", "camera_id", r.cfg.CameraID)
			}
		}
		if err := admitRTSPAudio(desc, r.cfg.RequireAudio, r.cfg.ExpectedAudio, r.audioCodec, r.audioMuxerConfig, r.rawAudio, g711Forma, audioForma); err != nil {
			return err, false
		}
	}

	// Store initial parameter sets from SDP
	if forma.VPS != nil {
		r.vps = append([]byte(nil), forma.VPS...)
	}
	if forma.SPS != nil {
		r.sps = append([]byte(nil), forma.SPS...)
	}
	if forma.PPS != nil {
		r.pps = append([]byte(nil), forma.PPS...)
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
	clock := rtspVideoClock{hevc: true, sps: r.sps, pps: r.pps}
	client.OnPacketRTP(medi, forma, func(pkt *rtp.Packet) {
		// A fragmented IDR ends on a continuation packet. Prime the shared
		// clock on the start fragment, where the format recognizes an IDR.
		if timedRTSP && forma.PTSEqualsDTS(pkt) {
			client.PacketPTS(medi, pkt)
		}
		au, err := rtpDec.Decode(pkt)
		if err != nil {
			if err != rtph265.ErrMorePacketsNeeded {
				r.lostVideo = true
			}
			if err != rtph265.ErrNonStartingPacketAndNoPrevious && err != rtph265.ErrMorePacketsNeeded {
				h265Logger.Error("RTP decode error", "camera_id", r.cfg.CameraID, "error", err)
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
				logPTSAnomaly(h265Logger, r.cfg.CameraID, result)
			}
		}
		r.lastPTS.Store(int64(pkt.Timestamp))
		// Fan-out to all stream consumers (HLS, WebRTC, etc.)
		if r.Hub != nil {
			r.Hub.Broadcast(int64(pkt.Timestamp), au, nalutil.IsIDR(au, true))
		}
		frame := videoQueuedFrame{received: time.Now(), nalus: make([][]byte, len(au))}
		for i, nalu := range au {
			frame.nalus[i] = bytes.Clone(nalu)
		}
		if timedRTSP && !clock.timeFrame(&frame, client, medi, pkt, forma.ClockRate(), h265Logger, r.cfg.CameraID) {
			return
		}
		frame.discontinuity = frame.discontinuity || r.lostVideo
		select {
		case r.frameCh <- frame:
			r.lostVideo = false
		default:
			r.lostVideo = true
			d := r.dropped.Add(1)
			if r.metrics != nil {
				r.metrics.RecorderRingBufferDropsTotal.WithLabelValues(r.cfg.CameraID).Inc()
			}
			if d%100 == 1 {
				h265Logger.Warn("ring buffer full, dropped frames", "camera_id", r.cfg.CameraID, "dropped", d)
			}
		}
	})

	// Audio RTP handler.
	if audioDec != nil {
		// AAC handler
		client.OnPacketRTP(audioMedi, audioForma, func(pkt *rtp.Packet) {
			aus, err := audioDec.Decode(pkt)
			if err != nil {
				if err != rtpmpeg4audio.ErrMorePacketsNeeded {
					h265Logger.Error("audio RTP decode error", "camera_id", r.cfg.CameraID, "error", err)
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
						r.writeAudioSample(aacData, aacClock.next(), rtpTime(samplePTS, aacClock.rate))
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
							h265Logger.Error("failed to write audio sample", "camera_id", r.cfg.CameraID, "error", err)
						}
					}
				}
			}
		})
	} else if g711Dec != nil {
		// G.711 handler — raw PCM, no complex decoding needed
		client.OnPacketRTP(audioMedi, g711Forma, func(pkt *rtp.Packet) {
			data, err := g711Dec.Decode(pkt)
			if err != nil {
				h265Logger.Error("G.711 RTP decode error", "camera_id", r.cfg.CameraID, "error", err)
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
					r.writeAudioSample(data, rtpTime(int64(len(data)), g711Forma.SampleRate), rtpTime(pts, g711Forma.SampleRate))
				}
				return
			}
			r.mu.Lock()
			m := r.muxer
			aid := r.audioTrackID
			start := r.segStart
			r.mu.Unlock()
			if m != nil && aid > 0 && r.obs.Owns() {
				pts := time.Since(start)
				// G.711: 8kHz, 8-bit, mono. Duration = len(data) / 8000 seconds.
				dur := time.Duration(len(data)) * time.Second / time.Duration(r.g711SampleRate)
				if dur < time.Millisecond {
					dur = time.Millisecond
				}
				if err := m.WriteAudioSample(aid, data, pts, dur); err != nil {
					if err.Error() != "muxer is closed" {
						h265Logger.Error("failed to write G.711 audio sample", "camera_id", r.cfg.CameraID, "error", err)
					}
				}
			}
		})
	}

	// Mark reconnect info for the first segment after recovery.
	if !r.disconnectedAt.IsZero() {
		r.reconnectTime = time.Now()
		r.hasPendingReconnect = true
		h265Logger.Info("connection restored after reconnection",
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
		h265Logger.Warn("RTSP track watchdog timeout", "camera_id", r.cfg.CameraID, "reason", reason)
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
func (r *H265Recorder) writeFrames(done chan struct{}) {
	defer func() {
		if panicErr := recover(); panicErr != nil {
			buf := make([]byte, 4096)
			buf = buf[:runtime.Stack(buf, false)]
			h265Logger.Error("PANIC recovered in writeFrames", "camera_id", r.cfg.CameraID, "panic", panicErr, "stack", string(buf))
		}
	}()

	defer close(done)
	var anchor time.Time
	var anchorDTS time.Duration
	fullGOP := false
	dropLeadingRASL := false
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
		paused := r.paused.Load()
		var picture [][]byte
		var randomAccess, rasl, trailing bool
		var size int
		for _, nalu := range queued.nalus {
			if len(nalu) < 2 {
				continue
			}
			typ := (nalu[0] >> 1) & 63
			if typ <= 31 {
				picture = append(picture, nalu)
				randomAccess = randomAccess || nalutil.IsH265RandomAccessNALU(nalu)
				rasl = rasl || typ == 8 || typ == 9
				trailing = trailing || typ <= 5
				size += len(nalu)
				continue
			}
			if paused {
				continue
			}
			var param *[]byte
			switch typ {
			case 32:
				param = &r.vps
			case 33:
				param = &r.sps
			case 34:
				param = &r.pps
			}
			if param != nil && !bytes.Equal(*param, nalu) {
				if *param != nil {
					h265Logger.Info("parameter set changed, rotating segment", "camera_id", r.cfg.CameraID, "nal_type", typ)
					r.closeCurrentSegment()
				}
				*param = bytes.Clone(nalu)
			}
		}
		if len(picture) == 0 {
			continue
		}
		if paused {
			// Timestamp-less preroll cannot be mixed into the RTSP source clock.
			if queued.sourceTime {
				continue
			}
			if data, err := h264.AnnexB(picture).Marshal(); err == nil {
				r.preroll.Push(data, randomAccess)
			}
			continue
		}
		if dropLeadingRASL && rasl {
			continue
		}
		if trailing {
			dropLeadingRASL = false
		}
		if !randomAccess {
			r.cfg.Adaptive.ObservePFrame(size)
		}
		adaptiveRTSP := r.cfg.rtspSourceClock && queued.sourceTime && r.cfg.Adaptive != nil
		if !adaptiveRTSP && !r.cfg.Adaptive.ShouldWrite(randomAccess, time.Now()) {
			continue
		}
		if r.vps == nil || r.sps == nil || r.pps == nil {
			continue
		}

		rotateMode := false
		if adaptiveRTSP {
			write, nextFull := r.cfg.Adaptive.selectRTSPFrame(randomAccess, fullGOP, time.Now())
			if !write {
				// Hold the last sparse picture on the source clock while audio
				// continues. Include skipped pictures up to EOF or shutdown.
				if r.muxer != nil && r.segmentUsesSourceTime && queued.dts > r.lastSourceDTS {
					if err := r.muxer.SetLastVideoSampleDuration(r.trackID, queued.dts-r.lastSourceDTS); err != nil {
						h265Logger.Error("failed to extend sparse picture", "camera_id", r.cfg.CameraID, "error", err)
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
				r.closeCurrentSegment()
				r.pendingFrameGap = "timestamp_regression"
				r.sourceFrameStep = 0
			} else if delta > 0 {
				if err := r.muxer.SetLastVideoSampleDuration(r.trackID, delta); err != nil {
					h265Logger.Error("failed to update source video duration", "camera_id", r.cfg.CameraID, "error", err)
					continue
				}
				r.sourceFrameStep = delta
				if r.source != nil {
					r.source.TailEstimated = false
				}
			}
		}
		// Rotate at a random access boundary once segment duration is reached.
		if r.muxer != nil && randomAccess && (r.pendingRotate || rotateMode || (queued.sourceTime && r.cfg.SegmentDur > 0 && queued.dts-r.segmentSourceStart >= r.cfg.SegmentDur) ||
			(adaptiveRTSP && time.Since(r.segStart) >= r.cfg.SegmentDur)) {
			r.closeCurrentSegment()
		}
		if rotateMode {
			// A sparse hold must not become the first full-rate sample's
			// provisional duration when the new segment has no next sample yet.
			r.sourceFrameStep = 0
		}

		// Wait for BLA/IDR/CRA, never start on a dependent slice. Sources using
		// open GOPs may only emit CRA after their initial IDR.
		if r.muxer == nil && !randomAccess {
			continue
		}
		if r.muxer == nil {
			dropLeadingRASL = true
			source, e := sourceForTask(r.obs, r.cfg.DB, r.cfg.CameraID, r.cfg.StreamID, r.cfg.derived)
			if e != nil {
				r.obs.Mark("gap", "binding_unconfirmed")
				continue
			}
			if !r.obs.Admit() {
				continue
			}
			tempPath, finalPath, err := r.store.CreateSegment(r.cfg.CameraID, string(model.FormatH265))
			if err != nil {
				h265Logger.Error("failed to create segment", "camera_id", r.cfg.CameraID, "error", err)
				continue
			}
			m := muxer.NewMP4Muxer(tempPath)
			trackID, err := m.AddH265Track(r.vps, r.sps, r.pps)
			if err != nil {
				h265Logger.Error("failed to add H265 track", "camera_id", r.cfg.CameraID, "error", err)
				// Clean up empty temp file on muxer init failure
				os.Remove(tempPath)
				continue
			}
			r.trackID = trackID
			// Add audio track if audio config is available.
			audioTrackID := 0
			if r.audioCodec == "opus" || (len(r.audioMuxerConfig) > 0 && r.audioCodec != "") {
				aID, err := m.AddAudioTrack(r.audioCodec, r.audioMuxerConfig)
				if err != nil {
					h265Logger.Error("failed to add audio track", "camera_id", r.cfg.CameraID, "codec", r.audioCodec, "error", err)
				} else {
					audioTrackID = aID
				}
			}
			r.mu.Lock()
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

			r.segmentSourceStart = queued.dts
			r.lastSourceDTS = queued.dts
			r.segmentUsesSourceTime = queued.sourceTime
			r.mu.Unlock()
			r.curTempPath = tempPath
			r.curFinalPath = finalPath
			r.lastFrameTime = r.segStart
			r.frameCount = 0
		}
		now := time.Now()
		pts := now.Sub(r.segStart)
		duration := now.Sub(r.lastFrameTime)
		if duration < time.Millisecond {
			duration = time.Millisecond
		}
		r.lastFrameTime = now
		dts := pts
		if queued.sourceTime && r.segmentUsesSourceTime {
			dts = queued.dts - r.segmentSourceStart
			pts = queued.pts - r.segmentSourceStart
			duration = r.sourceFrameStep
			r.lastSourceDTS = queued.dts
		}
		if err := r.muxer.WriteTimedVideoAccessUnit(r.trackID, picture, dts, pts, duration); err != nil {
			h265Logger.Error("failed to write sample", "camera_id", r.cfg.CameraID, "error", err)
			continue
		}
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

func (r *H265Recorder) closeCurrentSegment() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeCurrentSegmentLocked()
}

// closeCurrentSegmentLocked finalizes the active segment. Caller must hold r.mu.
func (r *H265Recorder) closeCurrentSegmentLocked() {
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
		attribute.String("nvr.recording.format", "h265"),
		attribute.Int("nvr.recording.frame_count", r.frameCount),
	)
	var finalizeErr error
	defer func() { observability.EndBusinessSpan(span, finalizeErr) }()
	if err := r.muxer.Close(); err != nil {
		finalizeErr = err
		h265Logger.ErrorContext(baseCtx, "failed to close muxer", "camera_id", r.cfg.CameraID, "error", err)
		if r.curTempPath != "" {
			os.Remove(r.curTempPath)
		}
		return
	}

	if r.cfg.AudioEnabled && r.rawAudio == nil && !r.muxer.HasAudioSamples() {
		h265Logger.Warn("segment missing audio", "camera_id", r.cfg.CameraID, "required", r.cfg.RequireAudio, "state", "missing_audio")
		if r.cfg.RequireAudio {
			r.obs.Mark("gap", "required_audio_missing")
			finalizeErr = fmt.Errorf("required audio missing")
			os.Remove(r.curTempPath)
			return
		}
	}
	if err := r.rawAudio.commit(r.curTempPath, r.segmentSourceStart, r.segmentUsesSourceTime); err != nil {
		finalizeErr = err
		h265Logger.ErrorContext(baseCtx, "incomplete G.726 recording, not publishing", "camera_id", r.cfg.CameraID, "error", err)
		os.Remove(r.curTempPath)
		return
	}
	rec := segmentMetadata(r.cfg.CameraID, streamIDOrCameraID(r.cfg.StreamID, r.cfg.CameraID), r.curFinalPath, model.FormatH265, r.segStart, r.frameCount)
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
		r.obs.Mark("audio", r.audioCodec)
	} else if r.cfg.AudioEnabled {
		r.obs.Mark("audio", "video_only")
	}
	if err := commitSegment(baseCtx, r.store, r.cfg.DB, r.cfg.EventBus, r.curTempPath, rec); err != nil {
		markCommitError(r.obs, rec.FilePath)
		finalizeErr = err
		h265Logger.ErrorContext(baseCtx, "failed to commit recording segment", "camera_id", r.cfg.CameraID, "error", err)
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
