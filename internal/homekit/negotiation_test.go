package homekit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/rtp"
	"github.com/brutella/hap/service"
	"github.com/brutella/hap/tlv8"
	"github.com/lalmax-pro/lalmax-nvr/third/hap"
	"github.com/stretchr/testify/require"
)

func streamRequest(t *testing.T, peer string) *http.Request {
	t.Helper()
	local := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 51900}
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), http.LocalAddrContextKey, local), "PUT", "/characteristics", nil)
	req.RemoteAddr = peer
	return req
}

func streamValue(t *testing.T, v any) string {
	t.Helper()
	b, err := tlv8.Marshal(v)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(b)
}

func streamOffer() rtp.SetupEndpoints {
	c := rtp.CryptoSuite{MasterKey: bytes.Repeat([]byte{1}, 16), MasterSalt: bytes.Repeat([]byte{2}, 14)}
	return rtp.SetupEndpoints{SessionId: bytes.Repeat([]byte{3}, 16), ControllerAddr: rtp.Addr{IPAddr: "127.0.0.1", VideoRtpPort: 50100, AudioRtpPort: 50102}, Video: c, Audio: c}
}

func selectedStream(offer rtp.SetupEndpoints) rtp.StreamConfiguration {
	return rtp.StreamConfiguration{
		Command: rtp.SessionControlCommand{Identifier: offer.SessionId, Type: rtp.SessionControlCommandTypeStart},
		Video:   rtp.VideoParameters{RTP: rtp.RTPParams{PayloadType: 99}},
		Audio:   rtp.AudioParameters{CodecType: rtp.AudioCodecType_Opus, RTP: rtp.RTPParams{PayloadType: 110}},
	}
}

func TestStreamEndpoints(t *testing.T) {
	cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
	started := make(chan rtp.StreamConfiguration, 2)
	streams := configureStreams(t.Context(), cam, func(ctx context.Context, _ string, conn *net.UDPConn, offer rtp.SetupEndpoints, answer rtp.SetupEndpointsResponse, selected rtp.StreamConfiguration) error {
		started <- selected
		<-ctx.Done()
		return ctx.Err()
	})
	defer streams.stop()
	_, err := hap.NewServer(hap.NewMemStore(), cam.A)
	require.NoError(t, err)
	s := cam.StreamManagement1
	require.NotZero(t, cam.StreamManagement2.Id)
	require.Equal(t, []byte{2, 1, 0}, s.SupportedRTPConfiguration.Value())
	var v rtp.VideoStreamConfiguration
	require.NoError(t, tlv8.Unmarshal(s.SupportedVideoStreamConfiguration.Value(), &v))
	require.Equal(t, rtp.DefaultVideoStreamConfiguration(), v)
	var a rtp.AudioStreamConfiguration
	require.NoError(t, tlv8.Unmarshal(s.SupportedAudioStreamConfiguration.Value(), &a))
	require.Len(t, a.Codecs, 1)
	require.Equal(t, byte(rtp.AudioCodecType_Opus), a.Codecs[0].Type)
	require.Equal(t, byte(rtp.AudioCodecSampleRate16Khz), a.Codecs[0].Parameters.Samplerate)
	req := streamRequest(t, "127.0.0.1:52000")
	other := streamRequest(t, "127.0.0.1:52001")
	offer := streamOffer()
	raw := streamValue(t, offer)
	response, status := s.SetupEndpoints.SetValueRequest(raw, req)
	require.Zero(t, status)
	answer, err := base64.StdEncoding.DecodeString(response.(string))
	require.NoError(t, err)
	var result rtp.SetupEndpointsResponse
	require.NoError(t, tlv8.Unmarshal(answer, &result))
	require.Equal(t, offer.SessionId, result.SessionId)
	require.NotEqual(t, offer.Video.MasterKey, result.Video.MasterKey)
	require.Len(t, result.Video.MasterKey, 16)
	require.Len(t, result.Audio.MasterSalt, 14)
	require.NotEqual(t, result.Video.MasterKey, result.Audio.MasterKey)
	require.NotEqual(t, result.SsrcVideo, result.SsrcAudio)
	require.Equal(t, result.AccessoryAddr.VideoRtpPort, result.AccessoryAddr.AudioRtpPort)
	require.NotZero(t, result.AccessoryAddr.VideoRtpPort)
	require.Equal(t, "127.0.0.1", result.AccessoryAddr.IPAddr)
	val, status := s.SetupEndpoints.ValueRequest(req)
	require.Zero(t, status)
	require.Equal(t, response, val)
	require.Empty(t, s.SetupEndpoints.Value())
	same, status := s.SetupEndpoints.SetValueRequest(raw, req)
	require.Zero(t, status)
	require.Equal(t, response, same)
	val, _ = s.SetupEndpoints.ValueRequest(other)
	require.Empty(t, val)
	b, err := json.Marshal(cam.A)
	require.NoError(t, err)
	require.NotContains(t, string(b), raw)
	require.NotContains(t, string(b), response)
	_, status = s.SetupEndpoints.SetValueRequest(raw, other)
	require.NotZero(t, status)
	require.Zero(t, streams.active())
	selected := selectedStream(offer)
	start := streamValue(t, selected)
	_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(start, other)
	require.NotZero(t, status)
	_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(start, req)
	require.Zero(t, status)
	select {
	case sel := <-started:
		require.Equal(t, byte(99), sel.Video.RTP.PayloadType)
		require.Equal(t, byte(110), sel.Audio.RTP.PayloadType)
	case <-time.After(time.Second):
		t.Fatal("no sender")
	}
	require.Equal(t, 1, streams.active())
	require.Equal(t, []byte{1, 1, 1}, s.StreamingStatus.Value())
	val, _ = s.SelectedRTPStreamConfiguration.ValueRequest(req)
	require.Equal(t, start, val)
	val, _ = s.SelectedRTPStreamConfiguration.ValueRequest(other)
	require.Empty(t, val)
	end := streamCommand(t, offer, rtp.SessionControlCommandTypeEnd)
	_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(end, req)
	require.Zero(t, status)
	require.Zero(t, streams.active())
	require.Equal(t, []byte{1, 1, 0}, s.StreamingStatus.Value())
	val, _ = s.SetupEndpoints.ValueRequest(req)
	require.Empty(t, val)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: int(result.AccessoryAddr.VideoRtpPort)})
	require.NoError(t, err)
	conn.Close()
	streams.stop()
	_, status = s.SetupEndpoints.SetValueRequest(raw, req)
	require.NotZero(t, status)
}

