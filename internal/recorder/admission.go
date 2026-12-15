package recorder

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/q191201771/lal/pkg/base"
)

// Never infer G.726 packing from a bitrate or a G.711 fallback.
func admitRTSPAudio(desc *description.Session, required bool, expected, codec string, cfg []byte, raw *g726Source, pcm *format.G711, aac *format.MPEG4Audio) error {
	switch {
	case raw != nil:
		h := raw.segment.Header
		codec = fmt.Sprintf("G726-%d", 8*h.Bits)
		if h.HighFirst != 0 {
			codec = "AAL2-" + codec
		}
	case codec == "aac":
		if aac == nil || newAACSampleClock(cfg).rate == 0 || newAACSampleClock(cfg).rate != aac.ClockRate() {
			return errors.New("unverified AAC clock")
		}
	case codec == "g711":
		if pcm == nil || pcm.ChannelCount != 1 || pcm.SampleRate <= 0 || pcm.SampleRate > 65535 {
			return errors.New("unsupported G.711 clock or channel count")
		}
		codec = "pcma"
		if pcm.MULaw {
			codec = "pcmu"
		}
	case codec == "":
		reason := "no audio advertised"
		for _, m := range desc.Medias {
			if m.Type == description.MediaTypeAudio {
				reason = "audio advertised but unavailable"
				break
			}
		}
		if required || expected != "" {
			return errors.New(reason)
		}
		slog.Warn("video-only recording allowed", "reason", reason)
		return nil
	default:
		return errors.New("unrecognized RTSP audio")
	}
	if expected != "" && !strings.EqualFold(expected, codec) {
		return fmt.Errorf("expected audio %s, received %s", expected, codec)
	}
	return nil
}

func (s *recSession) breakAudio(reason string) {
	s.closeSegment()
	s.lastSound = time.Time{}
	s.anchor = time.Time{}
	s.videoStep = 0
	s.gop = nil
	s.flushed = false
	s.pendingGap = reason
	s.obs.Mark("gap", reason)
}

// The subscriber loop owns this gate. While the track is unknown, remember
// only the bounded pre-roll; the first real packet releases the cached IDR.
// Private G.726 has its own packet buffer and is checked at finalization.
func (s *recSession) audioReady(msg base.RtmpMsg, now time.Time) bool {
	if !s.requireAudio || s.raw != nil || s.audioOnly {
		return true
	}
	if !s.lastSound.IsZero() && now.Sub(s.lastSound) > 3*time.Second {
		s.breakAudio("audio_stalled")
	}
	if msg.Header.MsgTypeId == base.RtmpTypeIdAudio {
		af, ok := parseAudio(msg)
		if !ok || (af.codec == "opus" && audioDuration(af) < 2500*time.Microsecond) {
			s.breakAudio("unsupported_audio")
			return false
		}
		if af.isConfig {
			if newAACSampleClock(af.config).rate == 0 {
				s.breakAudio("unsupported_audio_clock")
				s.audioSeq = base.RtmpMsg{}
				s.aacConfig = nil
				return false
			}
		} else {
			if af.codec == "aac" && len(s.audioSeq.Payload) == 0 {
				return false
			}
			if s.lastSound.IsZero() {
				s.obs.Mark("waiting_keyframe", "")
			}
			s.lastSound = now
		}
	}
	if s.lastSound.IsZero() {
		s.flushed = false
		s.remember(msg)
		return false
	}
	return true
}
