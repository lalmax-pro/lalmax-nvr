package rtc

import (
	"bytes"
	"testing"

	"github.com/pion/webrtc/v4"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hevc"
)

// A WHEP session must update the existing encoder after an actual legacy
// sequence-header change; initialization-only tests do not catch this bug.
func TestWHEPLegacyHEVCInSessionPPSUpdate(t *testing.T) {
	original, err := hevc.BuildSeqHeaderFromVpsSpsPps(fixtureVPS, fixtureSPS, fixturePPS)
	if err != nil {
		t.Fatal(err)
	}
	changedPPS := append([]byte(nil), fixturePPS...)
	changedPPS[len(changedPPS)-1] ^= 0x01
	updated, err := hevc.BuildSeqHeaderFromVpsSpsPps(fixtureVPS, fixtureSPS, changedPPS)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		initial, change []byte
	}{
		{"legacy", original, updated},
		{"enhanced", append([]byte{0x80 | base.RtmpExPacketTypeSequenceStart, 'h', 'v', 'c', '1'}, original[5:]...), append([]byte{0x80 | base.RtmpExPacketTypeSequenceStart, 'h', 'v', 'c', '1'}, updated[5:]...)},
		{"legacy-to-enhanced", original, append([]byte{0x80 | base.RtmpExPacketTypeSequenceStart, 'h', 'v', 'c', '1'}, updated[5:]...)},
		{"enhanced-to-legacy", append([]byte{0x80 | base.RtmpExPacketTypeSequenceStart, 'h', 'v', 'c', '1'}, original[5:]...), updated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &whepSession{videopacker: NewPacker(PacketHEVC, tc.initial)}
			encoder, ok := conn.videopacker.enc.(*HevcRtpEncoder)
			if !ok || encoder == nil {
				t.Fatal("HEVC encoder missing")
			}
			if !bytes.Equal(encoder.pps, fixturePPS) {
				t.Fatal("wrong initial PPS")
			}
			conn.updateVideoCodec(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: tc.change})
			if !bytes.Equal(encoder.pps, changedPPS) {
				t.Fatalf("in-session HEVC PPS was not updated in %s", tc.name)
			}
			conn.updateVideoCodec(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: tc.change})
			if !bytes.Equal(encoder.pps, changedPPS) {
				t.Fatal("repeat changed parameter sets")
			}

			// Exercise the live receive and playback paths with truncated
			// framing, then the parser with a complete header but short VPS.
			header := base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}
			short := base.RtmpMsg{Header: header, Payload: []byte{0x80}}
			conn.OnMsg(short)
			conn.sendMediaMessage(short, true)
			truncated := append([]byte{0x80, 'h', 'v', 'c', '1'}, updated[5:28]...)
			conn.sendMediaMessage(base.RtmpMsg{Header: header, Payload: truncated}, false)
			if !bytes.Equal(encoder.pps, changedPPS) {
				t.Fatal("truncated input replaced the valid PPS")
			}
		})
	}
}

func TestWHEPCodecSwitchRetiresNegotiatedTrack(t *testing.T) {
	for _, tc := range []struct {
		name, mime string
		same, next byte
	}{
		{"H264_to_H265", webrtc.MimeTypeH264, base.RtmpAvcKeyFrame, base.RtmpHevcKeyFrame},
		{"H265_to_H264", webrtc.MimeTypeH265, base.RtmpHevcKeyFrame, base.RtmpAvcKeyFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: tc.mime}, "video", "test")
			if err != nil {
				t.Fatal(err)
			}
			newSession := func() *whepSession {
				return &whepSession{videoTrack: track, msgChan: make(chan base.RtmpMsg, 4),
					done: make(chan struct{}), closeChan: make(chan bool, 1)}
			}
			msg := func(codec, packetType byte) base.RtmpMsg {
				return base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo},
					Payload: []byte{codec, packetType, 0, 0, 0, 1}}
			}
			live := newSession()
			live.OnMsg(msg(tc.same, 0))
			if live.closing.Load() || len(live.msgChan) != 1 {
				t.Fatal("same-codec sequence header must still be forwarded")
			}
			live.OnMsg(msg(tc.next, 1))
			if live.closing.Load() || len(live.msgChan) != 1 {
				t.Fatal("unannounced different-codec frame was forwarded or closed the session")
			}
			live.replayPending.Store(true)
			live.OnMsg(msg(tc.next, 0))
			if !live.closing.Load() || len(live.msgChan) != 1 {
				t.Fatal("codec change during replay did not close the old viewer before enqueueing")
			}
			select {
			case <-live.done:
			default:
				t.Fatal("old WHEP session did not signal shutdown")
			}
			snapshot := newSession()
			snapshot.sendMediaMessage(msg(tc.next, 0), true)
			if !snapshot.closing.Load() {
				t.Fatal("cached codec disagrees with SDP but old WHEP session stayed open")
			}
		})
	}
}
