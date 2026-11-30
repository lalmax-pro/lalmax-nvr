package gb28181

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/stretchr/testify/require"
)

// playDialogClient answers INVITE with a confirmed dialog (Contact + To tag)
// and accepts the follow-up ACK, INFO and BYE exchanges in-process.
func playDialogClient(t *testing.T) (*GB28181API, *fakeTxRequester) {
	t.Helper()
	client, requester := newTestSIPClient(t, func(req *sip.Request) []*sip.Response {
		switch req.Method {
		case sip.INVITE:
			res := sip.NewResponseFromRequest(req, 200, "OK", []byte("v=0\r\n"))
			res.AppendHeader(sip.NewHeader("Contact", "<sip:34020000001320000001@127.0.0.1:5060>"))
			return []*sip.Response{sip.NewResponseFromRequest(req, 100, "Trying", nil), res}
		default:
			return []*sip.Response{sip.NewResponseFromRequest(req, 200, "OK", nil)}
		}
	})
	store := NewDeviceStore(nil, nil)
	dev := &Device{
		DeviceID:  "34020000001320000001",
		IsOnline:  true,
		Transport: "UDP",
		Address:   "192.0.2.20:5060",
	}
	ch := &Channel{ChannelID: "34020000001320000002", device: dev}
	dev.Channels.Store(ch.ChannelID, ch)
	store.Store(dev.DeviceID, dev)

	api := &GB28181API{
		cfg: &Config{
			ID:      "34020000002000000001",
			Host:    "192.0.2.10",
			MediaIP: "192.0.2.10",
		},
		store:       store,
		streams:     &streamsManager{},
		client:      client,
		mediaEngine: &stubMediaEngine{},
	}
	return api, requester
}

func TestPlayFullDialogLifecycle(t *testing.T) {
	api, requester := playDialogClient(t)
	engine := api.mediaEngine.(*stubMediaEngine)

	ssrc, err := api.Play(&PlayInput{
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002",
	})
	require.NoError(t, err)
	require.NotEmpty(t, ssrc)
	require.Equal(t, "udp", engine.lastRTPReq.Protocol)
	require.Equal(t, "rtp", engine.lastRTPReq.AppName)
	require.Equal(t, ssrc, engine.lastRTPReq.SSRC)
	require.Contains(t, string(requester.Requests()[0].Body()), "y="+ssrc)
	require.True(t, api.streams.hasTrackedSession("34020000001320000001", "34020000001320000002"))

	stream, ok := api.streams.loadStream(playStreamKey("34020000001320000001", "34020000001320000002"))
	require.True(t, ok)
	require.NotEmpty(t, stream.CallID)
	require.NotEmpty(t, stream.FromTag)
	require.NotEmpty(t, stream.ToTag)
	require.NotEmpty(t, stream.RemoteURI)
	require.NotZero(t, stream.InviteCSeq)
	require.Equal(t, "UDP", stream.Transport)
	require.Equal(t, "sess", stream.SessionID)

	require.NoError(t, api.PlaySpeed(&PlaySpeedInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID, Speed: 2}))
	require.NoError(t, api.PlaySeek(&PlaySeekInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID, SeekTime: 30}))
	require.NoError(t, api.PlayPause(&PlayPauseInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID}))
	require.NoError(t, api.PlayResume(&PlayPauseInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID}))

	var infoBodies []string
	for _, req := range requester.Requests() {
		if req.Method == sip.INFO {
			infoBodies = append(infoBodies, string(req.Body()))
			require.NotNil(t, req.GetHeader("Content-Type"))
			require.Equal(t, "Application/MANSRTSP", req.GetHeader("Content-Type").Value())
		}
	}
	require.Len(t, infoBodies, 4)
	require.Contains(t, infoBodies[0], "Scale: 2.000000")
	require.Contains(t, infoBodies[1], "Range: npt=30.000-")
	require.Contains(t, infoBodies[2], "PAUSE RTSP/1.0")
	require.Contains(t, infoBodies[3], "Range: npt=now-")

	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID}))
	require.False(t, api.streams.hasTrackedSession(stream.DeviceID, stream.ChannelID))
	require.Contains(t, engine.stopped, "sess")
	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID}))

	var sawBye bool
	for _, req := range requester.Requests() {
		if req.Method == sip.BYE {
			sawBye = true
			require.Equal(t, stream.InviteCSeq+5, req.CSeq().SeqNo)
		}
	}
	require.True(t, sawBye, "StopPlay must terminate the SIP dialog")
}

