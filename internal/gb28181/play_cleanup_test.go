package gb28181

import (
	"fmt"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/stretchr/testify/require"
)

const cleanupTestWait = 5 * time.Second
const cleanupTestBackoff = time.Second
const cleanupTestTTL = 32 * time.Second

type cleanupTestTransaction struct {
	request *sip.Request
	tx      *fakeClientTx
}

type cleanupFixture struct {
	api      *GB28181API
	stream   *Streams
	media    *stubMediaEngine
	requests chan cleanupTestTransaction
	timers   map[time.Duration]chan time.Time
}

func newCleanupFixture(t *testing.T) *cleanupFixture {
	t.Helper()
	api, requester := playDialogClient(t)
	const device, channel = "34020000001320000001", "34020000001320000002"
	stream := &Streams{DeviceID: device, ChannelID: channel, SessionID: "receiver-A",
		CallID: "cleanup-generation", FromTag: "local", ToTag: "remote", InviteCSeq: 10}
	api.streams.storeStream(playStreamKey(device, channel), stream)
	fixture := &cleanupFixture{
		api: api, stream: stream, media: api.mediaEngine.(*stubMediaEngine),
		requests: make(chan cleanupTestTransaction, 2),
		timers: map[time.Duration]chan time.Time{
			cleanupTestWait: make(chan time.Time, 1), cleanupTestBackoff: make(chan time.Time, 1),
			cleanupTestTTL: make(chan time.Time, 1),
		},
	}
	api.cleanupTiming = &playCleanupTiming{
		wait: cleanupTestWait, transaction: time.Hour, backoff: cleanupTestBackoff, tombstone: cleanupTestTTL,
		newTimer: func(delay time.Duration) (<-chan time.Time, func()) { return fixture.timers[delay], func() {} },
	}
	requester.override = func(req *sip.Request) (sip.ClientTransaction, error) {
		tx := &fakeClientTx{responses: make(chan *sip.Response, 1), done: make(chan struct{})}
		fixture.requests <- cleanupTestTransaction{req, tx}
		return tx, nil
	}
	t.Cleanup(api.stopCleanupWorkers)
	return fixture
}

func cleanupReceive[T any](t *testing.T, source <-chan T) T {
	t.Helper()
	select {
	case value := <-source:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup event did not arrive")
		var zero T
		return zero
	}
}

func (f *cleanupFixture) stop() <-chan error {
	result := make(chan error, 1)
	go func() {
		result <- f.api.StopPlay(&StopPlayInput{DeviceID: f.stream.DeviceID, ChannelID: f.stream.ChannelID})
	}()
	return result
}

func TestStopPlayPendingLateConfirmation(t *testing.T) {
	for _, tc := range []struct {
		status              int
		transactionSurvives bool
	}{{200, true}, {481, true}, {200, false}, {481, false}} {
		t.Run(fmt.Sprintf("status_%d/live_tx_%t", tc.status, tc.transactionSurvives), func(t *testing.T) {
			f := newCleanupFixture(t)
			s := f.stream
			other := &Streams{DeviceID: s.DeviceID, ChannelID: "other", SessionID: "receiver-B", CallID: "other"}
			f.api.streams.storeStream(playStreamKey(other.DeviceID, other.ChannelID), other)
			result := f.stop()
			first := cleanupReceive(t, f.requests)
			require.Equal(t, []string{"receiver-A"}, f.media.stopped, "RTP receiver must stop before sending BYE")
			require.False(t, s.isPlaying())
			require.True(t, other.isPlaying())
			f.timers[cleanupTestWait] <- time.Now()
			var status *CleanupStatus
			require.ErrorAs(t, cleanupReceive(t, result), &status)
			require.Equal(t, &CleanupStatus{State: "cleanup_pending", MediaStopped: true, Retryable: true}, status)
			observer := &Server{store: f.api.store, gb: f.api, db: &fakeServerRepo{}}
			devices := observer.ListDevices()
			require.Equal(t, true, devices[0]["is_online"])
			channel := devices[0]["channels"].([]map[string]interface{})[0]
			require.Equal(t, false, channel["is_playing"])
			require.Equal(t, false, channel["media_active"])
			require.Equal(t, true, channel["cleanup_pending"])
			require.Equal(t, false, channel["dialog_closed"])
			require.ErrorAs(t, cleanupReceive(t, f.stop()), &status)
			_, err := f.api.Play(&PlayInput{DeviceID: s.DeviceID, ChannelID: s.ChannelID})
			require.ErrorAs(t, err, &status)
			require.Equal(t, "cleanup_pending", status.State)

			done := s.stopDone
			answer := sip.NewResponseFromRequest(first.request, tc.status, "test final", nil)
			wrong := sip.NewResponseFromRequest(first.request, tc.status, "test wrong", nil)
			wrong.To().Params.Add("tag", "incorrect")
			require.False(t, f.api.handleLatePlayByeResponse(wrong))
			if tc.transactionSurvives {
				first.tx.responses <- answer
			} else {
				close(first.tx.done)
				f.timers[cleanupTestBackoff] <- time.Now()
				retry := cleanupReceive(t, f.requests)
				require.Equal(t, first.request.CSeq().SeqNo+1, retry.request.CSeq().SeqNo)
				require.NotEqual(t, byeReplyKey(first.request).branch, byeReplyKey(retry.request).branch)
				require.True(t, f.api.handleLatePlayByeResponse(answer))
			}
			cleanupReceive(t, done)
			require.Equal(t, "stopped", s.Lifecycle().State)
			require.True(t, s.dialogClosed.Load())
			require.Equal(t, []string{"receiver-A"}, f.media.stopped)
			require.True(t, other.isPlaying())

			key := playStreamKey(s.DeviceID, s.ChannelID)
			replacement := &Streams{DeviceID: s.DeviceID, ChannelID: s.ChannelID, SessionID: "receiver-new", CallID: "new-generation"}
			f.api.streams.storeStream(key, replacement)
			require.False(t, f.api.handleLatePlayByeResponse(answer))
			// A cleanup that raced with a replacement must also be a no-op.
			require.NoError(t, f.api.finishPlay(key, s))
			current, ok := f.api.streams.loadStream(key)
			require.True(t, ok)
			require.Same(t, replacement, current)
			require.Equal(t, []string{"receiver-A"}, f.media.stopped)
		})
	}
}