func TestInvalidStreamRequests(t *testing.T) {
	cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
	streams := configureStreams(t.Context(), cam, nil)
	defer streams.stop()
	req := streamRequest(t, "127.0.0.1:52000")
	s := cam.StreamManagement1
	for _, bad := range []string{"not base64", "AQMCAQI=", "AQEAAQEA"} {
		_, code := s.SetupEndpoints.SetValueRequest(bad, req)
		require.NotZero(t, code)
		_, code = s.SelectedRTPStreamConfiguration.SetValueRequest(bad, req)
		require.NotZero(t, code)
	}
	for _, mutate := range []func(*rtp.SetupEndpoints){
		func(o *rtp.SetupEndpoints) { o.ControllerAddr.IPAddr = "127.0.0.2" },
		func(o *rtp.SetupEndpoints) { o.ControllerAddr.VideoRtpPort = 0 },
		func(o *rtp.SetupEndpoints) { o.Audio.MasterKey = nil },
		func(o *rtp.SetupEndpoints) { o.Video.Type = 2 },
		func(o *rtp.SetupEndpoints) { o.SessionId = o.SessionId[:10] },
	} {
		offer := streamOffer()
		mutate(&offer)
		_, code := s.SetupEndpoints.SetValueRequest(streamValue(t, offer), req)
		require.NotZero(t, code)
	}
}

func TestPendingStreamExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
		streams := configureStreams(t.Context(), cam, nil)
		defer streams.stop()
		req := streamRequest(t, "127.0.0.1:51000")
		s := cam.StreamManagement1
		raw := streamValue(t, streamOffer())
		first, status := s.SetupEndpoints.SetValueRequest(raw, req)
		require.Zero(t, status)
		require.Equal(t, []byte{1, 1, 1}, s.StreamingStatus.Value())
		time.Sleep(setupTimeout + time.Second)
		synctest.Wait()
		val, _ := s.SetupEndpoints.ValueRequest(req)
		require.Empty(t, val)
		require.Equal(t, []byte{1, 1, 0}, s.StreamingStatus.Value())
		second, status := s.SetupEndpoints.SetValueRequest(raw, req)
		require.Zero(t, status)
		require.NotEqual(t, first, second)
	})
}

func TestConcurrentStreams(t *testing.T) {
	cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	firstDone := make(chan struct{})
	conns := make(chan *net.UDPConn, 2)
	streams := configureStreams(ctx, cam, func(ctx context.Context, _ string, conn *net.UDPConn, offer rtp.SetupEndpoints, _ rtp.SetupEndpointsResponse, _ rtp.StreamConfiguration) error {
		conns <- conn
		if offer.SessionId[0] == 0 {
			select {
			case <-firstDone:
				return net.ErrClosed
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		<-ctx.Done()
		return ctx.Err()
	})
	defer streams.stop()
	req := streamRequest(t, "127.0.0.1:51000")
	for i, s := range []*service.CameraRTPStreamManagement{cam.StreamManagement1, cam.StreamManagement2} {
		o := streamOffer()
		o.SessionId[0] = byte(i)
		_, status := s.SetupEndpoints.SetValueRequest(streamValue(t, o), req)
		require.Zero(t, status)
		_, status = s.SelectedRTPStreamConfiguration.SetValueRequest(streamValue(t, selectedStream(o)), req)
		require.Zero(t, status)
	}
	require.Equal(t, 2, streams.active())
	require.Eventually(t, func() bool { return len(conns) == 2 }, time.Second, time.Millisecond)
	a, b := <-conns, <-conns
	require.NotEqual(t, a.LocalAddr(), b.LocalAddr())
	close(firstDone)
	require.Eventually(t, func() bool { return streams.active() == 1 }, time.Second, time.Millisecond)
	require.Equal(t, []byte{1, 1, 0}, cam.StreamManagement1.StreamingStatus.Value())
	cancel()
	require.Eventually(t, func() bool { return streams.active() == 0 }, time.Second, time.Millisecond)
	streams.stop()
	for _, c := range []*net.UDPConn{a, b} {
		require.ErrorIs(t, c.SetDeadline(time.Now()), net.ErrClosed)
	}
}

func TestStreamControllerAddress(t *testing.T) {
	local := &net.TCPAddr{IP: net.ParseIP("fe80::1"), Zone: "en0"}
	addr := rtp.Addr{IPVersion: 1, IPAddr: "fe80::2", VideoRtpPort: 40000, AudioRtpPort: 40001}
	require.True(t, validEndpoints("[fe80::2%en0]:55000", local, addr))
	addr.IPAddr = "ff02::1"
	require.False(t, validEndpoints("[ff02::1%en0]:55000", local, addr))
}

func TestControllerVideoParameters(t *testing.T) {
	// Hand-encoded controller payload exercises the wire tags independently of tlv8.Marshal.
	video := []byte{
		1, 1, 0,
		2, 9, 1, 1, 1, 2, 1, 2, 3, 1, 0,
		3, 11, 1, 2, 0, 5, 2, 2, 208, 2, 3, 1, 30,
		4, 23, 1, 1, 99, 2, 4, 1, 2, 3, 4, 3, 2, 0, 8, 4, 4, 0, 0, 0, 63, 5, 2, 176, 4,
	}
	raw := append([]byte{1, 21, 1, 16}, bytes.Repeat([]byte{7}, 16)...)
	raw = append(raw, 2, 1, 1, 2, byte(len(video)))
	raw = append(raw, video...)
	var selected rtp.StreamConfiguration
	require.True(t, decodeSelection(raw, &selected))
	require.Equal(t, uint16(1200), selected.Video.RTP.MTU)
	require.Equal(t, uint16(1280), selected.Video.Attributes.Width)
	require.Equal(t, float32(.5), selected.Video.RTP.Interval)
	// A one-byte interval would panic in the library's float decoder.
	copy(raw[len(raw)-10:], []byte{4, 1, 0, 5, 5, 0, 0, 0, 0, 0})
	require.False(t, decodeSelection(raw, &selected))
}

func streamCommand(t *testing.T, offer rtp.SetupEndpoints, command byte) string {
	t.Helper()
	return streamValue(t, struct {
		Control rtp.SessionControlCommand `tlv8:"1"`
	}{rtp.SessionControlCommand{Identifier: offer.SessionId, Type: command}})
}

func TestSuspendedStreamExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
		streams := configureStreams(t.Context(), cam, func(ctx context.Context, _ string, _ *net.UDPConn, _ rtp.SetupEndpoints, _ rtp.SetupEndpointsResponse, _ rtp.StreamConfiguration) error {
			<-ctx.Done()
			return ctx.Err()
		})
		defer streams.stop()
		req := streamRequest(t, "127.0.0.1:52000")
		s := cam.StreamManagement1
		offer := streamOffer()
		_, code := s.SetupEndpoints.SetValueRequest(streamValue(t, offer), req)
		require.Zero(t, code)
		command := func(cmd byte) int {
			t.Helper()
			_, code := s.SelectedRTPStreamConfiguration.SetValueRequest(streamCommand(t, offer, cmd), req)
			return code
		}
		require.NotZero(t, command(rtp.SessionControlCommandTypeSuspend))
		require.NotZero(t, command(rtp.SessionControlCommandTypeResume))
		_, code = s.SelectedRTPStreamConfiguration.SetValueRequest(streamValue(t, selectedStream(offer)), req)
		require.Zero(t, code)
		other := streamRequest(t, "127.0.0.1:52001")
		_, code = s.SelectedRTPStreamConfiguration.SetValueRequest(streamCommand(t, offer, rtp.SessionControlCommandTypeSuspend), other)
		require.NotZero(t, code)
		require.Equal(t, 1, streams.active())
		require.Zero(t, command(rtp.SessionControlCommandTypeSuspend))
		require.Zero(t, streams.active())
		require.Equal(t, []byte{1, 1, rtp.StreamingStatusBusy}, s.StreamingStatus.Value())
		time.Sleep(receiverIdle / 2)
		require.Zero(t, command(rtp.SessionControlCommandTypeResume))
		time.Sleep(receiverIdle)
		synctest.Wait()
		require.Equal(t, 1, streams.active())
		require.Zero(t, command(rtp.SessionControlCommandTypeSuspend))
		time.Sleep(receiverIdle + time.Second)
		synctest.Wait()
		require.Equal(t, []byte{1, 1, rtp.StreamingStatusAvailable}, s.StreamingStatus.Value())
		require.NotZero(t, command(rtp.SessionControlCommandTypeResume))
	})
}