func TestPlaybackAndPlaybackControlDialog(t *testing.T) {
	api, requester := playDialogClient(t)
	now := time.Now()
	ssrc, err := api.Playback(&PlaybackInput{
		DeviceID:  "34020000001320000001",
		ChannelID: "34020000001320000002",
		StartTime: now.Add(-time.Hour),
		EndTime:   now,
	})
	require.NoError(t, err)
	require.NotEmpty(t, ssrc)

	var invite *sip.Request
	for _, req := range requester.Requests() {
		if req.Method == sip.INVITE {
			invite = req
		}
	}
	require.NotNil(t, invite)
	require.Contains(t, string(invite.Body()), "s=Playback")
	require.Equal(t, ssrc, api.mediaEngine.(*stubMediaEngine).lastRTPReq.SSRC)
	require.Contains(t, string(invite.Body()), "y="+ssrc)
	require.Contains(t, string(invite.Body()), "t=")

	require.NoError(t, api.PlaySpeed(&PlaySpeedInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002", Speed: 4}))
	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"}))
}

func TestPlayTCPModeAndSinglePortRequest(t *testing.T) {
	api, _ := playDialogClient(t)
	api.cfg.MediaPort = 10000
	engine := api.mediaEngine.(*stubMediaEngine)

	ssrc, err := api.Play(&PlayInput{
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002",
		StreamMode: 1, StreamNumber: 1,
	})
	require.NoError(t, err)
	require.NotEmpty(t, ssrc)
	require.Equal(t, "tcp", engine.lastRTPReq.Protocol)
	require.Equal(t, 10000, engine.lastRTPReq.Port)

	stream, _ := api.streams.loadStream(playStreamKey("34020000001320000001", "34020000001320000002"))
	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: stream.DeviceID, ChannelID: stream.ChannelID}))
}

