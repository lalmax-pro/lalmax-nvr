package event

import (
	"sync"
	"testing"
	"time"
)

func TestBoundedOneChannelOnTwoTopics(t *testing.T) {
	bus := NewEventBus(2)
	ch := make(chan Event, 2)
	if err := bus.Subscribe("a", ch, cap(ch)); err != nil {
		t.Fatal(err)
	}
	if err := bus.Subscribe("b", ch, cap(ch)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, topic := range []string{"a", "b"} {
		wg.Go(func() {
			for i := 0; i < 50; i++ {
				bus.Publish(t.Context(), topic, i)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a full caller-owned queue stalled publishing")
	}
	if got := bus.Dropped(); got != 98 {
		t.Fatalf("expected 98 dropped deliveries, got %d", got)
	}
}
