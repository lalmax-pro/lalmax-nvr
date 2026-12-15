package logic

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/rtsp"
	"github.com/q191201771/lal/pkg/sdp"
)

func TestRTSPCodecSwitchRetiresOnlyStaleDescriptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		from, to base.AvPacketPt
	}{
		{"H264_to_H265", base.AvPacketPtAvc, base.AvPacketPtHevc},
		{"H265_to_H264", base.AvPacketPtHevc, base.AvPacketPtAvc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldSDP := codecSwitchSDP(t, tc.from)
			newSDP := codecSwitchSDP(t, tc.to)
			group := NewGroup("live", "codec-switch", &Config{}, GroupOption{}, deadlockTestGroupObserver{})
			group.OnSdp(oldSDP)
			playing, playingConn := codecSwitchRTSPClient(t)
			if ok, raw := group.HandleNewRtspSubSessionDescribe(playing); !ok || string(raw) != string(oldSDP.RawSdp) {
				t.Fatal("initial DESCRIBE did not return old SDP")
			}
			playing.InitWithSdp(oldSDP)
			if err := group.HandleNewRtspSubSessionPlay(playing); err != nil {
				t.Fatal(err)
			}
			playing.Stage.Store(rtsp.SubSessionStageReadPlay)

			describing, describingConn := codecSwitchRTSPClient(t)
			if ok, raw := group.HandleNewRtspSubSessionDescribe(describing); !ok || string(raw) != string(oldSDP.RawSdp) {
				t.Fatal("second DESCRIBE did not return old SDP")
			}
			// The old DESCRIBE response has been chosen, but the command loop
			// has not yet advanced the session stage.
			group.OnSdp(oldSDP)
			if len(group.rtspSubSessionSet) != 2 {
				t.Fatal("same-codec SDP retired a subscriber")
			}

			group.sdpCtx = nil // publisher retirement does not erase delivered SDP
			waiting, waitingConn := codecSwitchWaitingRTSPClient(t, group)
			group.OnSdp(newSDP)
			for _, conn := range []net.Conn{playingConn, describingConn} {
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				var b [1]byte
				if _, err := conn.Read(b[:]); !errors.Is(err, io.EOF) {
					t.Fatalf("stale RTSP session did not disconnect: %v", err)
				}
			}
			if err := group.HandleNewRtspSubSessionPlay(describing); !errors.Is(err, base.ErrRtspClosedByObserver) {
				t.Fatalf("stale SETUP/PLAY was accepted: %v", err)
			}
			if offered := group.rtspSubSessionSet[waiting]; len(group.rtspSubSessionSet) != 1 || offered == nil || offered.GetVideoPayloadTypeBase() != tc.to {
				t.Fatal("waiting subscriber did not get the new codec")
			}
			_ = waitingConn.SetReadDeadline(time.Now().Add(time.Second))
			reply := make([]byte, 4096)
			if n, err := waitingConn.Read(reply); err != nil || !bytes.Contains(reply[:n], newSDP.RawSdp) {
				t.Fatalf("waiting subscriber did not receive an SDP response: %v", err)
			}
			fresh, _ := codecSwitchRTSPClient(t)
			if ok, raw := group.HandleNewRtspSubSessionDescribe(fresh); !ok || string(raw) != string(newSDP.RawSdp) {
				t.Fatal("fresh DESCRIBE did not return the new SDP")
			}
		})
	}
}

func codecSwitchSDP(t *testing.T, codec base.AvPacketPt) sdp.LogicContext {
	t.Helper()
	ctx, err := sdp.Pack(sdp.VideoInfo{VideoPt: codec, Vps: []byte{0x40, 0x01},
		Sps: []byte{0x67, 0x64, 0x00, 0x32}, Pps: []byte{0x68, 0xee, 0x3c, 0xb0}}, sdp.AudioInfo{})
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func codecSwitchRTSPClient(t *testing.T) (*rtsp.SubSession, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	command := rtsp.NewServerCommandSession(nil, server, rtsp.ServerAuthConfig{}, false, "")
	t.Cleanup(func() {
		_ = command.Dispose()
		_ = client.Close()
	})
	return rtsp.NewSubSession(base.UrlContext{}, command), client
}


type codecSwitchRTSPObserver struct {
	rtsp.IServerCommandSessionObserver
	group *Group
	received chan *rtsp.SubSession
}

func (o codecSwitchRTSPObserver) OnNewRtspSubSessionDescribe(s *rtsp.SubSession) (bool, []byte) {
	ok, raw := o.group.HandleNewRtspSubSessionDescribe(s)
	o.received <- s
	return ok, raw
}

func codecSwitchWaitingRTSPClient(t *testing.T, group *Group) (*rtsp.SubSession, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	received := make(chan *rtsp.SubSession, 1)
	command := rtsp.NewServerCommandSession(codecSwitchRTSPObserver{group: group, received: received},
		server, rtsp.ServerAuthConfig{}, false, "")
	done := make(chan struct{})
	go func() {
		_ = command.RunLoop()
		close(done)
	}()
	t.Cleanup(func() {
		_ = command.Dispose()
		_ = client.Close()
		<-done
	})
	_ = client.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(client, "DESCRIBE rtsp://127.0.0.1/live/codec-switch RTSP/1.0\r\nCSeq: 1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case session := <-received:
		return session, client
	case <-time.After(time.Second):
		t.Fatal("server did not read DESCRIBE")
		return nil, nil
	}
}