func TestPlayEnsurePlayRestartsStaleSession(t *testing.T) {
	api, _ := playDialogClient(t)
	key := playStreamKey("34020000001320000001", "34020000001320000002")
	// A dialog that is older than the publish grace period restarts.
	api.streams.storeStream(key, &Streams{
		DeviceID:   "34020000001320000001",
		ChannelID:  "34020000001320000002",
		SSRC:       "old-ssrc",
		SessionID:  "old-session",
		CallID:     "old-call",
		FromTag:    "from-tag",
		ToTag:      "to-tag",
		InviteCSeq: 1,
		Transport:  "UDP",
		StartedAt:  time.Now().Add(-2 * time.Minute),
	})
	t.Cleanup(func() { api.streams.deleteStream(key) })

	ssrc, err := api.EnsurePlay(&PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"})
	require.NoError(t, err)
	require.NotEmpty(t, ssrc)
	require.NotEqual(t, "old-ssrc", ssrc)
	engine := api.mediaEngine.(*stubMediaEngine)
	require.Contains(t, engine.stopped, "old-session")
	_, attempted := api.recoveryAttempts.Load(key)
	require.True(t, attempted)
	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"}))
}

func TestPlayInviteRejectedAndSendFailure(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		api, _ := playDialogClient(t)
		client, _ := newTestSIPClient(t, func(req *sip.Request) []*sip.Response {
			return []*sip.Response{sip.NewResponseFromRequest(req, 403, "Forbidden", nil)}
		})
		api.client = client
		_, err := api.Play(&PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"})
		require.ErrorContains(t, err, "INVITE rejected: 403")
		require.False(t, api.streams.hasTrackedSession("34020000001320000001", "34020000001320000002"))
		engine := api.mediaEngine.(*stubMediaEngine)
		require.Contains(t, engine.stopped, "sess")
	})

	t.Run("send failure", func(t *testing.T) {
		api, _ := playDialogClient(t)
		client, _ := newTestSIPClientFailing(t, errors.New("no route to device"))
		api.client = client
		_, err := api.Play(&PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"})
		require.ErrorContains(t, err, "INVITE send failed")
	})

	t.Run("playback rejected", func(t *testing.T) {
		api, _ := playDialogClient(t)
		client, _ := newTestSIPClient(t, func(req *sip.Request) []*sip.Response {
			return []*sip.Response{sip.NewResponseFromRequest(req, 486, "Busy Here", nil)}
		})
		api.client = client
		_, err := api.Playback(&PlaybackInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"})
		require.ErrorContains(t, err, "INVITE rejected: 486")
	})
}

func TestSendSIPInfoFailureModes(t *testing.T) {
	api, _ := playDialogClient(t)
	stream := &Streams{
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002",
		CallID: "call-id", FromTag: "from", ToTag: "to",
	}

	t.Run("missing device", func(t *testing.T) {
		require.ErrorContains(t, api.sendSIPInfo(&Streams{DeviceID: "missing"}, "body", "Application", "MANSRTSP"), "device not found")
	})

	t.Run("rejected", func(t *testing.T) {
		client, _ := newTestSIPClient(t, func(req *sip.Request) []*sip.Response {
			return []*sip.Response{sip.NewResponseFromRequest(req, 403, "Forbidden", nil)}
		})
		api.client = client
		err := api.sendSIPInfo(stream, "body", "Application", "MANSRTSP")
		require.ErrorContains(t, err, "SIP INFO rejected: 403")
	})

	t.Run("transport failure", func(t *testing.T) {
		client, _ := newTestSIPClientFailing(t, errors.New("device gone"))
		api.client = client
		err := api.sendSIPInfo(stream, "body", "Application", "MANSRTSP")
		require.ErrorContains(t, err, "SIP INFO failed")
	})
}

func TestSendPlayByeStatusHandling(t *testing.T) {
	api, requester := playDialogClient(t)
	originalClient := api.client
	stream := &Streams{
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002",
		CallID: "call-id", FromTag: "from", ToTag: "to", InviteCSeq: 5,
		SessionID: "sess", Transport: "TCP", RemoteURI: "sip:34020000001320000002@192.0.2.20:5060",
	}

	require.NoError(t, api.sendPlayBye(context.Background(), stream, 1))
	byes := 0
	for _, req := range requester.Requests() {
		if req.Method == sip.BYE {
			byes++
			require.Equal(t, "TCP", req.Transport())
			require.Equal(t, "sip:34020000001320000002@192.0.2.20:5060", req.Recipient.String())
		}
	}
	require.Equal(t, 1, byes)

	// 481 means the remote dialog is already gone and cleanup may continue.
	client481, _ := newTestSIPClient(t, func(req *sip.Request) []*sip.Response {
		return []*sip.Response{sip.NewResponseFromRequest(req, 481, "Call/Transaction Does Not Exist", nil)}
	})
	api.client = client481
	require.NoError(t, api.sendPlayBye(context.Background(), stream, 1))

	// A real rejection must be surfaced so the session is retained.
	client500, _ := newTestSIPClient(t, func(req *sip.Request) []*sip.Response {
		return []*sip.Response{sip.NewResponseFromRequest(req, 500, "Server Error", nil)}
	})
	api.client = client500
	require.ErrorContains(t, api.sendPlayBye(context.Background(), stream, 1), "SIP BYE rejected")

	clientFail, _ := newTestSIPClientFailing(t, errors.New("network down"))
	api.client = clientFail
	require.ErrorContains(t, api.sendPlayBye(context.Background(), stream, 1), "SIP BYE")

	// An unparsable RemoteURI falls back to the device address.
	api.client = originalClient
	noRemote := &Streams{
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002",
		CallID: "call-id", FromTag: "from", ToTag: "to", RemoteURI: "::not a uri::",
	}
	require.NoError(t, api.sendPlayBye(context.Background(), noRemote, 1))
}

// The fixture exercises the wire parser and the channel-to-platform direction.
// It is synthetic; no device capture is asserted by this test.
func deviceByeFixture(t *testing.T) *sip.Request {
	t.Helper()
	wire, err := os.ReadFile("testdata/device-bye-synthetic.sip")
	require.NoError(t, err)
	msg, err := sip.ParseMessage([]byte(strings.ReplaceAll(string(wire), "\n", "\r\n") + "\r\n"))
	require.NoError(t, err)
	req, ok := msg.(*sip.Request)
	require.True(t, ok)
	require.Equal(t, sip.BYE, req.Method)
	return req
}

func TestHandlerByeStopsMatchingStream(t *testing.T) {
	api, _ := playDialogClient(t)
	engine := api.mediaEngine.(*stubMediaEngine)
	const device, channel, otherChannel = "34020000001320000001", "34020000001320000002", "34020000001320000003"
	key, otherKey := playStreamKey(device, channel), playStreamKey(device, otherChannel)
	api.streams.storeStream(key, &Streams{
		DeviceID: device, ChannelID: channel, SessionID: "sess-a",
		CallID: "test-call-id", FromTag: "local-a", ToTag: "remote-a",
	})
	api.streams.storeStream(otherKey, &Streams{
		DeviceID: device, ChannelID: otherChannel, SessionID: "sess-b",
		CallID: "call-b", FromTag: "local-b", ToTag: "remote-b",
	})
	bye := func(from, to, call, remoteTag, localTag string) int {
		req := newTestInboundRequest(sip.BYE, from, to, "")
		*req.CallID() = sip.CallIDHeader(call)
		if remoteTag != "" {
			req.From().Params.Add("tag", remoteTag)
		}
		if localTag != "" {
			req.To().Params.Add("tag", localTag)
		}
		tx := newFakeServerTx()
		api.handlerBye(req, tx)
		return tx.StatusCodes()[0]
	}
	require.Equal(t, 481, bye(device, api.cfg.ID, "unknown", "remote-a", "local-a"))
	require.Equal(t, 481, bye("wrong-device", api.cfg.ID, "test-call-id", "remote-a", "local-a"))
	require.Equal(t, 481, bye(otherChannel, api.cfg.ID, "test-call-id", "remote-a", "local-a"))
	require.Equal(t, 481, bye(device, api.cfg.ID, "test-call-id", "local-a", "remote-a"))
	require.Equal(t, 481, bye(device, api.cfg.ID, "test-call-id", "", "local-a"))
	require.Equal(t, 481, bye(channel, api.cfg.ID, "test-call-id", "remote-a", ""))
	require.Equal(t, 481, bye(device, api.cfg.ID, "test-call-id", "", ""))
	require.Empty(t, engine.stopped)
	tx := newFakeServerTx()
	api.handlerBye(deviceByeFixture(t), tx)
	require.Equal(t, []int{200}, tx.StatusCodes())
	require.False(t, api.streams.hasTrackedSession(device, channel))
	require.True(t, api.streams.hasTrackedSession(device, otherChannel))

	api.streams.storeStream(key, &Streams{
		DeviceID: device, ChannelID: channel, SessionID: "sess-new",
		CallID: "new-call", FromTag: "local-new", ToTag: "remote-new",
	})
	require.Equal(t, 481, bye(device, api.cfg.ID, "test-call-id", "remote-a", "local-a"))
	require.True(t, api.streams.hasTrackedSession(device, channel))
	require.Equal(t, []string{"sess-a"}, engine.stopped)
	require.Equal(t, 200, bye(device, otherChannel, "call-b", "", ""))
	require.Equal(t, []string{"sess-a", "sess-b"}, engine.stopped)
}

func TestConcurrentByeAndStopCloseReceiverOnce(t *testing.T) {
	api, _ := playDialogClient(t)
	const device, channel = "34020000001320000001", "34020000001320000002"
	key := playStreamKey(device, channel)
	stream := &Streams{
		DeviceID: device, ChannelID: channel, SessionID: "sess-a",
		CallID: "test-call-id", FromTag: "local", ToTag: "remote",
	}
	api.streams.storeStream(key, stream)
	req := newTestInboundRequest(sip.BYE, device, api.cfg.ID, "")
	req.From().Params.Add("tag", "remote")
	req.To().Params.Add("tag", "local")
	tx := newFakeServerTx()
	var wg sync.WaitGroup
	var stopErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		api.handlerBye(req, tx)
	}()
	go func() {
		defer wg.Done()
		stopErr = api.StopPlay(&StopPlayInput{DeviceID: device, ChannelID: channel})
	}()
	wg.Wait()
	require.NoError(t, stopErr)
	require.False(t, api.streams.hasTrackedSession(device, channel))
	require.Equal(t, []string{"sess-a"}, api.mediaEngine.(*stubMediaEngine).stopped)
}

func TestStopPlayRetriesReceiverCleanupWithoutResendingBye(t *testing.T) {
	api, requester := playDialogClient(t)
	const device, channel = "34020000001320000001", "34020000001320000002"
	stream := &Streams{
		DeviceID: device, ChannelID: channel, SessionID: "sess-a",
		CallID: "test-call-id", FromTag: "local", ToTag: "remote",
	}
	api.streams.storeStream(playStreamKey(device, channel), stream)
	engine := api.mediaEngine.(*stubMediaEngine)
	engine.stopRTPErr = errors.New("receiver unavailable")
	in := &StopPlayInput{DeviceID: device, ChannelID: channel}
	require.ErrorContains(t, api.StopPlay(in), "receiver unavailable")
	require.True(t, stream.dialogClosed.Load())
	require.True(t, api.streams.hasTrackedSession(device, channel), "retain cleanup state")
	require.False(t, api.streams.IsStreamPlaying(StreamID(device, channel)))
	engine.stopRTPErr = nil
	require.NoError(t, api.StopPlay(in))
	require.False(t, api.streams.hasTrackedSession(device, channel))
	require.Len(t, requester.requests, 1)
}

func TestIncomingByeRetriesReceiverCleanup(t *testing.T) {
	api, requester := playDialogClient(t)
	const device, channel = "34020000001320000001", "34020000001320000002"
	key := playStreamKey(device, channel)
	api.streams.storeStream(key, &Streams{
		DeviceID: device, ChannelID: channel, SessionID: "sess-a",
		CallID: "test-call-id", FromTag: "local-a", ToTag: "remote-a",
	})
	engine := api.mediaEngine.(*stubMediaEngine)
	engine.stopRTPErr = errors.New("receiver unavailable")
	tx := newFakeServerTx()
	api.handlerBye(deviceByeFixture(t), tx)
	require.Equal(t, []int{200}, tx.StatusCodes())
	require.True(t, api.streams.hasTrackedSession(device, channel), "keep the receiver available for cleanup retry")
	require.False(t, api.streams.IsStreamPlaying(StreamID(device, channel)))

	engine.stopRTPErr = nil
	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: device, ChannelID: channel}))
	require.False(t, api.streams.hasTrackedSession(device, channel))
	require.Empty(t, requester.requests, "a remotely closed dialog must not send a second BYE")
}

