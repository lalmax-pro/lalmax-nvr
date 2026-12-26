package homekit

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/rtp"
	"github.com/brutella/hap/tlv8"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/pion/rtcp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/srtp/v3"
	"github.com/stretchr/testify/require"
)

type senderFrames chan media.MediaFrame

func (f senderFrames) Frames() <-chan media.MediaFrame { return f }
func (f senderFrames) Err() <-chan error               { return nil }
func (f senderFrames) Close() error                    { return nil }

func testMediaSocket(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func senderSuite(b byte) rtp.CryptoSuite {
	return rtp.CryptoSuite{MasterKey: bytes.Repeat([]byte{b}, 16), MasterSalt: bytes.Repeat([]byte{b + 1}, 14)}
}

func testPeerCrypto(t *testing.T, suite rtp.CryptoSuite) *srtp.Context {
	t.Helper()
	c, err := srtp.CreateContext(suite.MasterKey, suite.MasterSalt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	require.NoError(t, err)
	return c
}

func readMediaPacket(t *testing.T, c *net.UDPConn, maxSize int) []byte {
	t.Helper()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(2*time.Second)))
	b := make([]byte, 1600)
	n, _, err := c.ReadFromUDP(b)
	require.NoError(t, err)
	require.LessOrEqual(t, n, maxSize)
	return b[:n]
}

