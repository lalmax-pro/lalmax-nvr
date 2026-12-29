package rtprtcp

import "github.com/q191201771/lal/pkg/base"

// NewAVCAccessUnitUnpacker preserves all slices of one H.264 picture in one
// AVCC sample. The default unpacker retains its per-NAL callback contract.
func NewAVCAccessUnitUnpacker(clockRate, maxSize int, onPacket OnAvPacket) IRtpUnpacker {
	u := NewRtpUnpackerAvcHevc(base.AvPacketPtAvc, clockRate, onPacket)
	u.accessUnits = &avcAccessUnits{}
	return NewRtpUnpackContainer(maxSize, u)
}

type avcAccessUnits struct {
	ts      uint32
	last    uint16
	pending base.AvPacket
	damaged bool
}

func (u *RtpUnpackerAvcHevc) emit(pkt base.AvPacket, first, last RtpHeader) {
	a := u.accessUnits
	if a == nil {
		u.onAvPacket(pkt)
		return
	}
	// Compare the original RTP timestamps before conversion to milliseconds.
	// Some senders omit the marker. Only flush on a contiguous boundary.
	if a.ts != first.Timestamp {
		if a.pending.Payload != nil && first.Seq == a.last+1 {
			u.onAvPacket(a.pending)
		}
		*a = avcAccessUnits{ts: first.Timestamp}
	}
	if a.damaged {
		return
	}
	const maxBytes = 16 << 20
	if len(pkt.Payload) > maxBytes-len(a.pending.Payload) || (a.pending.Payload != nil && first.Seq != a.last+1) {
		a.pending = base.AvPacket{}
		a.damaged = true
		return
	}
	if a.pending.Payload == nil {
		a.pending = pkt
	} else {
		a.pending.Payload = append(a.pending.Payload, pkt.Payload...)
	}
	a.last = last.Seq
	if last.Mark != 0 {
		u.onAvPacket(a.pending)
		a.pending = base.AvPacket{}
	}
}