func TestBuildPlaySDPStreamNumberAndPlaybackFields(t *testing.T) {
	sdp := string(buildPlaySDP("dev", "ch", "192.0.2.10", 30000, 0, "0000000033", true,
		time.Unix(1700000000, 0), time.Unix(1700003600, 0), 1))
	require.True(t, strings.Contains(sdp, "s=Playback"))
	require.True(t, strings.Contains(sdp, "t=1700000000 1700003600"))
	require.True(t, strings.Contains(sdp, "y=0000000033"))
	require.True(t, strings.Contains(sdp, "f= v/2/1///a/1///"))
}

type negotiatedSSRCMedia struct {
	*stubMediaEngine
	updated uint32
}

func (m *negotiatedSSRCMedia) UpdateRTPReceiveSSRC(_ context.Context, sessionID string, ssrc uint32) error {
	if sessionID != "sess" {
		return errors.New("wrong receiver ID")
	}
	m.updated = ssrc
	return nil
}

func TestInviteNegotiatedSSRCAndPeerBye(t *testing.T) {
	for _, playback := range []bool{false, true} {
		name := "live"
		if playback {
			name = "playback"
		}
		t.Run(name, func(t *testing.T) {
			api, requester := playDialogClient(t)
			engine := &negotiatedSSRCMedia{stubMediaEngine: &stubMediaEngine{}}
			api.mediaEngine = engine
			requester.handler = func(req *sip.Request) []*sip.Response {
				if req.Method == sip.ACK {
					require.Equal(t, uint32(1234567890), engine.updated, "receiver must update before ACK")
					return nil
				}
				require.Equal(t, sip.INVITE, req.Method)
				require.NotContains(t, string(req.Body()), "y=1234567890")
				res := sip.NewResponseFromRequest(req, 200, "OK", []byte("v=0\r\ny=1234567890\r\n"))
				return []*sip.Response{res}
			}
			const d, c = "34020000001320000001", "34020000001320000002"
			var ssrc string
			var err error
			if playback {
				ssrc, err = api.Playback(&PlaybackInput{DeviceID: d, ChannelID: c, StartTime: time.Now().Add(-time.Hour), EndTime: time.Now()})
			} else {
				ssrc, err = api.Play(&PlayInput{DeviceID: d, ChannelID: c})
			}
			require.NoError(t, err)
			require.Equal(t, "1234567890", ssrc)
			require.Equal(t, uint32(1234567890), engine.updated)
			req := requester.Requests()[0]
			stream, ok := api.streams.loadStream(playStreamKey(d, c))
			require.True(t, ok)
			require.Equal(t, ssrc, stream.SSRC)
			require.Equal(t, req.From().Address.User, stream.LocalIdentity.User)
			require.NotEqual(t, api.cfg.ID, stream.LocalIdentity.User)
			bye := sip.NewRequest(sip.BYE, stream.LocalIdentity)
			bye.AppendHeader(&sip.FromHeader{Address: stream.RemoteIdentity, Params: sip.NewParams()})
			bye.From().Params.Add("tag", stream.ToTag)
			bye.AppendHeader(&sip.ToHeader{Address: stream.LocalIdentity, Params: sip.NewParams()})
			bye.To().Params.Add("tag", stream.FromTag)
			id := sip.CallIDHeader(stream.CallID)
			bye.AppendHeader(&id)
			bye.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.BYE})
			tx := newFakeServerTx()
			api.handlerBye(bye, tx)
			require.Equal(t, []int{200}, tx.StatusCodes())
			require.False(t, api.streams.hasTrackedSession(d, c))
			require.Equal(t, []string{"sess"}, engine.stopped)
		})
	}
}

