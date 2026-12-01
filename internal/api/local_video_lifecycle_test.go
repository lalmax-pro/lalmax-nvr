package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func blockLocalVideoWorker(t *testing.T, h *Handler, streamID string) (<-chan struct{}, func()) {
	t.Helper()
	canceled, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	t.Cleanup(finish)
	require.NoError(t, h.localVideos.start(streamID, func(ctx context.Context) {
		<-ctx.Done()
		close(canceled)
		<-release
	}))
	return canceled, finish
}

func TestDrainLocalVideoPlayersCancelsAndWaitsForDetachedPublishers(t *testing.T) {
	h := &Handler{}
	detachedCanceled, finishDetached := blockLocalVideoWorker(t, h, "detached")
	activeCanceled, finishActive := blockLocalVideoWorker(t, h, "active")

	streamStopped := make(chan struct{})
	go func() {
		h.stopLocalVideo("detached")
		close(streamStopped)
	}()
	select {
	case <-detachedCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("per-stream stop did not cancel its publisher")
	}
	select {
	case <-activeCanceled:
		t.Fatal("per-stream stop canceled a different publisher")
	default:
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- h.DrainLocalVideoPlayers(ctx) }()
	select {
	case <-activeCanceled:
	case <-ctx.Done():
		t.Fatal("drain did not cancel the active publisher")
	}
	require.ErrorIs(t, h.startLocalVideo(storage.CreatedStream{StreamID: "new"}), errLocalVideoDraining)
	response := httptest.NewRecorder()
	h.handleCreateLocalVideo(response, httptest.NewRequest(http.MethodPost, "/api/streams/local-video", nil))
	require.Equal(t, http.StatusServiceUnavailable, response.Code)

	finishActive()
	select {
	case err := <-drained:
		t.Fatalf("drain returned before detached publisher exited: %v", err)
	case <-streamStopped:
		t.Fatal("per-stream stop returned before its publisher exited")
	default:
	}
	finishDetached()
	select {
	case err := <-drained:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("drain did not finish after the publishers exited")
	}
	select {
	case <-streamStopped:
	case <-ctx.Done():
		t.Fatal("per-stream stop did not finish after the publisher exited")
	}
}

func TestDrainLocalVideoPlayersTimeoutKeepsReplacedPublisherTracked(t *testing.T) {
	h := &Handler{}
	oldCanceled, finishOld := blockLocalVideoWorker(t, h, "shared")
	newCanceled, finishNew := blockLocalVideoWorker(t, h, "shared")
	select {
	case <-oldCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("replacing a publisher did not cancel its previous worker")
	}
	finishNew()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, h.DrainLocalVideoPlayers(ctx), context.DeadlineExceeded)
	select {
	case <-newCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("the drain did not cancel the replacement worker")
	}
	require.ErrorIs(t, h.localVideos.start("late", func(context.Context) {
		t.Error("a publisher started after the drain closed the gate")
	}), errLocalVideoDraining)

	finishOld()
	ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, h.DrainLocalVideoPlayers(ctx), "a second drain should wait for the timed-out publisher")
}
