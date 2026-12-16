package remux

import (
	"time"

	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
)

// AACBridge adapts FLV audio framing for AAC-only outputs. Video and native
// audio are forwarded untouched. Each bridge belongs to one source lifetime.
type AACBridge struct {
	reader audiopipe.Reader
	local  *audiopipe.Stream // standalone remuxers without a publishing group
	codec  uint8
}

func (b *AACBridge) Active() bool { return b.codec != 0 }

func (b *AACBridge) Close() {
	if b.local != nil {
		b.local.End()
	}
	b.reader.Close()
	*b = AACBridge{}
}

func (b *AACBridge) Push(m base.RtmpMsg, emit func(base.RtmpMsg)) {
	if m.Header.MsgTypeId != base.RtmpTypeIdAudio {
		emit(m)
		return
	}
	if len(m.Payload) < 2 {
		return
	}
	id := m.AudioCodecId()
	if b.Active() && (id != b.codec || (b.local == nil) != (m.Audio != nil)) {
		b.Close()
	}
	if id != base.RtmpSoundFormatG711A && id != base.RtmpSoundFormatG711U {
		emit(m)
		return
	}
	if !b.Active() {
		b.codec = id
		if m.Audio == nil {
			b.local = audiopipe.NewG711Stream(id == base.RtmpSoundFormatG711U)
		}
		config := m
		config.Audio = nil
		config.Payload = append([]byte{0xaf, 0}, audiopipe.AACConfig()...)
		config.Header.MsgLen = uint32(len(config.Payload))
		emit(config)
	}
	if b.local != nil {
		m.Audio = b.local.Push(m.Dts(), m.Payload[1:])
	}
	packets, err := b.reader.Read(m.Audio)
	m.Audio = nil
	if err != nil {
		b.Close()
		Log.Warnf("G711 to AAC: %v", err)
		return
	}
	b.emit(m, packets, emit)
}

func (b *AACBridge) Finish(emit func(base.RtmpMsg)) {
	if !b.Active() {
		return
	}
	if b.local != nil {
		b.local.End()
	}
	packets, err := b.reader.Finish(false)
	b.reader.Close()
	if err == nil {
		b.emit(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio}}, packets, emit)
	}
	*b = AACBridge{}
}

func (b *AACBridge) emit(m base.RtmpMsg, packets []audiopipe.Packet, emit func(base.RtmpMsg)) {
	for _, packet := range packets {
		m.Header.TimestampAbs = uint32(packet.PTS / time.Millisecond)
		m.Payload = append([]byte{0xaf, 1}, packet.Data...)
		m.Header.MsgLen = uint32(len(m.Payload))
		emit(m)
	}
}
