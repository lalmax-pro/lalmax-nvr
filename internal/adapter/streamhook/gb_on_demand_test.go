package streamhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	lalmaxserver "github.com/q191201771/lalmax/server"
	"github.com/stretchr/testify/require"
)

const (
	testGBDeviceID  = "32010000001327000001"
	testGBChannelID = "34020000001320000001"
)

func missingGBWHEPHook(app, schema, stream string) lalmaxserver.HookEvent {
	body, _ := json.Marshal(map[string]string{
		"app": app, "schema": schema, "stream": stream,
	})
	return lalmaxserver.HookEvent{Event: lalmaxserver.HookEventStreamNotFound, Payload: body}
}

func awaitGBWHEPStart(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case stream := <-started:
		return stream
	case <-time.After(2 * time.Second):
		t.Fatal("GB28181 on-demand start not requested")
		return ""
	}
}

func TestGBWHEPOnDemandEnabledValidationAndDedupe(t *testing.T) {
	stream := testGBDeviceID + ":" + testGBChannelID
	started := make(chan string, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	var accepted atomic.Int32
	h := newTestGBWHEPOnDemandHook(
		func(dev, ch string) bool {
			accepted.Add(1)
			return dev == testGBDeviceID && ch == testGBChannelID
		},
		func(dev, ch, streamID string) error {
			calls.Add(1)
			started <- streamID
			<-release
			return nil
		},
	)
	ev := missingGBWHEPHook("live", "whep", stream)
	if err := h.OnHookEvent(ev); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("disabled hook launched SIP INVITE")
	}

	h.SetEnabled(true)
	for _, ignored := range []lalmaxserver.HookEvent{
		missingGBWHEPHook("live", "srt", stream),
		missingGBWHEPHook("other", "whep", stream),
		missingGBWHEPHook("live", "whep", "stream102"),
		missingGBWHEPHook("live", "whep", testGBDeviceID+":invalid"),
	} {
		if err := h.OnHookEvent(ignored); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 || accepted.Load() != 0 {
		t.Fatal("unexpected SIP INVITE for unapproved protocol or unregistered stream")
	}

	if err := h.OnHookEvent(ev); err != nil {
		t.Fatal(err)
	}
	if got := awaitGBWHEPStart(t, started); got != stream {
		t.Fatalf("stream=%s", got)
	}
	if err := h.OnHookEvent(ev); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("duplicate INVITE: %d", got)
	}
	close(release)
	// A repeat after start is throttled even if the first INVITE returned.
	if err := h.OnHookEvent(ev); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cooldown bypass: %d", got)
	}
}

func TestGBWHEPOnDemandBadEventAndUnknownChannel(t *testing.T) {
	h := newTestGBWHEPOnDemandHook(
		func(string, string) bool { return false },
		func(string, string, string) error { t.Error("called start on unknown channel"); return nil },
	)
	h.SetEnabled(true)
	bad := lalmaxserver.HookEvent{Event: lalmaxserver.HookEventStreamNotFound, Payload: []byte("{")}
	if err := h.OnHookEvent(bad); err == nil {
		t.Fatal("malformed event accepted")
	}
	ev := missingGBWHEPHook("live", "whep", testGBDeviceID+":"+testGBChannelID)
	if err := h.OnHookEvent(ev); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := gbplay.ParseChannelID(testGBDeviceID + ":" + testGBChannelID); !ok {
		t.Fatal("GB28181 20-digit IDs not recognized")
	}
	if _, _, ok := gbplay.ParseChannelID(testGBDeviceID + ":" + testGBChannelID + ":extra"); ok {
		t.Fatal("extra colon suffix accepted")
	}
}

