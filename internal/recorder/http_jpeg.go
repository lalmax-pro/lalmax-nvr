package recorder

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"go.opentelemetry.io/otel/attribute"
)

var httpJpegLogger = slog.Default().With("component", "http-jpeg-recorder")

// HTTPJPEGConfig holds configuration for the HTTP JPEG recorder.
type HTTPJPEGConfig struct {
	BindingRevision string
	StreamID        string
	CameraID        string
	URL             string
	SegmentDur      time.Duration
	Username        string // for basic auth (optional)
	Password        string // for basic auth (optional)
	DB              RecordingDB
	MaxBackoff      time.Duration // Deprecated: no longer used, tiered backoff is used instead
	InitBackoff     time.Duration // Deprecated: no longer used, tiered backoff is used instead
	EventBus        *event.EventBus
}

// HTTPJPEGRecorder captures JPEG frames from a continuous MJPEG stream over HTTP.
type HTTPJPEGRecorder struct {
	cfg     HTTPJPEGConfig
	store   SegmentStore
	metrics *metrics.Metrics
	client  *http.Client

	mu           sync.Mutex
	status       model.RecorderStatus
	cancel       context.CancelFunc
	cancelStream context.CancelFunc
	done         chan struct{}
	watchdogDone chan struct{}

	lastFrameTime atomic.Int64 // Unix timestamp of last received frame
	jpegSegments
	Hub *model.StreamHub // Frame fan-out (nil for HTTP-JPEG — no HLS support, reserved for future consumers)

	// Reconnect tracking — populated on disconnect, consumed on first segment after recovery.
	disconnectedAt      time.Time // when the connection was lost (zero = not reconnecting)
	reconnectTime       time.Time // when the connection was restored
	retryCount          int       // number of reconnect attempts at recovery point
	gapReason           string    // why the disconnect happened
	hasPendingReconnect bool      // true if next segment should carry reconnection metadata
}

// GetHub returns the StreamHub for frame fan-out.
func (r *HTTPJPEGRecorder) GetHub() *model.StreamHub { return r.Hub }

// incActive increments the active recordings gauge if metrics is available.
func (r *HTTPJPEGRecorder) incActive() {
	if r.metrics != nil {
		r.metrics.ActiveRecordings.Inc()
	}
}

// decActive decrements the active recordings gauge if metrics is available.
func (r *HTTPJPEGRecorder) decActive() {
	if r.metrics != nil {
		r.metrics.ActiveRecordings.Dec()
	}
}

// recordSegmentCreated increments the segments created counter if metrics is available.
func (r *HTTPJPEGRecorder) recordSegmentCreated() {
	if r.metrics != nil {
		r.metrics.SegmentsCreated.WithLabelValues(r.cfg.CameraID, "http_jpeg").Inc()
	}
}

// recordBytes adds to the recording bytes counter if metrics is available.
func (r *HTTPJPEGRecorder) recordBytes(bytes int64) {
	if r.metrics != nil {
		r.metrics.RecordingBytesTotal.WithLabelValues(r.cfg.CameraID, "http_jpeg").Add(float64(bytes))
	}
}

// recordError increments the camera errors counter if metrics is available.
func (r *HTTPJPEGRecorder) recordError(errorType string) {
	if r.metrics != nil {
		r.metrics.CameraErrors.WithLabelValues(r.cfg.CameraID, errorType).Inc()
	}
}

var _ model.Recorder = (*HTTPJPEGRecorder)(nil)

func NewHTTPJPEGRecorder(cfg HTTPJPEGConfig, store SegmentStore, opts ...*metrics.Metrics) *HTTPJPEGRecorder {
	var m *metrics.Metrics
	if len(opts) > 0 {
		m = opts[0]
	}
	if cfg.SegmentDur == 0 {
		cfg.SegmentDur = DefaultSegmentDur
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = DefaultMaxBackoff
	}
	if cfg.InitBackoff == 0 {
		cfg.InitBackoff = DefaultInitBackoff
	}
	return &HTTPJPEGRecorder{
		cfg:     cfg,
		store:   store,
		metrics: m,
		client: &http.Client{
			Timeout: 0, // no timeout — stream is long-lived
			Transport: &http.Transport{
				DisableKeepAlives: true,
			},
		},
		status: model.StatusStopped,
	}
}

