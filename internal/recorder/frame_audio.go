package recorder

import (
	"bytes"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// frameAudioState is shared by the AVC and HEVC adapters. The owning
// recorder holds its mutex while advancing the sample clock.
type frameAudioState struct {
	audioCodec       string
	audioMuxerConfig []byte
	mediaAACClock    aacSampleClock
	g711MULaw        bool
	g711SampleRate   int
}

// prepare returns zero for configuration and unverified payloads. A
// repeated ASC must not discard the fractional part of the AAC clock.
func (a *frameAudioState) prepare(f media.MediaFrame) time.Duration {
	if len(f.Data) == 0 {
		return 0
	}
	switch f.Codec {
	case "aac":
		if f.IsSeqHeader {
			if !bytes.Equal(a.audioMuxerConfig, f.Data) || a.mediaAACClock.rate == 0 {
				a.mediaAACClock = newAACSampleClock(f.Data)
			}
			a.audioCodec = "aac"
			a.audioMuxerConfig = bytes.Clone(f.Data)
			return 0
		}
		if a.audioCodec != "aac" || a.mediaAACClock.rate == 0 {
			return 0
		}
		return a.mediaAACClock.next()
	case "g711", "g711a", "g711u":
		if a.audioCodec == "" {
			a.audioCodec = "g711"
			a.g711MULaw = f.Codec == "g711u"
			a.g711SampleRate = 8000
			a.audioMuxerConfig = []byte{0, 0, 0, 0x1f, 0x40}
			if a.g711MULaw {
				a.audioMuxerConfig[0] = 1
			}
		}
		if a.audioCodec != "g711" || a.g711SampleRate <= 0 {
			return 0
		}
		return max(time.Millisecond, time.Duration(len(f.Data))*time.Second/time.Duration(a.g711SampleRate))
	case "opus":
		if a.audioCodec != "" && a.audioCodec != "opus" {
			return 0
		}
		dur := audioDuration(audioFrame{codec: "opus", frame: f.Data})
		if dur < 2500*time.Microsecond {
			return 0
		}
		a.audioCodec = "opus"
		return dur
	}
	return 0
}

func frameAudioChanged(f media.MediaFrame, codec string, cfg []byte) bool {
	if codec == "" {
		return false
	}
	switch f.Codec {
	case "aac":
		return codec != "aac" || f.IsSeqHeader && !bytes.Equal(cfg, f.Data)
	case "g711", "g711a", "g711u":
		return codec != "g711" || len(cfg) == 0 || (cfg[0] != 0) != (f.Codec == "g711u")
	default:
		return codec != f.Codec
	}
}
func publishFrameAudio(h *model.StreamHub, f media.MediaFrame) {
	if h == nil || f.IsSeqHeader {
		return
	}
	switch f.Codec {
	case "aac":
		h.BroadcastAudio(f.PTS.Milliseconds(), model.AudioAAC, f.Data)
	case "g711", "g711u", "g711a":
		h.BroadcastAudio(f.PTS.Milliseconds(), model.AudioG711, f.Data)
	case "opus":
		h.BroadcastAudio(f.PTS.Milliseconds(), model.AudioOpus, f.Data)
	}
}