func TestPlayOwnedRollbackOnlyStopsCreatedGeneration(t *testing.T) {
	api, _ := playDialogClient(t)
	in := &PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"}
	_, prepareA, err := api.playOwned(in, true)
	require.NoError(t, err)
	require.NotNil(t, prepareA, "ensure created A")
	_, reused, err := api.playOwned(in, true)
	require.ErrorIs(t, err, ErrPlayProvisioning)
	require.Nil(t, reused, "uncommitted dialog is not reusable")
	_, prepareB, err := api.playOwned(in, false)
	require.NoError(t, err)
	require.NotNil(t, prepareB)
	k := playStreamKey(in.DeviceID, in.ChannelID)
	b, ok := api.streams.loadStream(k)
	require.True(t, ok)
	syncErr := errors.New("camera write failed")
	require.ErrorIs(t, prepareA(context.Background(), func(context.Context) error {
		t.Fatal("a replaced dialog must not touch camera configuration")
		return syncErr
	}), ErrPlaySessionEnded)
	live, ok := api.streams.loadStream(k)
	require.True(t, ok)
	require.Same(t, b, live)
	require.True(t, live.isPlaying())
	require.NoError(t, prepareB(context.Background(), func(context.Context) error { return nil }))
	_, reused, err = api.playOwned(in, true)
	require.NoError(t, err, "committed dialog is reusable")
	require.ErrorIs(t, reused(context.Background(), func(context.Context) error { return syncErr }), syncErr)
	require.True(t, api.streams.hasTrackedSession(in.DeviceID, in.ChannelID), "sync failure cannot close a reused dialog")
	require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: in.DeviceID, ChannelID: in.ChannelID}))
	require.ErrorIs(t, reused(context.Background(), func(context.Context) error {
		t.Fatal("a stopped dialog must not touch camera configuration")
		return nil
	}), ErrPlaySessionEnded)
}

