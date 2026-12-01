package recorder

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type drainingRecorder struct {
	mockRecorder
	entered chan struct{}
	release chan struct{}
	err     error
}

func (r *drainingRecorder) Stop() error {
	close(r.entered)
	<-r.release
	return r.err
}

func TestTaskDrainWaitsForDetachedRecorder(t *testing.T) {
	want := errors.New("could not commit final recording")
	recorder := &drainingRecorder{entered: make(chan struct{}), release: make(chan struct{}), err: want}
	var release sync.Once
	unblock := func() { release.Do(func() { close(recorder.release) }) }
	defer unblock()
	manager := NewTaskManager(nil, nil, nil, nil, nil, time.Second)
	manager.tasks["stream"] = recorder
	stopped := make(chan error, 1)
	go func() { stopped <- manager.Stop(context.Background(), "stream", ReasonStreamDown) }()
	<-recorder.entered
	drained := make(chan error, 1)
	go func() { drained <- manager.Drain() }()
	require.Eventually(t, func() bool {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		return manager.draining
	}, time.Second, time.Millisecond)
	select {
	case <-drained:
		t.Fatal("recording manager drained before the detached recorder finalized")
	default:
	}
	unblock()
	require.ErrorIs(t, <-stopped, want)
	require.ErrorIs(t, <-drained, want)
}