func TestGBWHEPOnDemandConcurrencyLimit(t *testing.T) {
	started := make(chan string, 8)
	release := make(chan struct{})
	h := newTestGBWHEPOnDemandHook(
		func(string, string) bool { return true },
		func(_, _, streamID string) error { started <- streamID; <-release; return nil },
	)
	h.SetEnabled(true)
	for i := 1; i <= gbWHEPOnDemandMaxConcurrent; i++ {
		id := fmt.Sprintf("%020d", i)
		ev := missingGBWHEPHook("live", "whep", id+":"+testGBChannelID)
		if err := h.OnHookEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < gbWHEPOnDemandMaxConcurrent; i++ {
		awaitGBWHEPStart(t, started)
	}
	extra := missingGBWHEPHook("live", "whep", fmt.Sprintf("%020d", 100)+":"+testGBChannelID)
	if err := h.OnHookEvent(extra); err != nil {
		t.Fatal(err)
	}
	select {
	case unexpected := <-started:
		t.Fatalf("exceeded concurrency ceiling: %s", unexpected)
	default:
	}
	close(release)
}

// RTSP DESCRIBE and RTMP play must wake only known channels, and requests
// arriving through different protocols must share one INVITE/cooldown.
func TestGBOnDemandRTSPRTMPPlaybackAndCrossProtocolDedupe(t *testing.T) {
	stream := testGBDeviceID + ":" + testGBChannelID
	started := make(chan string, 4)
	release := make(chan struct{})
	var calls atomic.Int32
	h := newTestGBWHEPOnDemandHook(
		func(dev, ch string) bool { return dev == testGBDeviceID && ch == testGBChannelID },
		func(_, _, streamID string) error {
			calls.Add(1)
			started <- streamID
			<-release
			return nil
		},
	)
	h.SetEnabled(true)
	for _, schema := range []string{"rtsp", "rtmp", "whep"} {
		if err := h.OnHookEvent(missingGBWHEPHook("live", schema, stream)); err != nil {
			t.Fatal(err)
		}
	}
	if got := awaitGBWHEPStart(t, started); got != stream {
		t.Fatalf("start stream=%s", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cross-protocol duplicate INVITE: %d", got)
	}
	close(release)
	// A new channel can still be started by native RTMP even with the same hook.
	another := testGBDeviceID + ":" + "34020000001320000002"
	otherStarted := make(chan string, 1)
	h2 := newTestGBWHEPOnDemandHook(func(string, string) bool { return true }, func(_, _, streamID string) error { otherStarted <- streamID; return nil })
	h2.SetEnabled(true)
	if err := h2.OnHookEvent(missingGBWHEPHook("live", "rtmp", another)); err != nil {
		t.Fatal(err)
	}
	if got := awaitGBWHEPStart(t, otherStarted); got != another {
		t.Fatalf("rtmp start=%s", got)
	}
}

func TestGBOnDemandNativePlaybackRejectsInvalidRequests(t *testing.T) {
	var calls atomic.Int32
	h := newTestGBWHEPOnDemandHook(func(string, string) bool { return true },
		func(string, string, string) error { calls.Add(1); return nil })
	h.SetEnabled(true)
	stream := testGBDeviceID + ":" + testGBChannelID
	for _, event := range []lalmaxserver.HookEvent{
		missingGBWHEPHook("other", "rtsp", stream),
		missingGBWHEPHook("live", "rtsp", "unknown"),
		missingGBWHEPHook("live", "rtmp", testGBDeviceID+":not-a-gb-channel"),
		missingGBWHEPHook("live", "publish", stream),
	} {
		if err := h.OnHookEvent(event); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unknown or publish requests woke GB28181 channel")
	}
}

func newTestGBWHEPOnDemandHook(eligible func(string, string) bool, start func(string, string, string) error) *GBOnDemand {
	return NewGBOnDemand(func(_ context.Context, stream string) (gbplay.Target, error) {
		dev, ch, ok := gbplay.ParseChannelID(stream)
		if !ok || !eligible(dev, ch) {
			return gbplay.Target{}, nil
		}
		return gbplay.Target{DeviceID: dev, ChannelID: ch, StreamID: stream}, nil
	}, func(target gbplay.Target) error {
		return start(target.DeviceID, target.ChannelID, target.StreamID)
	})
}

func whepEvent(stream string) lalmaxserver.HookEvent {
	return missingGBWHEPHook("live", "whep", stream)
}

// TestGBWHEPHookDeduplicatesAndCoolsDown covers the in-flight guard, the
// per-stream cooldown and the INVITE failure warning.
func TestGBWHEPHookDeduplicatesAndCoolsDown(t *testing.T) {
	stream := testGBDeviceID + ":" + testGBChannelID
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	hook := newTestGBWHEPOnDemandHook(
		func(string, string) bool { return true },
		func(string, string, string) error {
			entered <- struct{}{}
			<-release
			return nil
		},
	)
	hook.SetEnabled(true)

	require.NoError(t, hook.OnHookEvent(whepEvent(stream)))
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("on-demand INVITE never started")
	}

	// A second request while the first INVITE is in flight is ignored.
	require.NoError(t, hook.OnHookEvent(whepEvent(stream)))

	close(release)
	require.Eventually(t, func() bool {
		hook.mu.Lock()
		defer hook.mu.Unlock()
		return len(hook.inFlight) == 0
	}, 10*time.Second, 5*time.Millisecond)

	// The cooldown window keeps the same stream from being invited again.
	require.NoError(t, hook.OnHookEvent(whepEvent(stream)))

	// A failing INVITE is logged, not returned.
	failing := newTestGBWHEPOnDemandHook(
		func(string, string) bool { return true },
		func(string, string, string) error { return errors.New("invite failed") },
	)
	failing.SetEnabled(true)
	require.NoError(t, failing.OnHookEvent(whepEvent(
		testGBDeviceID+":34020000001320000002")))
	require.Eventually(t, func() bool {
		failing.mu.Lock()
		defer failing.mu.Unlock()
		return len(failing.inFlight) == 0
	}, 10*time.Second, 5*time.Millisecond)
}

// TestGBWHEPHookPrunesRecentEntries covers the recent-entry garbage
// collection branch once the map grows beyond its soft limit.
func TestGBWHEPHookPrunesRecentEntries(t *testing.T) {
	hook := newTestGBWHEPOnDemandHook(
		func(string, string) bool { return true },
		func(string, string, string) error { return nil },
	)
	hook.SetEnabled(true)

	stale := time.Now().Add(-10 * time.Minute)
	hook.mu.Lock()
	for i := 0; i < 600; i++ {
		hook.recent[fmt.Sprintf("stale-%d", i)] = stale
	}
	hook.mu.Unlock()

	stream := testGBDeviceID + ":" + testGBChannelID
	require.NoError(t, hook.OnHookEvent(whepEvent(stream)))
	require.Eventually(t, func() bool {
		hook.mu.Lock()
		defer hook.mu.Unlock()
		return len(hook.recent) == 1
	}, 10*time.Second, 5*time.Millisecond)
}

// TestGBWHEPHookIgnoresUnrelatedEvents covers the early returns of the
// on-demand hook for unrelated hook payloads.
func TestGBWHEPHookIgnoresUnrelatedEvents(t *testing.T) {
	called := false
	hook := newTestGBWHEPOnDemandHook(
		func(string, string) bool { called = true; return true },
		func(string, string, string) error { called = true; return nil },
	)
	hook.SetEnabled(true)
	// Not a WHEP schema.
	require.NoError(t, hook.OnHookEvent(lalmaxserver.HookEvent{
		Event:   lalmaxserver.HookEventStreamNotFound,
		Payload: []byte(`{"app":"live","stream":"a:b","schema":"hls"}`),
	}))
	// Not the live app.
	require.NoError(t, hook.OnHookEvent(lalmaxserver.HookEvent{
		Event:   lalmaxserver.HookEventStreamNotFound,
		Payload: []byte(`{"app":"vod","stream":"a:b","schema":"whep"}`),
	}))
	require.False(t, called)
}
