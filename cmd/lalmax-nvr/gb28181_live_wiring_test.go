package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestRecoveryGuardReopensCommittedBindings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nvr.db")
	db, err := storage.New(path)
	require.NoError(t, err)
	require.NoError(t, db.Init(ctx))
	in := gb28181.PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"}
	id := in.DeviceID + ":" + in.ChannelID
	_, err = db.CreateGB28181Camera(ctx, id, "camera", "")
	require.NoError(t, err)
	for _, stream := range []string{"alpha", "beta", "gamma"} {
		require.NoError(t, db.SetCameraStream(ctx, id, stream))
	}
	require.NoError(t, db.Close())
	db, err = storage.New(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	guard := recoveryGuard(db)
	check := func(stream string, want bool) {
		t.Helper()
		in.InternalID = stream
		allowed, err := guard(ctx, in)
		require.NoError(t, err)
		require.Equal(t, want, allowed, stream)
	}
	check(id, false)
	check("alpha", false)
	check("beta", false)
	check("gamma", true)
	_, err = db.ArchiveCameraRuntime(ctx, id)
	require.NoError(t, err)
	check("gamma", false)
	_, err = db.RestoreCameraRuntime(ctx, id)
	require.NoError(t, err)
	check("gamma", true)
}

func TestGBRecordingTargetFromPlan(t *testing.T) {
	ctx := context.Background()
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	defer app.Stop()
	id := "34020000001320000001:34020000001320000002"
	_, err = app.db.CreateGB28181Camera(ctx, id, "camera", "")
	require.NoError(t, err)
	require.NoError(t, app.db.SetCameraStream(ctx, id, "alpha"))
	require.NoError(t, app.camMgr.SyncGB28181Camera(ctx, id, "alpha", false))
	plan := storage.RecordingPlan{StreamID: "alpha", Enabled: true, Mode: storage.RecordingModeContinuous}
	check := func(want bool) {
		t.Helper()
		require.NoError(t, app.db.UpsertRecordingPlan(ctx, &plan))
		require.NoError(t, app.recPlanner.Refresh(ctx))
		target, ok := app.gbRecordingTarget("alpha")
		require.Equal(t, want, ok)
		if ok {
			require.Equal(t, "alpha", target.StreamID)
			require.Equal(t, id, target.DeviceID+":"+target.ChannelID)
		}
	}
	check(true)
	require.NoError(t, app.camMgr.PauseRecordingManually(ctx, id))
	check(false)
	require.NoError(t, app.camMgr.ResumeRecordingManually(ctx, id))
	check(true)
	plan.Enabled = false
	check(false)
	plan.Enabled = true
	plan.Mode = storage.RecordingModeEvent
	check(false)
	app.camMgr.SetRecordingModeSource(app.recPlanner.Mode)
	app.eventMgr.SetControls(nil, nil)
	app.camMgr.HandleActivity(id, "motion")
	defer app.eventMgr.Stop()
	require.True(t, app.eventMgr.IsActive(id))
	check(true)
	require.NoError(t, app.camMgr.PauseRecordingManually(ctx, id))
	check(false)
	require.NoError(t, app.camMgr.ResumeRecordingManually(ctx, id))
	check(true)
	plan.Enabled = false
	check(false)
	require.False(t, app.eventActive("alpha"))
	plan.Enabled = true
	check(true)
	app.eventMgr.End(id, "expired")
	check(false)
}

