package recorder

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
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

func TestIssue259DualPlanRebind(t *testing.T) {
	ctx := t.Context()
	db, err := storage.New(filepath.Join(t.TempDir(), "dual.db"))
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "C", "C", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "C", "A"))
	engine := &schedulerLiveEngine{stubTaskEngine: &stubTaskEngine{byID: map[string]*media.StreamInfo{}}}
	plan := func(id, mode string) {
		require.NoError(t, db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: id, Mode: mode, Enabled: true}))
	}
	for _, id := range []string{"A", "B"} {
		engine.byID[id] = &media.StreamInfo{StreamID: id, Active: true, VideoCodec: "h264"}
		plan(id, storage.RecordingModeContinuous)
	}
	tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Minute)
	defer tasks.StopAll()
	tasks.SetOwnerFunc(func(id string) StreamOwner {
		b, e := db.GetStreamBinding(ctx, id)
		require.NoError(t, e)
		if b == nil {
			return StreamOwner{CameraID: id}
		}
		return StreamOwner{CameraID: b.CameraID, BindingRevision: b.Revision}
	})
	s := NewRecordingScheduler(db)
	s.SetTasks(tasks)
	s.SetAliveStreams(func(context.Context) ([]string, error) { return []string{"A", "B"}, nil })
	event := true
	s.SetEventActive(func(id string) bool { return id == "B" && event })
	check := func(a, b string) (*H264Recorder, *H264Recorder) {
		t.Helper()
		require.False(t, s.check(ctx))
		require.ElementsMatch(t, []string{"A", "B"}, tasks.RunningIDs())
		ra, rb := tasks.Recorder("A").(*H264Recorder), tasks.Recorder("B").(*H264Recorder)
		require.Equal(t, a, ra.cfg.CameraID)
		require.Equal(t, b, rb.cfg.CameraID)
		return ra, rb
	}
	oldA, oldB := check("C", "B")
	// Viewers subscribe to the group, never to a replaceable disk task.
	store, e := storage.NewManager(t.TempDir())
	require.NoError(t, e)
	w := NewGroupWriter(store, nil, nil, nil, time.Hour)
	defer w.Close()
	g := &fakeGroup{}
	w.groups = singleGroup{name: "B", group: g}
	w.SetShouldWrite(func(string) bool { return false })
	w.AttachCamera(config.CameraConfig{ID: "B", Protocol: "rtsp", Encoding: "h264", Enabled: true})
	_, _, _, _, hub, _ := w.StreamInfo("B")
	require.NotNil(t, hub)
	frames := make(chan int64, 8)
	for _, id := range []string{"v1", "v2"} {
		require.NoError(t, hub.Subscribe(id, func(pts int64, _ [][]byte) { frames <- pts }))
		defer hub.Unsubscribe(id)
	}
	view := func(ms uint32, n int) {
		t.Helper()
		g.push(queueFrame(ms, true))
		for i := 0; i < n; i++ {
			select {
			case pts := <-frames:
				require.Equal(t, int64(ms), pts)
			case <-time.After(time.Second):
				t.Fatal("live frame missing")
			}
		}
	}
	seq, e := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, e)
	g.push(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: seq})
	view(0, 2)
	require.NoError(t, db.SetCameraStreamIfCurrent(ctx, "C", "B", "A"))
	a, b := check("A", "C")
	require.NotSame(t, oldA, a)
	require.NotSame(t, oldB, b)
	for _, old := range []*H264Recorder{oldA, oldB} {
		select {
		case <-old.done:
		default:
			t.Fatal("old generation still running")
		}
	}
	plan("B", storage.RecordingModeEvent)
	view(40, 2)
	hub.Unsubscribe("v1")
	_, during := check("A", "C")
	require.Same(t, b, during)
	event = false
	require.False(t, s.check(ctx))
	require.Equal(t, []string{"A"}, tasks.RunningIDs())
	require.Same(t, a, tasks.Recorder("A"))
	view(80, 1)
	require.Zero(t, engine.upstreamStops.Load())
}

func TestIssue259EventRebind(t *testing.T) {
	for _, next := range []StreamOwner{{CameraID: "B", BindingRevision: "2"}, {CameraID: "A", BindingRevision: "3"}} {
		t.Run(next.CameraID, func(t *testing.T) {
			engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "live", VideoCodec: "h264", Active: true}}
			tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
			t.Cleanup(tasks.StopAll)
			owner := StreamOwner{CameraID: "A", BindingRevision: "1"}
			tasks.SetOwnerFunc(func(string) StreamOwner { return owner })
			repo := &covStateRepo{}
			s := NewRecordingScheduler(repo)
			s.SetTasks(tasks)
			s.SetAliveStreams(func(context.Context) ([]string, error) { return []string{"live"}, nil })
			s.SetEventActive(func(string) bool { return owner.BindingRevision == "1" })
			s.SetWriteSwitch(func(context.Context, string, bool) (bool, bool) { owner = next; return false, false })
			retry := s.check(context.Background())
			require.Empty(t, tasks.RunningIDs())
			require.True(t, retry)
			repo.desired = map[string]bool{"live": true}
			s.check(context.Background())
			require.NotNil(t, tasks.Recorder("live"))
		})
	}
}

func TestIssue259PublisherRebind(t *testing.T) {
	for _, next := range []StreamOwner{{CameraID: "B", BindingRevision: "2"}, {CameraID: "A", BindingRevision: "3"}} {
		t.Run(next.CameraID, func(t *testing.T) {
			engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "live", VideoCodec: "h264", Active: true}}
			tasks := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
			t.Cleanup(tasks.StopAll)
			owner := StreamOwner{CameraID: "A", BindingRevision: "1"}
			tasks.SetOwnerFunc(func(string) StreamOwner { return owner })
			tasks.SetShouldRecord(func(string) bool { owner = next; return true })
			tasks.OnStreamUp(context.Background(), "live")
			require.Empty(t, tasks.RunningIDs())
			tasks.OnStreamUp(context.Background(), "live")
			require.NotNil(t, tasks.Recorder("live"))
		})
	}
}
