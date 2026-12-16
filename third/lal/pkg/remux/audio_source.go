package remux

import (
	"bytes"

	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
)

// AudioSource is owned by the publishing group, before protocol fan-out.
type AudioSource struct {
	stream               *audiopipe.Stream
	id                   uint8
	asc                  []byte
	lastAudio, lastVideo uint32
	haveAudio, haveVideo bool
}

func (s *AudioSource) End() {
	if s.stream != nil {
		s.stream.End()
	}
	*s = AudioSource{}
}

// Stats is sampled under the publisher lock. The signed source clock
// difference measures input interleaving, not the viewer's playback delay.
func (s *AudioSource) Stats() *base.AudioTranscodeStats {
	if s.stream == nil {
		return nil
	}
	counts := s.stream.Snapshot()
	if counts.Starts == 0 && counts.Errors == 0 {
		return nil
	}
	out := &base.AudioTranscodeStats{Stats: counts}
	switch s.id {
	case base.RtmpSoundFormatAac:
		out.InputCodec = base.AudioCodecAac
	case base.RtmpSoundFormatG711A:
		out.InputCodec = base.AudioCodecG711A
	case base.RtmpSoundFormatG711U:
		out.InputCodec = base.AudioCodecG711U
	}
	if s.haveAudio && s.haveVideo {
		delta := int32(s.lastAudio - s.lastVideo)
		out.SourceAVOffsetMS = &delta
	}
	return out
}

func (s *AudioSource) resetAudio(id uint8) {
	video, ok := s.lastVideo, s.haveVideo
	s.End()
	s.id, s.lastVideo, s.haveVideo = id, video, ok
}

func (s *AudioSource) Attach(m *base.RtmpMsg) {
	if m.Header.MsgTypeId == base.RtmpTypeIdVideo && m.HasCompleteVideoHeader() && !m.IsVideoKeySeqHeader() {
		s.lastVideo, s.haveVideo = m.Dts(), true
		return
	}
	if m.Header.MsgTypeId != base.RtmpTypeIdAudio || len(m.Payload) < 2 || m.Audio != nil {
		return
	}
	id := m.AudioCodecId()
	if id != s.id {
		s.resetAudio(id)
	}
	data := m.Payload[1:]
	switch id {
	case base.RtmpSoundFormatG711A, base.RtmpSoundFormatG711U:
		if s.stream == nil {
			if !audiopipe.Enabled() {
				return
			}
			s.stream = audiopipe.NewG711Stream(id == base.RtmpSoundFormatG711U)
		}
	case base.RtmpSoundFormatAac:
		if m.IsAacSeqHeader() {
			if !bytes.Equal(s.asc, data[1:]) {
				s.resetAudio(id)
				if len(data) >= 3 && len(data) <= 8193 {
					s.asc = bytes.Clone(data[1:])
				}
			}
			return
		}
		if s.stream == nil && len(s.asc) > 0 && audiopipe.Enabled() {
			s.stream = audiopipe.NewAACStream(s.asc)
		}
		if s.stream == nil || data[0] != 1 {
			return
		}
		data = data[1:]
	default:
		return
	}
	s.lastAudio, s.haveAudio = m.Dts(), true
	m.Audio = s.stream.Push(m.Dts(), data)
}
