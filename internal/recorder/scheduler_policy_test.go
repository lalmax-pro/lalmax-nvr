package recorder

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

type schedulerLiveEngine struct {
	*stubTaskEngine
	upstreamStops atomic.Int32
}

func (e *schedulerLiveEngine) StopPull(context.Context, string) error {
	e.upstreamStops.Add(1)
	return nil
}

func (e *schedulerLiveEngine) KickSession(context.Context, string) error {
	e.upstreamStops.Add(1)
	return nil
}

func (e *schedulerLiveEngine) StopRTPReceive(context.Context, string) error {
	e.upstreamStops.Add(1)
	return nil
}

func TestSchedulerRepeatedReconcileKeepsOneWriterAndLeavesPublisherAlone(t *testing.T) {
	ctx := context.Background()
	engine := &schedulerLiveEngine{stubTaskEngine: &stubTaskEngine{
		info: &media.StreamInfo{StreamID: "live", VideoCodec: "h264", Active: true},
	}}
	repo := &covStateRepo{desired: map[string]bool{"live": true, "group": true}}
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	starts := 0
	tasks.SetLifecycleHooks(func(string, model.Recorder) { starts++ }, nil)
	s := NewRecordingScheduler(repo)
	s.SetTasks(tasks)
	s.SetAliveStreams(func(context.Context) ([]string, error) {
		return []string{"live", "group", "live"}, nil
	})
	groupWrites := false
	s.SetWriteSwitch(func(id string, want bool) bool {
		if id != "group" {
			return false
		}
		groupWrites = want
		return true
	})

	for i := 0; i < 3; i++ {
		require.False(t, s.check(ctx))
		require.True(t, groupWrites)
		require.ElementsMatch(t, []string{"live"}, tasks.RunningIDs())
	}
	require.Equal(t, 1, starts)

	repo.desired = nil
	require.False(t, s.check(ctx))
	require.False(t, groupWrites)
	require.Empty(t, tasks.RunningIDs())
	require.Zero(t, engine.upstreamStops.Load())
}

func TestSchedulerPlanReadErrorDoesNotBecomePlanOff(t *testing.T) {
	ctx := context.Background()
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "live", VideoCodec: "h264", Active: true}}
	repo := &covStateRepo{desired: map[string]bool{"live": true}}
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	s := NewRecordingScheduler(repo)
	s.SetTasks(tasks)
	s.SetAliveStreams(func(context.Context) ([]string, error) { return []string{"live"}, nil })
	s.check(ctx)
	old := tasks.Recorder("live")
	require.NotNil(t, old)
	switches := 0
	s.SetWriteSwitch(func(string, bool) bool { switches++; return false })

	repo.err = errors.New("plan repository unavailable")
	s.check(ctx)
	require.Same(t, old, tasks.Recorder("live"))
	require.Zero(t, switches)

	repo.err, repo.desired = nil, map[string]bool{}
	s.check(ctx)
	require.False(t, tasks.Running("live"))
	require.Equal(t, 1, switches)
}