func TestSendMediaUDP(t *testing.T) {
	sender, vc, ac := testMediaSocket(t), testMediaSocket(t), testMediaSocket(t)
	offer := rtp.SetupEndpoints{
		ControllerAddr: rtp.Addr{
			IPAddr:       "127.0.0.1",
			VideoRtpPort: vc.LocalAddr().(*net.UDPAddr).AddrPort().Port(),
			AudioRtpPort: ac.LocalAddr().(*net.UDPAddr).AddrPort().Port(),
		},
		Video: senderSuite(1), Audio: senderSuite(2),
	}
	answer := rtp.SetupEndpointsResponse{Video: senderSuite(3), Audio: senderSuite(4), SsrcVideo: 12345, SsrcAudio: 34567}
	var selected rtp.StreamConfiguration
	selected.Video.RTP = rtp.RTPParams{PayloadType: 101, MTU: 450}
	selected.Audio.CodecType = rtp.AudioCodecType_Opus
	selected.Audio.RTP = rtp.RTPParams{PayloadType: 111}
	sub := make(senderFrames, 16)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- sendMedia(ctx, sub, sender, offer, answer, selected, true) }()
	sps, pps := []byte{0x67, 1}, []byte{0x68, 2}
	for _, p := range [][]byte{sps, pps} {
		sub <- media.MediaFrame{Codec: "h264", IsSeqHeader: true, Data: append([]byte{0, 0, 0, 1}, p...)}
	}
	delta := media.MediaFrame{Codec: "h264", NALUs: [][]byte{{0x41, 1, 2}}, PTS: time.Second}
	sub <- delta
	idr := append([]byte{0x65}, bytes.Repeat([]byte{0x77}, 900)...)
	sub <- media.MediaFrame{Codec: "h264", IsKey: true, PTS: time.Second, NALUs: [][]byte{idr, {0x65, 0xaa}}}
	sub <- media.MediaFrame{Kind: media.FrameAudio, Codec: "opus", PTS: time.Second, Data: []byte{0xf8, 0xff, 0xfe}}
	sub <- media.MediaFrame{Kind: media.FrameAudio, Codec: "opus", PTS: time.Second + 20*time.Millisecond, Data: []byte{0xf8, 0xff, 0xfe}}
	delta.PTS += 40 * time.Millisecond
	sub <- delta
	vIn, aIn := testPeerCrypto(t, answer.Video), testPeerCrypto(t, answer.Audio)
	readRTP := func(c *net.UDPConn, in *srtp.Context) *pionrtp.Packet {
		t.Helper()
		raw, err := in.DecryptRTP(nil, readMediaPacket(t, c, 450), nil)
		require.NoError(t, err)
		pkt := new(pionrtp.Packet)
		require.NoError(t, pkt.Unmarshal(raw))
		return pkt
	}
	first := readRTP(vc, vIn)
	require.Equal(t, sps, first.Payload)
	require.EqualValues(t, 101, first.PayloadType)
	require.EqualValues(t, answer.SsrcVideo, first.SSRC)
	require.False(t, first.Marker)
	require.Equal(t, pps, readRTP(vc, vIn).Payload)
	var reconstructed []byte
	for i := 2; i < 6; i++ {
		p := readRTP(vc, vIn)
		require.Equal(t, first.SequenceNumber+uint16(i), p.SequenceNumber)
		require.Equal(t, first.Timestamp, p.Timestamp)
		require.Equal(t, i == 5, p.Marker)
		if i == 5 {
			require.Equal(t, []byte{0x65, 0xaa}, p.Payload)
			break
		}
		require.Equal(t, byte(28), p.Payload[0]&31)
		reconstructed = append(reconstructed, p.Payload[2:]...)
	}
	require.Equal(t, idr[1:], reconstructed)
	readReport := func(c *net.UDPConn, in *srtp.Context) rtcp.SenderReport {
		t.Helper()
		raw, err := in.DecryptRTCP(nil, readMediaPacket(t, c, 450), nil)
		require.NoError(t, err)
		var report rtcp.SenderReport
		require.NoError(t, report.Unmarshal(raw))
		return report
	}
	report := readReport(vc, vIn)
	require.Equal(t, first.Timestamp, report.RTPTime)
	require.EqualValues(t, 6, report.PacketCount)
	require.NotZero(t, report.NTPTime)
	require.EqualValues(t, 3600, readRTP(vc, vIn).Timestamp-first.Timestamp)
	a := readRTP(ac, aIn)
	require.Equal(t, []byte{0xf8, 0xff, 0xfe}, a.Payload)
	require.EqualValues(t, answer.SsrcAudio, a.SSRC)
	require.EqualValues(t, 111, a.PayloadType)
	require.EqualValues(t, 1, readReport(ac, aIn).PacketCount)
	require.EqualValues(t, 960, readRTP(ac, aIn).Timestamp-a.Timestamp)

	// Only the controller's authenticated RTCP BYE may stop the session.
	bye, err := (&rtcp.Goodbye{Sources: []uint32{98}}).Marshal()
	require.NoError(t, err)
	for _, suite := range []rtp.CryptoSuite{answer.Video, offer.Video} {
		encrypted, err := testPeerCrypto(t, suite).EncryptRTCP(nil, bye, nil)
		require.NoError(t, err)
		_, err = vc.WriteToUDP(encrypted, sender.LocalAddr().(*net.UDPAddr))
		require.NoError(t, err)
		if suite.MasterKey[0] == answer.Video.MasterKey[0] {
			select {
			case <-done:
				t.Fatal("accepted unauthenticated BYE")
			case <-time.After(30 * time.Millisecond):
			}
		}
	}
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("did not stop on RTCP BYE")
	}
}

func TestSendMediaCancelAndCodec(t *testing.T) {
	for _, codec := range []string{"cancel", "h265"} {
		t.Run(codec, func(t *testing.T) {
			sender := testMediaSocket(t)
			offer := rtp.SetupEndpoints{ControllerAddr: rtp.Addr{IPAddr: "127.0.0.1", VideoRtpPort: 1234}, Video: senderSuite(1)}
			answer := rtp.SetupEndpointsResponse{Video: senderSuite(3), SsrcVideo: 12345}
			var selected rtp.StreamConfiguration
			selected.Video.RTP.PayloadType = 99
			sub := make(senderFrames, 1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- sendMedia(ctx, sub, sender, offer, answer, selected, false) }()
			if codec == "cancel" {
				cancel()
			} else {
				sub <- media.MediaFrame{Codec: codec, IsSeqHeader: true}
			}
			select {
			case err := <-done:
				if codec == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorContains(t, err, "H.264")
				}
			case <-time.After(time.Second):
				t.Fatal("sender did not exit")
			}
		})
	}
}

