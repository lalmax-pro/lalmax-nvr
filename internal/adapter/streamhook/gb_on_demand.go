// Package streamhook translates lalmax missing-play events into application requests.
package streamhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	lalmaxserver "github.com/q191201771/lalmax/server"
)

const (
	gbWHEPOnDemandCooldown      = 15 * time.Second
	gbWHEPOnDemandMaxConcurrent = 4
)

// GBOnDemand bridges missing WHEP, RTSP and RTMP playback streams
// to NVR's GB28181 SIP INVITE. Only known, online channels may be started.
// It never starts an external RTMP publisher and never sends BYE.
type GBOnDemand struct {
	enabled atomic.Bool
	resolve func(context.Context, string) (gbplay.Target, error)
	start   func(gbplay.Target) error

	mu       sync.Mutex
	inFlight map[string]struct{}
	recent   map[string]time.Time
}

func NewGBOnDemand(resolve func(context.Context, string) (gbplay.Target, error), start func(gbplay.Target) error) *GBOnDemand {
	return &GBOnDemand{
		resolve:  resolve,
		start:    start,
		inFlight: make(map[string]struct{}),
		recent:   make(map[string]time.Time),
	}
}

func (h *GBOnDemand) Name() string { return "nvr-gb28181-whep-on-demand" }

func (h *GBOnDemand) SetEnabled(enabled bool) {
	h.enabled.Store(enabled)
}

func (h *GBOnDemand) OnHookEvent(event lalmaxserver.HookEvent) error {
	if !h.enabled.Load() || event.Event != lalmaxserver.HookEventStreamNotFound {
		return nil
	}
	var payload struct {
		App    string `json:"app"`
		Stream string `json:"stream"`
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return fmt.Errorf("decode missing-stream hook: %w", err)
	}
	// A native RTSP DESCRIBE or RTMP play can request the same on-demand
	// GB28181 channel as WHEP. Publishers never emit this missing-play hook.
	if payload.App != "live" && payload.App != "" {
		return nil
	}
	switch payload.Schema {
	case "whep", "rtsp", "rtmp":
		// All protocols share the same per-channel de-duplication and cooldown.
	default:
		return nil
	}
	if h.resolve == nil || h.start == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	target, err := h.resolve(ctx, payload.Stream)
	cancel()
	if err != nil {
		return fmt.Errorf("resolve GB28181 playback stream: %w", err)
	}
	if target.StreamID == "" {
		return nil
	}
	channelKey := target.DeviceID + ":" + target.ChannelID
	// Global concurrency ceiling and per-channel dedupe/cooldown. The hook is
	// processed asynchronously so the WHEP HTTP handler can wait for the stream.
	h.mu.Lock()
	now := time.Now()
	if _, busy := h.inFlight[channelKey]; busy {
		h.mu.Unlock()
		return nil
	}
	if last := h.recent[channelKey]; !last.IsZero() && now.Sub(last) < gbWHEPOnDemandCooldown {
		h.mu.Unlock()
		return nil
	}
	if len(h.inFlight) >= gbWHEPOnDemandMaxConcurrent {
		h.mu.Unlock()
		slog.Warn("GB28181 on-demand concurrency limit reached")
		return nil
	}
	if len(h.recent) > 512 {
		for stream, last := range h.recent {
			if now.Sub(last) > 2*time.Minute {
				delete(h.recent, stream)
			}
		}
	}
	h.inFlight[channelKey] = struct{}{}
	h.recent[channelKey] = now
	h.mu.Unlock()

	go func() {
		defer func() {
			h.mu.Lock()
			delete(h.inFlight, channelKey)
			h.mu.Unlock()
		}()
		// The server is checked again inside start so a device which went
		// offline between the hook and the INVITE cannot be started.
		if !h.enabled.Load() {
			return
		}
		if err := h.start(target); err != nil {
			slog.Warn("GB28181 on-demand INVITE failed", "schema", payload.Schema, "stream_id", payload.Stream, "error", err)
			return
		}
		slog.Info("GB28181 on-demand INVITE requested", "schema", payload.Schema, "stream_id", payload.Stream)
	}()
	return nil
}