// Only the media engine is stubbed. No HTTP play request, viewer or REGISTER.
func TestGBRecordingKeepaliveWithoutViewer(t *testing.T) {
	for _, mode := range []string{storage.RecordingModeContinuous, storage.RecordingModeEvent} {
		t.Run(mode, func(t *testing.T) { testGBRecordingKeepalive(t, mode) })
	}
}
func testGBRecordingKeepalive(t *testing.T, mode string) {
	t.Helper()
	peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer peer.Close()
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"error_code":0,"data":{"session_id":"test","port":30000}}`)
	}))
	defer engine.Close()
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	cfg.Media.LalmaxHTTPAddr = engine.URL
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	defer app.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const dev = "34020000001320000001"
	const ch = "34020000001320000002"
	const id = dev + ":" + ch
	now := time.Now()
	addr := peer.LocalAddr().String()
	require.NoError(t, app.db.UpsertGB28181Device(ctx, &storage.GB28181DeviceRow{DeviceID: dev, Address: addr, RegisteredTransport: "UDP", LastRegisterAt: &now}))
	require.NoError(t, app.db.UpsertGB28181Channel(ctx, &storage.GB28181ChannelRow{DeviceID: dev, ChannelID: ch, Name: "camera"}))
	_, err = app.db.CreateGB28181Camera(ctx, id, "camera", "")
	require.NoError(t, err)
	require.NoError(t, app.camMgr.SyncGB28181Camera(ctx, id, id, false))
	require.NoError(t, app.db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: id, Mode: mode, Enabled: true}))
	require.NoError(t, app.recPlanner.Refresh(ctx))
	if mode == storage.RecordingModeEvent {
		app.camMgr.SetRecordingModeSource(app.recPlanner.Mode)
		app.eventMgr.SetControls(nil, nil)
		app.camMgr.HandleActivity(id, "motion")
		defer app.eventMgr.Stop()
	}
	enabled := true
	gb := &config.GB28181Config{Enabled: &enabled, ID: "34020000002000000001", Password: "secret", MediaIP: "127.0.0.1", Host: "127.0.0.1", Port: freeTCPPort(t)}
	require.NoError(t, app.RestartGB28181(ctx, gb))
	done := make(chan struct{})
	go func() { defer close(done); app.runGBRecording(ctx) }()
	defer func() { cancel(); <-done }()
	dst := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: gb.Port}
	body := "<Notify><CmdType>Keepalive</CmdType><SN>1</SN><DeviceID>" + dev + "</DeviceID><Status>OK</Status></Notify>"
	uri := "sip:" + gb.ID + "@" + dst.String()
	wire := fmt.Sprintf("MESSAGE %s SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bKtest;rport\r\nFrom: <sip:%s@%s>;tag=abc\r\nTo: <%s>\r\nCall-ID: test-keepalive\r\nCSeq: 1 MESSAGE\r\nMax-Forwards: 70\r\nContent-Type: Application/MANSCDP+xml\r\nContent-Length: %d\r\n\r\n%s", uri, addr, dev, addr, uri, len(body), body)
	_, err = peer.WriteTo([]byte(wire), dst)
	require.NoError(t, err)
	require.NoError(t, peer.SetReadDeadline(time.Now().Add(4*time.Second)))
	buf := make([]byte, 8192)
	invited := false
	for {
		n, from, err := peer.ReadFrom(buf)
		require.NoError(t, err)
		msg, err := sip.ParseMessage(buf[:n])
		require.NoError(t, err)
		req, ok := msg.(*sip.Request)
		if !ok {
			continue
		}
		if req.Method == sip.ACK && invited {
			break
		}
		if req.Method != sip.INVITE {
			continue
		}
		require.Equal(t, ch, req.Recipient.User)
		invited = true
		res := sip.NewResponseFromRequest(req, 200, "OK", []byte("v=0\r\n"))
		res.AppendHeader(sip.NewHeader("Contact", "sip:"+ch+"@"+addr))
		_, err = peer.WriteTo([]byte(res.String()), from)
		require.NoError(t, err)
	}
	// Wait out the post-ACK binding check, then clean up the real dialog.
	app.gb28181Mu.Lock()
	app.gb28181Mu.Unlock()
	require.True(t, app.gb28181Svr.IsStreamPlaying(id))
	cancel()
	<-done
	stopped := make(chan error, 1)
	go func() {
		stopped <- app.gbControls().Stop(context.Background(), gbplay.Target{DeviceID: dev, ChannelID: ch})
	}()
	n, from, err := peer.ReadFrom(buf)
	require.NoError(t, err)
	msg, err := sip.ParseMessage(buf[:n])
	require.NoError(t, err)
	bye := msg.(*sip.Request)
	require.Equal(t, sip.BYE, bye.Method)
	_, err = peer.WriteTo([]byte(sip.NewResponseFromRequest(bye, 200, "OK", nil).String()), from)
	require.NoError(t, err)
	require.NoError(t, <-stopped)
}

func TestIssue259EventOwner(t *testing.T) {
	ctx := context.Background()
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	defer app.Stop()
	defer app.eventMgr.Stop()
	app.eventMgr.SetControls(nil, nil)
	app.camMgr.SetRecordingModeSource(app.recPlanner.Mode)
	a, b := "34020000001320000001:34020000001320000002", "34020000001320000003:34020000001320000004"
	for i, id := range []string{a, b} {
		stream := []string{"alpha", a}[i]
		_, err = app.db.CreateGB28181Camera(ctx, id, id, "")
		require.NoError(t, err)
		require.NoError(t, app.db.SetCameraStream(ctx, id, stream))
		require.NoError(t, app.camMgr.SyncGB28181Camera(ctx, id, stream, false))
		require.NoError(t, app.db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: stream, Enabled: true, Mode: storage.RecordingModeEvent}))
	}
	require.NoError(t, app.recPlanner.Refresh(ctx))
	check := func(first, second bool) {
		t.Helper()
		_, x := app.gbRecordingTarget("alpha")
		_, y := app.gbRecordingTarget(a)
		require.Equal(t, []bool{first, second}, []bool{x, y})
	}
	check(false, false)
	app.camMgr.HandleActivity(a, "motion")
	check(true, false)
	app.camMgr.HandleActivity(b, "motion")
	check(true, true)
	app.eventMgr.End(a, "expired")
	check(false, true)
	app.eventMgr.End(b, "expired")
	check(false, false)
}
