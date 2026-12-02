package remux_test

import (
	"encoding/hex"
	"testing"

	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hevc"
	"github.com/q191201771/lal/pkg/rtmp"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/lal/pkg/rtprtcp"
	"github.com/q191201771/lal/pkg/sdp"
)

func TestRtmp2RtspUsesPresentationTimestamp(t *testing.T) {
	sps, _ := hex.DecodeString("67640032ad84010c20086100430802184010c200843b5014005ad370101014000003000400000300ca100002")
	pps, _ := hex.DecodeString("68ee3cb0")
	sequenceHeader, err := avc.BuildSeqHeaderFromSpsPps(sps, pps)
	if err != nil {
		t.Fatal(err)
	}

	var packets []rtprtcp.RtpPacket
	r := remux.NewRtmp2RtspRemuxer(func(sdp.LogicContext) {}, func(pkt rtprtcp.RtpPacket) {
		packets = append(packets, pkt)
	})
	r.FeedRtmpMsg(base.RtmpMsg{
		Header:  base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo},
		Payload: sequenceHeader,
	})
	for i := 0; i < 16; i++ {
		r.FeedRtmpMsg(base.RtmpMsg{
			Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo, TimestampAbs: 100},
			// AVC NALU packet with a 40ms PTS-DTS composition offset.
			Payload: []byte{0x17, 0x01, 0x00, 0x00, 0x28, 0x00, 0x00, 0x00, 0x02, 0x65, 0x88},
		})
	}

	if len(packets) == 0 {
		t.Fatal("expected at least one RTP packet")
	}
	if got, want := packets[0].Header.Timestamp, uint32(140*90); got != want {
		t.Fatalf("RTP timestamp = %d, want presentation timestamp %d", got, want)
	}
}

func TestRtmp2RtspReannouncesCodecBeforeSendingNewPackets(t *testing.T) {
	decode := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	avcHeader, err := avc.BuildSeqHeaderFromSpsPps(
		decode("67640032ad84010c20086100430802184010c200843b5014005ad370101014000003000400000300ca100002"),
		decode("68ee3cb0"))
	if err != nil {
		t.Fatal(err)
	}
	hevcHeader, err := hevc.BuildSeqHeaderFromVpsSpsPps(
		decode("40010c01ffff01600000030090000003000003003fba0240"),
		decode("42010101600000030090000003000003003fa005020171f2e5ba4a4c2f01010000030001000003000f08"),
		decode("4401c073c189"))
	if err != nil {
		t.Fatal(err)
	}

	var descriptions []base.AvPacketPt
	var packets int
	r := remux.NewRtmp2RtspRemuxer(func(ctx sdp.LogicContext) {
		if ctx.GetAudioPayloadTypeBase() != base.AvPacketPtG711A {
			t.Fatal("codec switch changed audio track")
		}
		descriptions = append(descriptions, ctx.GetVideoPayloadTypeBase())
	}, func(pkt rtprtcp.RtpPacket) {
		if len(descriptions) == 0 || pkt.Header.PacketType != uint8(descriptions[len(descriptions)-1]) {
			t.Fatalf("video RTP emitted before matching SDP: %v / %v", pkt.Header, descriptions)
		}
		packets++
	})
	r.FeedRtmpMsg(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdMetadata}, Payload: pcmAudioMetadata(t)})
	feed := func(payload []byte) {
		r.FeedRtmpMsg(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: payload})
	}
	avcFrame := decode("1701000000000000026588")
	hevcFrame := decode("1c0100000000000003260180")
	for i, step := range []struct {
		pt base.AvPacketPt
		header, frame, wrongFrame []byte
	}{
		{base.AvPacketPtAvc, avcHeader, avcFrame, hevcFrame},
		{base.AvPacketPtHevc, hevcHeader, hevcFrame, avcFrame},
		{base.AvPacketPtAvc, avcHeader, avcFrame, hevcFrame},
	} {
		feed(step.header)
		feed(step.header)
		if len(descriptions) != i+1 || descriptions[i] != step.pt {
			t.Fatalf("wrong or duplicate SDP: %v", descriptions)
		}
		before := packets
		feed(step.wrongFrame)
		if packets != before {
			t.Fatal("output used the currently negotiated RTP type for a different codec")
		}
		feed(step.frame)
		if packets <= before {
			t.Fatal("no video RTP after codec negotiation")
		}
	}
}

func pcmAudioMetadata(t *testing.T) []byte {
	t.Helper()
	payload, err := rtmp.BuildMetadata(-1, -1, int(base.RtmpSoundFormatG711A), -1)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}
