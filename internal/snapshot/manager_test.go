package snapshot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestManagerCoalescingCancellationAndLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(1)
		var calls atomic.Int32
		release := make(chan struct{})
		capture := func(ctx context.Context) ([]byte, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return []byte("jpeg"), nil
			}
		}
		result := make(chan error, 3)
		request := func(ctx context.Context, key string) { _, err := m.Get(ctx, key, time.Second, capture); result <- err }
		ctx, cancel := context.WithCancel(t.Context())
		go request(ctx, "a")
		synctest.Wait()
		go request(t.Context(), "a")
		go request(t.Context(), "b")
		synctest.Wait()
		cancel()
		synctest.Wait()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if calls.Load() != 1 {
			t.Fatal("concurrency limit not enforced")
		}
		close(release)
		for range 2 {
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
		if calls.Load() != 2 {
			t.Fatal("duplicate captures")
		}
	})
}

func TestManagerCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(2)
		calls := 0
		capture := func(ctx context.Context) ([]byte, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("offline")
			}
			return []byte("jpeg"), nil
		}
		_, err := m.Get(t.Context(), "a", time.Second, capture)
		if err == nil {
			t.Fatal("lost capture error")
		}
		for range 2 {
			data, err := m.Get(t.Context(), "a", time.Second, capture)
			if err != nil || string(data) != "jpeg" {
				t.Fatal("invalid snapshot", err)
			}
		}
		if calls != 2 {
			t.Fatal("cache miss")
		}
		time.Sleep(time.Second)
		_, _ = m.Get(t.Context(), "a", time.Second, capture)
		_, _ = m.Get(t.Context(), "a", 0, capture)
		if calls != 4 {
			t.Fatal("reused expired image or ignored zero ttl")
		}
	})
}
