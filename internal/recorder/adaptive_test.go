package recorder

import (
	"testing"
	"time"
)

func TestAdaptiveGateSparseThenActive(t *testing.T) {
	g := NewAdaptiveGate(30 * time.Second)
	now := time.Now()
	if !g.ShouldWrite(true, now) {
		t.Fatal("first IDR should write")
	}
	if g.ShouldWrite(true, now.Add(time.Second)) {
		t.Fatal("second IDR within interval should be skipped")
	}
	if g.ShouldWrite(false, now.Add(2*time.Second)) {
		t.Fatal("P-frame should be skipped while calm")
	}
	g.Trigger(time.Minute)
	if !g.ShouldWrite(false, time.Now()) {
		t.Fatal("P-frame should write while active")
	}
}

func TestAdaptiveGatePFrameSpike(t *testing.T) {
	g := NewAdaptiveGate(30 * time.Second)
	for i := 0; i < 10; i++ {
		g.ObservePFrame(100)
	}
	g.ObservePFrame(5000)
	if !g.ShouldWrite(false, time.Now()) {
		t.Fatal("spike should promote to active")
	}
}

func TestAdaptiveRTSPTransitionsUseWholeGOPs(t *testing.T) {
	g := NewAdaptiveGate(5 * time.Second)
	now := time.Now()
	full := false
	assertFrame := func(offset time.Duration, key, wantWrite, wantFull bool) {
		t.Helper()
		write, nextFull := g.selectRTSPFrame(key, full, now.Add(offset))
		if write != wantWrite || nextFull != wantFull {
			t.Fatalf("at %v key=%t got (%t, %t), want (%t, %t)", offset, key, write, nextFull, wantWrite, wantFull)
		}
		full = nextFull
	}
	assertFrame(0, true, true, false)
	assertFrame(time.Second, true, false, false)
	g.activeUntil = now.Add(4 * time.Second)
	assertFrame(2*time.Second, false, false, false) // Triggered, but awaiting random access.
	assertFrame(3*time.Second, true, true, true)
	assertFrame(4*time.Second, false, true, true) // Expired; finish the current GOP.
	assertFrame(5*time.Second, true, true, false)
	assertFrame(6*time.Second, false, false, false)
	assertFrame(7*time.Second, true, false, false)
	assertFrame(10*time.Second, true, true, false)
}
