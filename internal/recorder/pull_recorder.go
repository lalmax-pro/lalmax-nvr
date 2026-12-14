package recorder

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
)

// A single goroutine owns all generations of one recording task. Transport
// callbacks can only enqueue into their own generation, never touch the mux.
type pullRecorder struct {
	derived        *storage.DerivedRecordingSource
	pendingGap     string // owned by the reconnect loop
	expectedAudio  string
	allowVideoOnly bool
	manager        *TaskManager
	owner          StreamOwner
	stream, codec  string
	routes         []string
	mu             sync.Mutex
	status         model.RecorderStatus
	cancel         context.CancelFunc
	done           chan struct{}
}

func (r *pullRecorder) Status() model.RecorderStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}
func (r *pullRecorder) set(v model.RecorderStatus) { r.mu.Lock(); r.status = v; r.mu.Unlock() }
func (r *pullRecorder) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil {
		return errors.New("recording already started")
	}
	ctx, r.cancel = context.WithCancel(observability.DetachedContext(ctx))
	r.done = make(chan struct{})
	r.status = model.StatusReconnecting
	go r.run(ctx)
	return nil
}
func (r *pullRecorder) Stop() error {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return nil
}
func (r *pullRecorder) run(ctx context.Context) {
	defer close(r.done)
	defer r.set(model.StatusStopped)
	idx, failures := 0, 0
	for gen := uint64(1); ctx.Err() == nil; gen++ {
		proto := r.routes[idx]
		log := slog.With("stream_id", r.stream, "camera_id", r.owner.CameraID, "route", proto, "generation", gen)
		r.set(model.StatusReconnecting)
		log.Info("recording probing tracks")
		// Re-probe codec on reconnect: stream metadata may be stale after
		// a device switches between H.264 and H.265.
		if gen > 1 && r.expectedAudio == "" {
			r.codec = ""
		}
		wrote, err := r.attempt(ctx, proto, log)
		if ctx.Err() != nil {
			return
		}
		r.pendingGap = "input_ended"
		if errors.Is(err, errRequiredAudioStalled) {
			r.pendingGap = "audio_stalled"
		}
		log.Warn("recording gap", "reason", err)
		if wrote && errors.Is(err, io.EOF) {
			failures = 0
		} else {
			idx = (idx + 1) % len(r.routes)
			failures++
		}
		if failures > 0 && failures%len(r.routes) == 0 {
			r.set(model.StatusError)
			log.Error("no eligible recording route")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(TieredBackoffWithJitter(failures / len(r.routes))):
		}
	}
}
func (r *pullRecorder) attempt(ctx context.Context, proto string, log *slog.Logger) (bool, error) {
	m := r.manager
	obs := beginWriter(m.store, r.owner.CameraID, r.stream, proto).ExpectRevision(r.owner.BindingRevision)
	defer obs.Release()
	defer func() {
		if ctx.Err() != nil {
			obs.Mark("stopped", "")
		} else {
			obs.Mark("gap", "input_ended")
		}
	}()
	u, err := m.engine.BuildPlayURL(ctx, media.PlayURLRequest{Protocol: proto, StreamID: r.stream, AppName: "live"})
	if err != nil || u == nil || u.URL == "" {
		return false, errors.New("recording endpoint unavailable")
	}
	s := &recSession{derived: r.derived, pendingGap: r.pendingGap, obs: obs, cameraID: r.owner.CameraID, streamID: r.stream, segDur: m.segmentDur, store: m.store, db: m.db, bus: m.eventBus, traceCtx: ctx, audio: r.owner.AudioEnabled, requireAudio: r.owner.AudioEnabled && !r.allowVideoOnly, routeLog: log}

	gate := pullGate{expectedAudio: r.expectedAudio, s: s, codec: r.codec, started: time.Now()}
	err = consumeInput(ctx, proto, u.URL, func(msg base.RtmpMsg, received time.Time) error {
		if err := gate.acceptAt(msg, received); err != nil {
			return err
		}
		if !gate.wrote && s.frames > 0 {
			gate.wrote = true
			r.set(model.StatusRecording)
			log.Info("recording writing", "codec", s.codec, "audio", gate.audio)
		}
		return s.writeErr
	})
	s.closeSegment()
	if s.writeErr != nil {
		return false, s.writeErr
	}
	return gate.wrote, err
}

