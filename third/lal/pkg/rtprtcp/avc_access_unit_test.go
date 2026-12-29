package rtprtcp

import (
	"bytes"
	"testing"

	"github.com/q191201771/lal/pkg/base"
)

func TestAVCAccessUnitUnpacker(t *testing.T) {
	var got []base.AvPacket
	u := NewAVCAccessUnitUnpacker(90000, 16, func(p base.AvPacket) { got = append(got, p) })
	send := func(seq uint16, ts uint32, marker uint8, body ...byte) {
		h := MakeDefaultRtpHeader()
		h.Seq, h.Timestamp, h.Mark = seq, ts, marker
		u.Feed(MakeRtpPacket(h, body))
	}
	// Two fragmented IDR slices, crossing the sequence number wrap.
	send(65534, 9000, 0, 0x7c, 0x85, 0x80)
	send(65535, 9000, 0, 0x7c, 0x45, 1)
	send(0, 9000, 0, 0x7c, 0x85, 0x10)
	if len(got) != 0 {
		t.Fatal("partial picture escaped")
	}
	send(1, 9000, 1, 0x7c, 0x45, 2)
	want := []byte{0, 0, 0, 3, 0x65, 0x80, 1, 0, 0, 0, 3, 0x65, 0x10, 2}
	if len(got) != 1 || got[0].Timestamp != 100 || !bytes.Equal(got[0].Payload, want) {
		t.Fatalf("IDR: %+v", got)
	}
	// STAP-A plus a single NAL. Missing marker is closed by the next timestamp.
	send(2, 18000, 0, 0x78, 0, 2, 0x41, 0x80, 0, 2, 0x41, 0x12)
	send(3, 18000, 0, 0x41, 0x23)
	send(4, 18001, 1, 0x41, 0x80)
	if len(got) != 3 || len(got[1].Payload) != 18 || len(got[2].Payload) != 6 {
		t.Fatalf("boundary: %+v", got)
	}
}

func TestAVCAccessUnitGap(t *testing.T) {
	var got []base.AvPacket
	u := NewRtpUnpackerAvcHevc(base.AvPacketPtAvc, 90000, func(p base.AvPacket) { got = append(got, p) })
	u.accessUnits = &avcAccessUnits{}
	for _, h := range []RtpHeader{{Timestamp: 1, Seq: 1}, {Timestamp: 1, Seq: 3, Mark: 1}, {Timestamp: 2, Seq: 4, Mark: 1}} {
		u.emit(base.AvPacket{Payload: []byte{byte(h.Seq)}}, h, h)
	}
	if len(got) != 1 || got[0].Payload[0] != 4 {
		t.Fatal("damaged frame leaked or next frame suppressed")
	}
}