func (r *HTTPJPEGRecorder) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == model.StatusRecording || r.status == model.StatusReconnecting {
		return fmt.Errorf("recorder for %q already running", r.cfg.CameraID)
	}
	ctx, cancel := context.WithCancel(observability.DetachedContext(ctx))
	r.cancel = cancel
	r.done = make(chan struct{})
	r.watchdogDone = make(chan struct{})
	r.status = model.StatusRecording
	r.incActive()
	go r.run(ctx)
	go r.idleWatchdog(ctx)
	return nil
}

func (r *HTTPJPEGRecorder) Stop() error {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	if r.done != nil {
		<-r.done
	}
	if r.watchdogDone != nil {
		<-r.watchdogDone
	}
	r.decActive()
	return nil
}

func (r *HTTPJPEGRecorder) Status() model.RecorderStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *HTTPJPEGRecorder) setStatus(s model.RecorderStatus) {
	r.mu.Lock()
	r.status = s
	r.mu.Unlock()
}

func (r *HTTPJPEGRecorder) run(ctx context.Context) {
	defer close(r.done)
	defer r.setStatus(model.StatusStopped)

	var retryCount int
	for {
		streamCtx, streamCancel := context.WithCancel(ctx)
		r.mu.Lock()
		r.cancelStream = streamCancel
		r.mu.Unlock()
		r.retryCount = retryCount
		err, connected := r.connectAndStream(streamCtx)
		r.mu.Lock()
		r.cancelStream = nil
		r.mu.Unlock()
		streamCancel()

		if ctx.Err() != nil {
			return
		}
		if connected {
			retryCount = 0
		}
		retryCount++
		backoff := TieredBackoffWithJitter(retryCount)
		httpJpegLogger.ErrorContext(streamCtx, "stream error, reconnecting", "camera_id", r.cfg.CameraID, "error", err, "backoff", backoff, "attempt", retryCount)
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

func (r *HTTPJPEGRecorder) idleWatchdog(ctx context.Context) {
	defer close(r.watchdogDone)
	const idleTimeout = 60 // seconds
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			lastFrame := r.lastFrameTime.Load()
			if lastFrame > 0 && time.Now().Unix()-lastFrame > idleTimeout {
				httpJpegLogger.Warn("no frames received, triggering reconnect",
					"camera_id", r.cfg.CameraID,
					"idle_seconds", time.Now().Unix()-lastFrame)
				r.recordError("idle_timeout")
				r.setStatus(model.StatusReconnecting)
				r.mu.Lock()
				if r.cancelStream != nil {
					r.cancelStream()
				}
				r.mu.Unlock()
				return
			}
		}
	}
}