var errRequiredAudioStalled = errors.New("required audio stalled")

type pullGate struct {
	expectedAudio                 string
	s                             *recSession
	codec, audio                  string
	started, lastAudio, lastVideo time.Time
	wrote                         bool
	pending                       []pullSample
	size                          int
}

func (g *pullGate) accept(m base.RtmpMsg) error {
	return g.acceptAt(m, time.Now())
}

func (g *pullGate) acceptAt(m base.RtmpMsg, now time.Time) error {
	s := g.s
	s.received = now
	if !g.wrote && now.Sub(g.started) > 12*time.Second {
		return errors.New("recording probe timeout: tracks or IDR missing")
	}
	if !g.lastVideo.IsZero() && now.Sub(g.lastVideo) > 8*time.Second {
		return errors.New("video stalled")
	}
	if s.requireAudio && !g.lastAudio.IsZero() && now.Sub(g.lastAudio) > 3*time.Second {
		return errRequiredAudioStalled
	}
	switch m.Header.MsgTypeId {
	case 8:
		if !s.audio {
			return nil
		}
		af, ok := parseAudio(m)
		if !ok {
			if !s.requireAudio {
				if g.audio != "unsupported" {
					if s.routeLog != nil {
						s.routeLog.Warn("recording audio degraded", "reason", "unsupported codec")
					}
					g.audio = "unsupported"
				}
				return nil
			}
			return errors.New("unsupported required audio")
		}
		actual := af.codec
		if actual == "g711" {
			actual = "pcma"
			if af.config[0] != 0 {
				actual = "pcmu"
			}
		}
		if g.expectedAudio != "" && actual != g.expectedAudio {
			return errors.New("audio does not match recording profile")
		}
		if af.codec == "opus" && audioDuration(af) < 2500*time.Microsecond {
			return errors.New("invalid Opus packet duration")
		}
		if af.isConfig {
			if newAACSampleClock(af.config).rate == 0 {
				return errors.New("unsupported AAC clock")
			}
			if len(s.aacConfig) > 0 && !bytesEqual(s.aacConfig, af.config) {
				return errors.New("AAC configuration changed")
			}
			s.apply(m)
			return nil
		}
		if af.codec == "aac" && len(s.aacConfig) == 0 {
			return errors.New("missing AAC configuration")
		}
		if g.audio != "" && g.audio != actual {
			return errors.New("audio codec changed")
		}
		if g.audio == "" && s.mux == nil {
			s.obs.Mark("waiting_keyframe", "")
		}
		g.audio = actual
		g.lastAudio = now
	case 9:
		if codec, sps, pps, vps, ok := parseVideoSeq(m); ok {
			if g.codec != "" && codec != g.codec {
				return errors.New("unexpected video codec")
			}
			if s.codec != "" && (!bytesEqual(sps, s.sps) || !bytesEqual(pps, s.pps) || !bytesEqual(vps, s.vps)) {
				return errors.New("video configuration changed")
			}
			s.apply(m)
			return nil
		}
		if len(m.Payload) >= 2 && !m.IsEnhanced() && m.Payload[1] == 2 {
			return nil
		}
		if s.codec == "" {
			return nil
		}
		unit, ok := decodeUnit(s.codec, m)
		if !ok {
			return errInput
		}
		key := unit.key
		g.lastVideo = now
		if s.mux == nil && len(g.pending) == 0 && !key {
			return nil
		}
		if s.hasDts && extendClock(m.Dts(), s.lastDts) <= s.lastDts {
			return errors.New("non-increasing video DTS")
		}
		if s.requireAudio && g.audio == "" {
			g.size += len(m.Payload)
			if g.size > maxInput || len(g.pending) >= 300 {
				return errors.New("required audio remains unknown")
			}
			g.pending = append(g.pending, pullSample{m, now})
			return nil
		}
	default:
		return nil
	}
	for _, p := range g.pending {
		if s.hasDts && extendClock(p.msg.Dts(), s.lastDts) <= s.lastDts {
			return errors.New("non-increasing buffered video DTS")
		}
		s.received = p.received
		s.apply(p.msg)
		if s.writeErr != nil {
			return s.writeErr
		}
	}
	g.pending = nil
	s.received = now
	s.apply(m)
	return s.writeErr
}
