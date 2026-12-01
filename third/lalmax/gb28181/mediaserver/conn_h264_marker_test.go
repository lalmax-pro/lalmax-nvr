package mediaserver

import (
	"bytes"
	"testing"

	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/logic"
	"github.com/q191201771/lalmax/gb28181/mpegps"
)

type h264MarkerPublisher struct {
	logic.ICustomizePubSessionContext
	packets []base.AvPacket
}

func (p *h264MarkerPublisher) FeedAvPacket(pkt base.AvPacket) error {
	pkt.Payload = bytes.Clone(pkt.Payload)
	p.packets = append(p.packets, pkt)
	return nil
}

func TestGB28181H264ConnPreservesNALsAndBoundary(t *testing.T) {
	pub := &h264MarkerPublisher{}
	conn := NewConn(nil, nil, nil)
	conn.lalSession = pub
	mux := mpegps.NewPsMuxer()
	sid := mux.AddStream(mpegps.PsStreamH264)
	mux.OnPacket = func(data []byte, _ uint64) {
		if err := conn.demuxer.Input(data); err != nil {
			t.Fatal(err)
		}
	}
	first := []byte{0, 0, 0, 1, 0x41, 0x88, 0x80}
	second := []byte{0, 0, 0, 1, 0x41, 0x23, 0x80}
	frame := append(bytes.Clone(first), second...)
	for i, input := range [][]byte{frame, first, second} {
		ts := 40 * uint64(i+1)
		if err := mux.Write(sid, input, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	if len(pub.packets) != 3 {
		t.Fatalf("published %d packets, want 3", len(pub.packets))
	}
	for i, pkt := range pub.packets {
		want := [][]byte{first, second, first}[i]
		wantTime := []int64{0, 0, 40}[i]
		if pkt.PayloadType != base.AvPacketPtAvc || !bytes.Equal(pkt.Payload, want) ||
			pkt.Timestamp != wantTime || pkt.Pts != wantTime || pkt.VideoAccessUnitContinues != (i == 0) {
			t.Fatalf("packet %d: %+v, want payload %x, pts/dts %d, continues=%v",
				i, pkt, want, wantTime, i == 0)
		}
	}
}
