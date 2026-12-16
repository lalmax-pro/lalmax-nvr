package rtc

import (
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/go-audiokit/api"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
	maxlogic "github.com/q191201771/lalmax/logic"
	"github.com/stretchr/testify/require"
)

func TestWHEPAACToOpus(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	mgr := maxlogic.NewComplexGroupManager()
	g, _ := mgr.GetOrCreateGroup(maxlogic.NewStreamKey("live", "aac"), "test", nil, 1, 128)
	header := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, MsgLen: 4}, Payload: append([]byte{0xaf, 0}, audiopipe.AACConfig()...)}
	g.OnMsg(header)
	audiopipe.SetEnabled(false)
	require.False(t, whepMediaReady(g))
	audiopipe.SetEnabled(true)
	require.True(t, whepMediaReady(g))

	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	newPC := func() *webrtc.PeerConnection {
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
		require.NoError(t, err)
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	viewer := newPC()
	_, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	require.NoError(t, err)
	incoming := make(chan *rtp.Packet, 64)
	viewer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			incoming <- p
		}
	})
	offer, err := viewer.CreateOffer(nil)
	require.NoError(t, err)
	gathered := webrtc.GatheringCompletePromise(viewer)
	require.NoError(t, viewer.SetLocalDescription(offer))
	<-gathered
	sdp := viewer.LocalDescription().SDP
	require.True(t, wantsOpus(sdp))
	require.False(t, wantsOpus(strings.ReplaceAll(sdp, "a=recvonly", "a=inactive")))
	require.False(t, wantsOpus(strings.ReplaceAll(sdp, "opus/48000/2", "other/48000/2")))
	conn := &whepSession{pc: &peerConnection{newPC()}, group: g}
	require.Empty(t, conn.GetAnswerSDP(strings.ReplaceAll(sdp, "a=recvonly", "a=sendonly")))
	answer := conn.GetAnswerSDP(sdp)
	require.Contains(t, answer, "opus/48000/2")
	defer conn.aacAudio.close()
	require.NoError(t, viewer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}))
	require.Eventually(t, func() bool {
		return conn.pc.ConnectionState() == webrtc.PeerConnectionStateConnected && viewer.ConnectionState() == webrtc.PeerConnectionStateConnected
	}, 5*time.Second, 10*time.Millisecond)

	enc, err := audiopipe.NewG711ToAAC(false, 8000)
	require.NoError(t, err)
	defer enc.Close()
	data, err := enc.Push(80*time.Millisecond, make([]byte, 8000))
	require.NoError(t, err)
	conn.sendMediaMessage(header, false)
	for _, au := range data {
		msg := header
		msg.Payload = append([]byte{0xaf, 1}, au.Data...)
		msg.Header.MsgLen = uint32(len(msg.Payload))
		msg.Header.TimestampAbs = uint32(au.PTS / time.Millisecond)
		conn.sendMediaMessage(msg, false)
	}
	dec, err := api.NewOpusDecoder(48000, 1)
	require.NoError(t, err)
	defer dec.Close()
	for i := 0; i < 20; i++ {
		select {
		case pkt := <-incoming:
			require.Equal(t, uint32(3840+i*960), pkt.Timestamp)
			pcm, err := dec.Decode(pkt.Payload)
			require.NoError(t, err)
			require.Len(t, pcm, 1920)
		case <-time.After(2 * time.Second):
			t.Fatal("missing Opus RTP packet", i)
		}
	}
}

func TestWHEPAAC44100Stereo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg")
	}
	// Use an independent AAC encoder with a non-integer resampling ratio.
	data, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=730:sample_rate=44100", "-ac", "2", "-t", "3", "-c:a", "aac", "-f", "adts", "-").Output()
	require.NoError(t, err)
	w := &whepAAC{asc: []byte{0x12, 0x10}}
	defer w.close()
	n := 0
	for i := 0; len(data) > 0; i++ {
		require.GreaterOrEqual(t, len(data), 7)
		size := int(data[3]&3)<<11 | int(data[4])<<3 | int(data[5]>>5)
		require.Greater(t, size, 7)
		require.LessOrEqual(t, size, len(data))
		msg := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, TimestampAbs: uint32(120 + i*1024000/44100)}, Payload: append([]byte{0xaf, 1}, data[7:size]...)}
		err = w.push(msg, func(packet base.RtmpMsg) {
			require.Equal(t, uint32(120+n*20), packet.Dts())
			n++
		})
		require.NoError(t, err)
		data = data[size:]
	}
	require.InDelta(t, 150, n, 3)
}