func TestPeerByeReleasesMediaWhileCameraSyncIsBlocked(t *testing.T) {
	api, _ := playDialogClient(t)
	const d, c = "34020000001320000001", "34020000001320000002"
	_, prepare, err := api.playOwned(&PlayInput{DeviceID: d, ChannelID: c}, false)
	require.NoError(t, err)
	stream, ok := api.streams.loadStream(playStreamKey(d, c))
	require.True(t, ok)

	entered := make(chan context.Context, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	syncDone := make(chan error, 1)
	go func() {
		syncDone <- prepare(context.Background(), func(ctx context.Context) error {
			entered <- ctx
			<-release // Model a driver that cannot return immediately on cancellation.
			return ctx.Err()
		})
	}()

	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var syncCtx context.Context
	select {
	case syncCtx = <-entered:
	case <-deadline.Done():
		t.Fatal("camera sync did not start")
	}
	bye := sip.NewRequest(sip.BYE, stream.LocalIdentity)
	bye.AppendHeader(&sip.FromHeader{Address: stream.RemoteIdentity, Params: sip.NewParams()})
	bye.From().Params.Add("tag", stream.ToTag)
	bye.AppendHeader(&sip.ToHeader{Address: stream.LocalIdentity, Params: sip.NewParams()})
	bye.To().Params.Add("tag", stream.FromTag)
	id := sip.CallIDHeader(stream.CallID)
	bye.AppendHeader(&id)
	bye.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.BYE})
	tx := newFakeServerTx()
	byeDone := make(chan struct{})
	go func() {
		api.handlerBye(bye, tx)
		close(byeDone)
	}()
	select {
	case <-byeDone:
	case <-deadline.Done():
		t.Fatal("peer BYE waited for blocked camera sync")
	}
	require.Equal(t, []int{200}, tx.StatusCodes())
	require.False(t, api.streams.hasTrackedSession(d, c))
	require.Equal(t, []string{"sess"}, api.mediaEngine.(*stubMediaEngine).stopped)
	require.ErrorIs(t, context.Cause(syncCtx), ErrPlaySessionEnded)
	unblock()
	select {
	case err := <-syncDone:
		require.ErrorIs(t, err, ErrPlaySessionEnded)
	case <-deadline.Done():
		t.Fatal("canceled sync did not return")
	}
}

