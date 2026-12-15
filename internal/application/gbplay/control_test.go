package gbplay

import (
	"context"
	"testing"
	"time"
)

type controlProbe struct {
	ControlPort
	called bool
}

func (p *controlProbe) Playback(t Target, _, _ time.Time) (string, error) {
	p.called = true
	return t.StreamID, nil
}

func TestControlsBorrowCurrentGeneration(t *testing.T) {
	var p *controlProbe
	c := Controls{Ready: func() bool { return p != nil }, Borrow: func(fn func(ControlPort) error) error {
		if p == nil {
			return ErrUnavailable
		}
		return fn(p)
	}}
	ctx := context.Background()
	target := Target{DeviceID: "dev", ChannelID: "ch"}
	if c.Available() || c.Stop(ctx, target) != ErrUnavailable {
		t.Fatal("missing SIP generation")
	}
	for _, id := range []string{"", "custom"} {
		p = &controlProbe{}
		target.StreamID = id
		want := id
		if want == "" {
			want = "dev:ch_pb"
		}
		got, err := c.Playback(ctx, target, time.Time{}, time.Time{})
		if err != nil || !p.called || got.StreamID != want || got.SSRC != want {
			t.Fatalf("playback: %+v %v", got, err)
		}
	}
	if c.Speed(ctx, target, 3) != ErrSpeed {
		t.Fatal("invalid speed reached signaling")
	}
	canceled, cancel := context.WithCancel(ctx)
	c.Borrow = func(fn func(ControlPort) error) error { cancel(); return fn(p) }
	p.called = false
	if _, err := c.Playback(canceled, target, time.Time{}, time.Time{}); err != context.Canceled || p.called {
		t.Fatal("dispatched canceled request")
	}
}