func TestDisconnectReleasesOnlyOwnedStreams(t *testing.T) {
	cam := accessory.NewCamera(accessory.Info{Name: "Gate"})
	streams := configureStreams(t.Context(), cam, func(ctx context.Context, _ string, _ *net.UDPConn, _ rtp.SetupEndpoints, _ rtp.SetupEndpointsResponse, _ rtp.StreamConfiguration) error {
		<-ctx.Done()
		return ctx.Err()
	})
	defer streams.stop()
	a := streamRequest(t, "127.0.0.1:51000")
	b := streamRequest(t, "127.0.0.1:51001")
	o := streamOffer()
	first, second := cam.StreamManagement1, cam.StreamManagement2
	_, status := first.SetupEndpoints.SetValueRequest(streamValue(t, o), a)
	require.Zero(t, status)
	_, status = first.SelectedRTPStreamConfiguration.SetValueRequest(streamValue(t, selectedStream(o)), a)
	require.Zero(t, status)
	o.SessionId[0]++
	_, status = second.SetupEndpoints.SetValueRequest(streamValue(t, o), b)
	require.Zero(t, status)

	streams.disconnect(b.RemoteAddr)
	val, _ := second.SetupEndpoints.ValueRequest(b)
	require.Empty(t, val)
	require.Equal(t, 1, streams.active())
	streams.disconnect(a.RemoteAddr)
	require.Eventually(t, func() bool { return streams.active() == 0 }, time.Second, time.Millisecond)
}