func TestStopPlayRetryExhaustionAndTombstoneExpiry(t *testing.T) {
	f := newCleanupFixture(t)
	result := f.stop()
	first := cleanupReceive(t, f.requests)
	// A fake Timer F expires the SIP transaction, without real sleeps.
	close(first.tx.done)
	require.Error(t, cleanupReceive(t, result))
	done := f.stream.stopDone
	f.timers[cleanupTestBackoff] <- time.Now()
	retry := cleanupReceive(t, f.requests)
	retry.tx.responses <- sip.NewResponseFromRequest(retry.request, 408, "Request Timeout", nil)
	require.Eventually(t, func() bool { return f.stream.Lifecycle().State == "cleanup_failed" }, time.Second, time.Millisecond)
	var status *CleanupStatus
	require.ErrorAs(t, cleanupReceive(t, f.stop()), &status)
	require.Equal(t, &CleanupStatus{State: "cleanup_failed", MediaStopped: true}, status)
	f.timers[cleanupTestTTL] <- time.Now()
	cleanupReceive(t, done)
	_, present := f.api.streams.loadStream(playStreamKey(f.stream.DeviceID, f.stream.ChannelID))
	require.False(t, present)
	require.Empty(t, f.requests)
	require.Equal(t, []string{"receiver-A"}, f.media.stopped)
}

func TestStopPlayServiceShutdownCancelsPendingRecovery(t *testing.T) {
	f := newCleanupFixture(t)
	result := f.stop()
	cleanupReceive(t, f.requests)
	done := f.stream.stopDone
	f.api.stopCleanupWorkers()
	cleanupReceive(t, done)
	require.Error(t, cleanupReceive(t, result))
	require.False(t, f.stream.dialogClosed.Load())
	require.Equal(t, []string{"receiver-A"}, f.media.stopped)
	require.Empty(t, f.requests)
}

func TestLateByeWhileReplacementInviteIsInFlight(t *testing.T) {
	f := newCleanupFixture(t)
	result := f.stop()
	first := cleanupReceive(t, f.requests)
	response := sip.NewResponseFromRequest(first.request, 200, "OK", nil)
	first.tx.responses <- response
	require.NoError(t, cleanupReceive(t, result))
	cleanupReceive(t, f.stream.stopDone)

	newPlay := make(chan error, 1)
	go func() {
		_, err := f.api.Play(&PlayInput{DeviceID: f.stream.DeviceID, ChannelID: f.stream.ChannelID})
		newPlay <- err
	}()
	invite := cleanupReceive(t, f.requests)
	require.Equal(t, sip.INVITE, invite.request.Method)
	require.False(t, f.api.handleLatePlayByeResponse(response), "old response arrived while the new INVITE was in progress")
	inviteResponse := sip.NewResponseFromRequest(invite.request, 200, "OK", nil)
	inviteResponse.AppendHeader(sip.NewHeader("Contact", "<sip:device@127.0.0.1:5060>"))
	invite.tx.responses <- inviteResponse
	require.NoError(t, cleanupReceive(t, newPlay))

	key := playStreamKey(f.stream.DeviceID, f.stream.ChannelID)
	current, present := f.api.streams.loadStream(key)
	require.True(t, present)
	require.NotEqual(t, f.stream.CallID, current.CallID)
	require.True(t, current.isPlaying())
	require.False(t, f.api.handleLatePlayByeResponse(response))
	require.Equal(t, []string{"receiver-A"}, f.media.stopped)
}

func TestFailedReceiverRemainsRetryableAfterTombstoneExpiry(t *testing.T) {
	f := newCleanupFixture(t)
	f.media.stopRTPErr = fmt.Errorf("media engine unavailable")
	result := f.stop()
	first := cleanupReceive(t, f.requests)
	close(first.tx.done)
	require.Error(t, cleanupReceive(t, result))
	done := f.stream.stopDone
	f.timers[cleanupTestBackoff] <- time.Now()
	retry := cleanupReceive(t, f.requests)
	retry.tx.responses <- sip.NewResponseFromRequest(retry.request, 408, "Request Timeout", nil)
	require.Eventually(t, func() bool { return f.stream.Lifecycle().State == "cleanup_failed" }, time.Second, time.Millisecond)
	f.timers[cleanupTestTTL] <- time.Now()
	cleanupReceive(t, done)
	key := playStreamKey(f.stream.DeviceID, f.stream.ChannelID)
	current, ok := f.api.streams.loadStream(key)
	require.True(t, ok)
	require.Equal(t, "receiver-A", current.SessionID)
	f.media.stopRTPErr = nil
	require.Error(t, cleanupReceive(t, f.stop()), "SIP dialog remains unconfirmed")
	require.True(t, f.stream.mediaStopped.Load())
	_, ok = f.api.streams.loadStream(key)
	require.False(t, ok)
}
