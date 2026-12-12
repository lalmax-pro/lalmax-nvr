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
	s.SetWriteSwitch(func(_ context.Context, id string, want bool) (bool, bool) {
		if id != "group" {
			return false, false
		}
		groupWrites = want
		return true, false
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
	s.SetWriteSwitch(func(context.Context, string, bool) (bool, bool) { switches++; return false, false })

	repo.err = errors.New("plan repository unavailable")
	s.check(ctx)
	require.Same(t, old, tasks.Recorder("live"))
	require.Zero(t, switches)

	repo.err, repo.desired = nil, map[string]bool{}
	s.check(ctx)
	require.False(t, tasks.Running("live"))
	require.Equal(t, 1, switches)
}

func TestSchedulerReplacesTaskWithLatestStreamOwner(t *testing.T) {
	ctx := context.Background()
	const id = "alias-stream"
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: id, VideoCodec: "h264", Active: true}}
	s := NewRecordingScheduler(&covStateRepo{desired: map[string]bool{id: true}})
	s.SetAliveStreams(func(context.Context) ([]string, error) { return []string{id}, nil })
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	s.SetTasks(tasks)
	owner := id
	tasks.SetOwnerFunc(func(string) StreamOwner { return StreamOwner{CameraID: owner} })
	require.False(t, s.check(ctx))
	first := tasks.Recorder(id).(*H264Recorder)
	require.Equal(t, id, first.cfg.CameraID)

	for _, target := range []string{"camera", "latest-camera", id} {
		owner = target
		require.False(t, s.check(ctx))
		rec := tasks.Recorder(id).(*H264Recorder)
		require.Equal(t, target, rec.cfg.CameraID)
		require.NotSame(t, first, rec)
		select {
		case <-first.done:
		default:
			t.Fatal("replacement started before previous task finished")
		}
		require.False(t, s.check(ctx))
		require.Same(t, rec, tasks.Recorder(id), "unchanged owner must not restart the task")
		first = rec
	}
}

func TestSchedulerRetriesPendingWriterHandoff(t *testing.T) {
	ctx := context.Background()
	const id = "planned"
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: id, VideoCodec: "h264", Active: true}}
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	s := NewRecordingScheduler(&covStateRepo{desired: map[string]bool{id: true}})
	s.SetTasks(tasks)
	s.SetAliveStreams(func(context.Context) ([]string, error) { return []string{id}, nil })
	pending := true
	s.SetWriteSwitch(func(_ context.Context, streamID string, want bool) (bool, bool) {
		require.Equal(t, id, streamID)
		require.True(t, want)
		return true, pending
	})
	require.True(t, s.check(ctx))
	require.False(t, tasks.HasWriter(id))
	pending = false
	require.False(t, s.check(ctx))
	require.False(t, tasks.HasWriter(id))
}

func TestIssue259SchedulerOwnerABA(t *testing.T) {
	ctx := context.Background()
	const id = "aba-stream"
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: id, VideoCodec: "h265", Active: true}}
	s := NewRecordingScheduler(&covStateRepo{desired: map[string]bool{id: true}})
	s.SetAliveStreams(func(context.Context) ([]string, error) { return []string{id}, nil })
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	s.SetTasks(tasks)
	revision := "before"
	tasks.SetOwnerFunc(func(string) StreamOwner { return StreamOwner{CameraID: "C", BindingRevision: revision} })
	require.False(t, s.check(ctx))
	first := tasks.Recorder(id)
	require.NotNil(t, first)
	revision = "after"
	require.False(t, s.check(ctx))
	current := tasks.Recorder(id)
	require.NotNil(t, current)
	require.NotSame(t, first, current)
	require.False(t, s.check(ctx))
	require.Same(t, current, tasks.Recorder(id))
}

func TestIssue259SchedulerStaleScan(t *testing.T) {
	ctx := context.Background()
	const id = "same-stream"
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: id, VideoCodec: "h264", Active: true}}
	s := NewRecordingScheduler(&covStateRepo{desired: map[string]bool{id: true}})
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	s.SetTasks(tasks)
	require.NoError(t, tasks.Ensure(ctx, id))
	var replacement model.Recorder
	s.SetAliveStreams(func(context.Context) ([]string, error) {
		require.NoError(t, tasks.Stop(ctx, id, ReasonStreamDown))
		require.NoError(t, tasks.Ensure(ctx, id))
		replacement = tasks.Recorder(id)
		return nil, nil // stale snapshot captured before reconnect
	})
	s.check(ctx)
	require.NotNil(t, replacement)
	require.NotNil(t, tasks.Recorder(id), "stale scan must not tear down the successor")
	require.Same(t, replacement, tasks.Recorder(id))
	s.SetAliveStreams(func(context.Context) ([]string, error) { return nil, nil })
	s.check(ctx)
	require.Nil(t, tasks.Recorder(id), "fresh scan must still stop a departed stream")
}