func TestSuspendResumeMedia(t *testing.T) {
	cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
	frames := make(senderFrames)
	streams := configureStreams(t.Context(), cam, func(ctx context.Context, _ string, c *net.UDPConn, o rtp.SetupEndpoints, a rtp.SetupEndpointsResponse, sel rtp.StreamConfiguration) error {
		return sendMedia(ctx, frames, c, o, a, sel, true)
	})
	defer streams.stop()
	vc, ac := testMediaSocket(t), testMediaSocket(t)
	req := streamRequest(t, "127.0.0.1:52000")
	offer := streamOffer()
	offer.ControllerAddr.VideoRtpPort = vc.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	offer.ControllerAddr.AudioRtpPort = ac.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	s := cam.StreamManagement1
	response, status := s.SetupEndpoints.SetValueRequest(streamValue(t, offer), req)
	require.Zero(t, status)
	var answer rtp.SetupEndpointsResponse
	require.NoError(t, tlv8.Unmarshal(requestTLV(response), &answer))
	_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(streamValue(t, selectedStream(offer)), req)
	require.Zero(t, status)
	send := func(f media.MediaFrame) {
		t.Helper()
		select {
		case frames <- f:
		case <-time.After(time.Second):
			t.Fatal("sender stopped draining media")
		}
	}
	for _, header := range []byte{0x67, 0x68} {
		send(media.MediaFrame{Codec: "h264", IsSeqHeader: true, Data: []byte{0, 0, 0, 1, header, 1}})
	}
	key := media.MediaFrame{Codec: "h264", IsKey: true, NALUs: [][]byte{{0x65, 1}}}
	send(key)
	peer := testPeerCrypto(t, answer.Video)
	read := func() *pionrtp.Packet {
		t.Helper()
		raw, err := peer.DecryptRTP(nil, readMediaPacket(t, vc, 450), nil)
		require.NoError(t, err)
		pkt := new(pionrtp.Packet)
		require.NoError(t, pkt.Unmarshal(raw))
		return pkt
	}
	read()
	read()
	before := read()
	require.True(t, before.Marker)
	readMediaPacket(t, vc, 450) // first sender report
	_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(streamCommand(t, offer, rtp.SessionControlCommandTypeSuspend), req)
	require.Zero(t, status)
	send(key)
	audio := media.MediaFrame{Kind: media.FrameAudio, Codec: "opus", Data: []byte{0xf8, 0xff, 0xfe}}
	send(audio)
	delta := media.MediaFrame{Codec: "h264", NALUs: [][]byte{{0x41, 1}}}
	send(delta)
	_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(streamCommand(t, offer, rtp.SessionControlCommandTypeResume), req)
	require.Zero(t, status)
	send(delta)
	send(audio)
	key.PTS = 2 * time.Second
	send(key)
	after := read()
	require.Equal(t, before.SequenceNumber+1, after.SequenceNumber)
	require.Equal(t, before.SSRC, after.SSRC)
	require.Equal(t, uint32(180000), after.Timestamp)
	require.Equal(t, byte(0x67), after.Payload[0])
	require.Equal(t, byte(0x68), read().Payload[0])
	require.True(t, read().Marker)
	audio.PTS = 2 * time.Second
	send(audio)
	raw, err := testPeerCrypto(t, answer.Audio).DecryptRTP(nil, readMediaPacket(t, ac, 450), nil)
	require.NoError(t, err)
	var pkt pionrtp.Packet
	require.NoError(t, pkt.Unmarshal(raw))
	require.Equal(t, uint32(96000), pkt.Timestamp)
}