// connectAndStream opens an HTTP connection to the MJPEG stream and parses frames.
func (r *HTTPJPEGRecorder) connectAndStream(ctx context.Context) (error, bool) {
	defer func() {
		if panicErr := recover(); panicErr != nil {
			buf := make([]byte, 4096)
			buf = buf[:runtime.Stack(buf, false)]
			httpJpegLogger.Error("PANIC recovered in connectAndStream", "camera_id", r.cfg.CameraID, "panic", panicErr, "stack", string(buf))
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.cfg.URL, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err), false
	}
	if r.cfg.Username != "" {
		req.SetBasicAuth(r.cfg.Username, r.cfg.Password)
	}

	httpJpegLogger.Info("connecting to MJPEG stream", "camera_id", r.cfg.CameraID, "url", r.cfg.URL)
	var resp *http.Response
	_, err = observability.RunBusinessOperation(ctx, "recorder.http.connect", func(context.Context) error {
		var requestErr error
		resp, requestErr = r.client.Do(req)
		return requestErr
	},
		attribute.String("nvr.camera.id", r.cfg.CameraID),
		attribute.String("nvr.stream.id", streamIDOrCameraID(r.cfg.StreamID, r.cfg.CameraID)),
		attribute.String("nvr.media.protocol", "http"),
		attribute.String("nvr.media.encoding", "jpeg"),
		attribute.Int("nvr.connection.retry_count", r.retryCount),
	)
	if err != nil {
		return fmt.Errorf("http connect: %w", err), false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http status %d", resp.StatusCode), false
	}

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "multipart/x-mixed-replace") {
		return fmt.Errorf("unexpected content-type %q, expected multipart/x-mixed-replace", ct), false
	}
	boundary := extractBoundary(ct)

	// Mark reconnect info for the first segment after recovery.
	if !r.disconnectedAt.IsZero() {
		r.reconnectTime = time.Now()
		r.hasPendingReconnect = true
		httpJpegLogger.Info("connection restored after reconnection",
			"camera_id", r.cfg.CameraID,
			"downtime", r.reconnectTime.Sub(r.disconnectedAt).String(),
			"retry_count", r.retryCount)
	}

	r.setStatus(model.StatusRecording)
	reader := bufio.NewReader(resp.Body)
	r.begin(r.store, r.cfg.CameraID, r.cfg.StreamID, "http-jpeg")
	r.obs.ExpectRevision(r.cfg.BindingRevision)
	defer r.finish(r.closeCurrentSegment)
	frames := make(chan jpegFrame, DefaultRingBufCap)
	done := make(chan struct{})
	var losses int64
	go func() {
		defer close(done)
		defer func() {
			if v := recover(); v != nil {
				httpJpegLogger.Error("JPEG writer panic", "camera_id", r.cfg.CameraID, "panic", v, "stack", string(debug.Stack()))
				resp.Body.Close()
			}
		}()
		for f := range frames {
			n, err := r.write(f, r.store, r.cfg.DB, r.cfg.CameraID, r.cfg.StreamID, r.cfg.SegmentDur, r.closeCurrentSegment)
			if err != nil {
				httpJpegLogger.Error("failed to record frame", "camera_id", r.cfg.CameraID, "error", err)
				if r.Hub != nil {
					continue
				}
				resp.Body.Close()
				return
			}
			r.recordBytes(int64(n))
		}
	}()
	defer func() { close(frames); <-done }()
	consumedBoundary := false

	for {
		select {
		case <-ctx.Done():
			return ctx.Err(), true
		default:
		}

		// A part without Content-Length already consumed the next marker.
		if consumedBoundary {
			suffix, err := reader.ReadString('\n')
			if err != nil {
				return err, true
			}
			if strings.TrimSpace(suffix) == "--" {
				return io.EOF, true
			}
			if strings.TrimSpace(suffix) != "" {
				return fmt.Errorf("invalid boundary suffix"), true
			}
			consumedBoundary = false
		} else if err := r.skipToBoundary(reader, boundary); err != nil {
			return fmt.Errorf("read boundary: %w", err), true
		}

		// Read part headers to get Content-Length
		contentLength, err := r.readPartHeaders(reader)
		if err != nil {
			return fmt.Errorf("read part headers: %w", err), true
		}

		// Read JPEG body
		var data []byte
		if contentLength > 0 {
			data = make([]byte, contentLength)
			if _, err := io.ReadFull(reader, data); err != nil {
				return fmt.Errorf("read jpeg body: %w", err), true
			}
		} else {
			// Content-Length missing: read until next boundary
			var buf bytes.Buffer
			consumedBoundary = true
			boundaryMarker := []byte("\n--" + boundary)
			if data, err = readUntilBoundary(reader, &buf, boundaryMarker); err != nil {
				return fmt.Errorf("read jpeg body (no content-length): %w", err), true
			}
		}

		// Validate JPEG magic bytes
		if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
			httpJpegLogger.Warn("skipping invalid frame (missing JPEG magic)", "camera_id", r.cfg.CameraID, "size", len(data))
			continue
		}
		now := time.Now()
		if r.Hub != nil {
			r.Hub.Broadcast(now.UnixMilli(), [][]byte{data}, true)
		}

		r.lastFrameTime.Store(now.Unix())
		select {
		case frames <- jpegFrame{data: data, captured: now, losses: losses}:
		default:
			losses++
			if r.metrics != nil {
				r.metrics.RecorderRingBufferDropsTotal.WithLabelValues(r.cfg.CameraID).Inc()
			}
		}
	}
}