func TestPlayRegistersDialogBeforePeerByeFromACK(t *testing.T) {
	for _, name := range []string{"live", "playback"} {
		t.Run(name, func(t *testing.T) {
			api, requester := playDialogClient(t)
			const d, c = "34020000001320000001", "34020000001320000002"
			var statuses []int
			requester.handler = func(req *sip.Request) []*sip.Response {
				if req.Method == sip.ACK {
					// The fake peer responds to the ACK before WriteRequest returns.
					bye := sip.NewRequest(sip.BYE, req.From().Address)
					bye.AppendHeader(&sip.FromHeader{Address: req.To().Address, Params: req.To().Params.Clone()})
					bye.AppendHeader(&sip.ToHeader{Address: req.From().Address, Params: req.From().Params.Clone()})
					bye.AppendHeader(sip.HeaderClone(req.CallID()))
					bye.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.BYE})
					tx := newFakeServerTx()
					api.handlerBye(bye, tx)
					statuses = tx.StatusCodes()
					return nil
				}
				return []*sip.Response{sip.NewResponseFromRequest(req, 200, "OK", nil)}
			}
			var err error
			if name == "live" {
				_, err = api.Play(&PlayInput{DeviceID: d, ChannelID: c})
			} else {
				_, err = api.Playback(&PlaybackInput{DeviceID: d, ChannelID: c})
			}
			require.ErrorIs(t, err, ErrPlaySessionEnded)
			require.Equal(t, []int{200}, statuses)
			require.False(t, api.streams.hasTrackedSession(d, c))
			require.Equal(t, []string{"sess"}, api.mediaEngine.(*stubMediaEngine).stopped)
		})
	}
}

