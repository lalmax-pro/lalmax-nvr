package rtc

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
)

func TestH264RtpEncoderSkipsStandaloneSEI(t *testing.T) {
	// SPS/PPS from the GB28181 Smoke sample.
	sps := []byte{0x67, 0x42, 0xc0, 0x1e, 0xda, 0x02, 0x80, 0xbf, 0xe5, 0xc0, 0x44, 0x00, 0x00, 0x03, 0x00, 0x04, 0x00, 0x00, 0x03, 0x00, 0xc8, 0x3c, 0x58, 0xba, 0x80}
	pps := []byte{0x68, 0xce, 0x0f, 0xc8}
	header, err := avc.BuildSeqHeaderFromSpsPps(sps, pps)
	if err != nil {
		t.Fatal(err)
	}
	enc := NewH264RtpEncoder(header)
	if enc == nil {
		t.Fatal("failed to initialize H264 encoder")
	}

	message := func(nals ...[]byte) base.RtmpMsg {
		payload := []byte{0x17, 1, 0, 0, 0}
		for _, nal := range nals {
			var size [4]byte
			binary.BigEndian.PutUint32(size[:], uint32(len(nal)))
			payload = append(payload, size[:]...)
			payload = append(payload, nal...)
		}
		return base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: payload}
	}

	sei := []byte{0x06, 0x03, 0x01, 0xff, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x11, 0xf1}
	if packets, err := enc.Encode(message(sei)); err != nil || len(packets) != 0 {
		t.Fatalf("SEI-only: got %d packets, err=%v; want zero packets and no error", len(packets), err)
	}
	bare, err := enc.Encode(message(idr))
	if err != nil || len(bare) == 0 {
		t.Fatalf("IDR after standalone SEI: got %d packets, err=%v", len(bare), err)
	}
	mixed, err := enc.Encode(message(sei, idr))
	if err != nil || len(mixed) != len(bare) {
		t.Fatalf("SEI+IDR: got %d packets, err=%v; want %d packets", len(mixed), err, len(bare))
	}
	for i := range bare {
		if !bytes.Equal(bare[i].Payload, mixed[i].Payload) {
			t.Fatalf("SEI changed RTP payload %d", i)
		}
	}

	broken := message(sei, idr)
	broken.Payload = broken.Payload[:len(broken.Payload)-1]
	if packets, err := enc.Encode(broken); err == nil || !strings.Contains(err.Error(), "AVCC") || len(packets) != 0 {
		t.Fatalf("truncated AVCC after SEI: got %d packets, err=%v; want AVCC error", len(packets), err)
	}
	if _, err := enc.Encode(base.RtmpMsg{Payload: []byte{0x17, 1}}); err == nil {
		t.Fatal("short video header unexpectedly accepted")
	}
}