func (r *HTTPJPEGRecorder) closeCurrentSegment() {
	if r.curTempPath == "" {
		return
	}
	defer func() {
		r.curTempPath, r.curFinalPath = "", ""
		r.frameCount = 0

	}()

	if r.frameCount == 0 {
		if err := r.store.CloseSegment(r.curTempPath, r.curFinalPath); err != nil {
			httpJpegLogger.Error("failed to close empty segment", "error", err)
		}
		return
	}
	rec := r.metadata(r.cfg.CameraID, r.cfg.StreamID)
	if r.hasPendingReconnect {
		rec.ReconnectedAt = r.reconnectTime
		rec.GapReason = r.gapReason
	}
	if err := commitSegment(context.Background(), r.store, r.cfg.DB, r.cfg.EventBus, r.curTempPath, rec); err != nil {
		markCommitError(r.obs, rec.FilePath)
		httpJpegLogger.ErrorContext(context.Background(), "failed to commit recording segment", "camera_id", r.cfg.CameraID, "error", err)
		return
	}

	if r.cfg.DB != nil {
		r.obs.Mark("indexed", rec.ID)
	}
	// Publish RecorderReconnected event if this was the first segment after recovery.
	if r.hasPendingReconnect && r.cfg.EventBus != nil && r.cfg.DB != nil {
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
	}
	if r.hasPendingReconnect && r.cfg.DB != nil {
		// Clear pending state — only the first segment carries reconnection metadata.
		r.hasPendingReconnect = false
		r.disconnectedAt = time.Time{}
		r.reconnectTime = time.Time{}
		r.retryCount = 0
		r.gapReason = ""
	}

	if r.frameCount > 0 {
		r.recordSegmentCreated()
	}

}

// extractBoundary parses the boundary string from a Content-Type header.
// Example: "multipart/x-mixed-replace;boundary=123456789000000000000987654321"
func extractBoundary(ct string) string {
	idx := strings.Index(ct, "boundary=")
	if idx == -1 {
		return "frame"
	}
	val := ct[idx+len("boundary="):]
	// Remove quotes if present
	val = strings.Trim(val, `"`)
	// Trim any trailing semicolon/whitespace
	if i := strings.IndexAny(val, "; "); i != -1 {
		val = val[:i]
	}
	return val
}

// skipToBoundary reads from the reader until it finds "--<boundary>\r\n".
func (r *HTTPJPEGRecorder) skipToBoundary(reader *bufio.Reader, boundary string) error {
	marker := []byte("--" + boundary)
	for {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return err
		}
		// Trim trailing \r\n
		line = bytes.TrimRight(line, "\r\n")
		if bytes.Equal(line, marker) {
			return nil
		}
	}
}

// readPartHeaders reads MIME part headers until an empty line.
// Returns the Content-Length value, or 0 if not found.
func (r *HTTPJPEGRecorder) readPartHeaders(reader *bufio.Reader) (int, error) {
	contentLength := 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return 0, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			// Empty line signals end of headers
			return contentLength, nil
		}
		if contentLength == 0 && strings.HasPrefix(strings.ToLower(line), "content-length:") {
			val := strings.TrimSpace(line[len("content-length:"):])
			n, err := strconv.Atoi(val)
			if err != nil {
				return 0, fmt.Errorf("invalid content-length %q: %w", val, err)
			}
			contentLength = n
		}
	}
}

// readUntilBoundary reads bytes from reader until the boundary marker is found.
// Returns the data before the boundary (with trailing \r\n stripped).
func readUntilBoundary(reader *bufio.Reader, buf *bytes.Buffer, boundary []byte) ([]byte, error) {
	buf.Reset()
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return nil, err
		}
		buf.WriteByte(b)
		// Check if buffer ends with boundary
		if bytes.HasSuffix(buf.Bytes(), boundary) {
			data := buf.Bytes()
			data = data[:len(data)-len(boundary)]
			// Strip trailing \r\n before boundary
			data = bytes.TrimRight(data, "\r\n")
			return data, nil
		}
	}
}