func TestSSRCWrapSkipsAllZeroOnly(t *testing.T) {
	m := &streamsManager{ssrc: 8998}
	require.Equal(t, "0000008999", m.getSSRC("4400000000"))
	require.Equal(t, "0000000001", m.getSSRC("4400000000"))
	require.Equal(t, "0000000002", m.getSSRC("4400000000"))
	m = &streamsManager{ssrc: 8999}
	require.Equal(t, "0200000000", m.getSSRC("3402000000"))
}

func TestNegotiatedSSRCFailureRetainsReceiverForRetry(t *testing.T) {
	for _, playback := range []bool{false, true} {
		name := "live"
		if playback {
			name = "playback"
		}
		t.Run(name, func(t *testing.T) {
			api, requester := playDialogClient(t)
			t.Cleanup(api.stopCleanupWorkers)
			engine := api.mediaEngine.(*stubMediaEngine) // deliberately lacks SSRC update support
			engine.stopRTPErr = errors.New("media service unavailable")
			api.cleanupTiming = &playCleanupTiming{wait: time.Second, transaction: time.Second, backoff: time.Millisecond, tombstone: time.Millisecond}
			requester.handler = func(req *sip.Request) []*sip.Response {
				switch req.Method {
				case sip.INVITE:
					return []*sip.Response{sip.NewResponseFromRequest(req, 200, "OK", []byte("v=0\r\ny=1234567890\r\n"))}
				case sip.BYE:
					return []*sip.Response{sip.NewResponseFromRequest(req, 200, "OK", nil)}
				default:
					return nil
				}
			}
			in := &PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"}
			var err error
			if playback {
				_, err = api.Playback(&PlaybackInput{DeviceID: in.DeviceID, ChannelID: in.ChannelID})
			} else {
				_, err = api.Play(in)
			}
			require.ErrorContains(t, err, "update RTP receiver SSRC")
			stream, ok := api.streams.loadStream(playStreamKey(in.DeviceID, in.ChannelID))
			require.True(t, ok)
			cleanupReceive(t, stream.stopDone)
			require.Equal(t, "sess", stream.SessionID)
			require.True(t, stream.dialogClosed.Load())
			require.True(t, stream.Lifecycle().Retryable)
			engine.stopRTPErr = nil
			require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: in.DeviceID, ChannelID: in.ChannelID}))
			require.False(t, api.streams.hasTrackedSession(in.DeviceID, in.ChannelID))
		})
	}
}
