package gb28181

import (
	"context"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/stretchr/testify/require"
)

func TestRecoverExplicitPlayAfterRegistration(t *testing.T) {
	for _, mode := range []string{"logout", "hard-exit", "hard-exit-recent-dialog", "healthy-renewal", "operator-stop", "ensure-only", "normal-startup", "idle-hard-exit", "idle-logout", "expired-viewer"} {
		t.Run(mode, func(t *testing.T) {
			api, tx := playDialogClient(t)
			engine := api.mediaEngine.(*stubMediaEngine)
			t.Cleanup(api.stopCleanupWorkers)
			in := &PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002", InternalID: "existing-camera-key"}
			dev, _ := api.store.Load(in.DeviceID)
			key := playStreamKey(in.DeviceID, in.ChannelID)
			if mode == "ensure-only" {
				_, err := api.EnsurePlay(in)
				require.NoError(t, err)
				_, found := dev.liveRequests.Load(in.ChannelID)
				require.False(t, found)
				api.recoverLiveAfterRegister(in.DeviceID, time.Now())
				return
			}
			_, prepare, err := api.playOwned(in, false)
			require.NoError(t, err)
			_, found := dev.liveRequests.Load(in.ChannelID)
			require.False(t, found, "uncommitted camera does not create recovery demand")
			require.NoError(t, prepare(context.Background(), func(context.Context) error { return nil }))
			token, found := dev.liveRequests.Load(in.ChannelID)
			require.True(t, found)
			old, _ := api.streams.loadStream(key)
			if mode != "normal-startup" && mode != "hard-exit-recent-dialog" {
				old.StartedAt = time.Now().Add(-time.Minute)
			}
			if mode == "logout" || mode == "operator-stop" || mode == "expired-viewer" || mode == "idle-logout" {
				if mode != "idle-logout" {
					engine.getStream = &media.StreamInfo{Subscribers: []media.SessionInfo{{SessionID: "viewer", Protocol: "RTSP"}}}
				}
				api.rememberLiveViewersAtLogout(dev, old)
				engine.getStream = nil // SIP/receiver cleanup can also remove downstream clients
				if mode == "expired-viewer" {
					dev.liveOfflineViewers.Store(in.ChannelID, liveViewerEvidence{token.(*PlayInput), time.Now().Add(-time.Second)})
				}
				require.NoError(t, api.finishPlay(key, old)) // logout/peer BYE finished receiver cleanup
			}
			registeredAt := time.Now()
			switch mode {
			case "hard-exit", "hard-exit-recent-dialog":
				engine.getStream = &media.StreamInfo{
					Subscribers: []media.SessionInfo{{SessionID: "viewer", Protocol: "RTSP"}},
				}
				if mode == "hard-exit-recent-dialog" {
					old.StartedAt = time.Now().Add(-10 * time.Second)
					engine.getStream.LastFrameTime = time.Now().Add(-6 * time.Second)
				}
			case "healthy-renewal":
				engine.getStream = &media.StreamInfo{
					Active: true, Publisher: &media.SessionInfo{SessionID: "old"},
					LastFrameTime: registeredAt.Add(time.Second),
				}
			case "operator-stop":
				require.NoError(t, api.StopPlay(&StopPlayInput{DeviceID: in.DeviceID, ChannelID: in.ChannelID}))
			}
			target := &liveRecoveryTarget{request: token.(*PlayInput)}
			done := api.recoverLiveStep(context.Background(), dev, target, registeredAt)
			if mode == "hard-exit" || mode == "hard-exit-recent-dialog" {
				require.False(t, done, "no new INVITE before old receiver cleanup")
				require.Eventually(t, func() bool {
					_, present := api.streams.loadStream(key)
					return !present
				}, 4*time.Second, 10*time.Millisecond)
				done = api.recoverLiveStep(context.Background(), dev, target, registeredAt)
			}
			require.Equal(t, mode != "normal-startup", done)
			invites := 0
			for _, req := range tx.Requests() {
				if req.Method == sip.INVITE {
					invites++
				}
			}
			current, present := api.streams.loadStream(key)
			if mode == "logout" || mode == "hard-exit" || mode == "hard-exit-recent-dialog" {
				require.Equal(t, 2, invites)
				require.True(t, present)
				require.NotEqual(t, old.CallID, current.CallID)
				require.Equal(t, in.InternalID, current.InternalID)
			} else {
				require.Equal(t, 1, invites)
				if mode != "operator-stop" && mode != "expired-viewer" && mode != "idle-logout" {
					require.Same(t, old, current)
				} else {
					require.False(t, present)
				}
			}
		})
	}
}

func TestEnsureDoesNotReplaceSharedAlias(t *testing.T) {
	api, _ := playDialogClient(t)
	t.Cleanup(api.stopCleanupWorkers)
	in := PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002", InternalID: "alpha"}
	_, err := api.Play(&in)
	require.NoError(t, err)
	engine := api.mediaEngine.(*stubMediaEngine)
	engine.getStream = &media.StreamInfo{Subscribers: []media.SessionInfo{{SessionID: "viewer"}}}
	in.InternalID = "gamma"
	_, err = api.EnsurePlay(&in)
	require.Empty(t, engine.stopped)
	require.ErrorIs(t, err, ErrPlayShared)
	engine.getErr = context.DeadlineExceeded
	_, err = api.EnsurePlay(&in)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, engine.stopped)
	require.Equal(t, 1, engine.calls)
}

func TestRecoveryBindingFence(t *testing.T) {
	for _, mode := range []string{"before-cleanup", "before-invite", "during-invite", "read-error"} {
		t.Run(mode, func(t *testing.T) {
			api, tx := playDialogClient(t)
			t.Cleanup(api.stopCleanupWorkers)
			in := PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002", InternalID: "alpha"}
			_, err := api.Play(&in)
			require.NoError(t, err)
			dev, _ := api.store.Load(in.DeviceID)
			key := playStreamKey(in.DeviceID, in.ChannelID)
			old, _ := api.streams.loadStream(key)
			old.StartedAt = time.Now().Add(-time.Minute)
			token, _ := dev.liveRequests.Load(in.ChannelID)
			target := &liveRecoveryTarget{request: token.(*PlayInput)}
			engine := api.mediaEngine.(*stubMediaEngine)
			engine.getStream = &media.StreamInfo{Subscribers: []media.SessionInfo{{SessionID: "viewer"}}}
			if mode != "before-cleanup" {
				require.NoError(t, api.finishPlay(key, old))
			}
			checks := 0
			api.recoveryGuard = func(ctx context.Context, got PlayInput) (bool, error) {
				checks++
				require.Equal(t, in.InternalID, got.InternalID)
				if mode == "read-error" {
					return false, context.DeadlineExceeded
				}
				return mode == "during-invite" && checks == 1, nil
			}
			done := api.recoverLiveStep(context.Background(), dev, target, time.Now())
			require.Equal(t, mode != "read-error", done)
			_, remembered := dev.liveRequests.Load(in.ChannelID)
			require.Equal(t, mode == "read-error", remembered)
			invites := 0
			for _, req := range tx.Requests() {
				if req.Method == sip.INVITE {
					invites++
				}
			}
			if mode == "during-invite" {
				require.Equal(t, 2, invites)
				require.Len(t, engine.stopped, 2)
			} else {
				require.Equal(t, 1, invites)
			}
			if mode == "before-cleanup" {
				require.Empty(t, engine.stopped)
				require.True(t, old.isPlaying())
			}
		})
	}
}
