package recorder

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

type stubTaskEngine struct {
	info *media.StreamInfo
	byID map[string]*media.StreamInfo
}

func TestTaskManagerSourceTimePolicy(t *testing.T) {
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "bridge", VideoCodec: "h264", Active: true}}
	mgr := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	mgr.SetSourceTimePolicy(func(_ context.Context, id string) (bool, error) { return id == "bridge", nil })
	rec, err := mgr.newRecorder(context.Background(), "bridge")
	require.NoError(t, err)
	require.True(t, rec.(*H264Recorder).cfg.PreserveSourceTimestamps)
	want := errors.New("registry unavailable")
	mgr.SetSourceTimePolicy(func(context.Context, string) (bool, error) { return false, want })
	_, err = mgr.newRecorder(context.Background(), "bridge")
	require.ErrorIs(t, err, want)
}

func (s *stubTaskEngine) Start(context.Context) error { return nil }
func (s *stubTaskEngine) Shutdown(context.Context) error {
	return nil
}
func (s *stubTaskEngine) Ready(context.Context) error { return nil }
func (s *stubTaskEngine) StartPull(context.Context, media.StartPullRequest) (*media.StreamSession, error) {
	return nil, nil
}
func (s *stubTaskEngine) StopPull(context.Context, string) error { return nil }
func (s *stubTaskEngine) StartRTPReceive(context.Context, media.StartRTPReceiveRequest) (*media.StreamSession, error) {
	return nil, nil
}
func (s *stubTaskEngine) StopRTPReceive(context.Context, string) error { return nil }
func (s *stubTaskEngine) KickSession(context.Context, string) error    { return nil }
func (s *stubTaskEngine) GetStream(_ context.Context, streamID string) (*media.StreamInfo, error) {
	if s.byID != nil {
		if info, ok := s.byID[streamID]; ok {
			return info, nil
		}
		return nil, nil
	}
	if s.info != nil && s.info.StreamID == streamID {
		return s.info, nil
	}
	return nil, nil
}
func (s *stubTaskEngine) ListStreams(context.Context) ([]media.StreamInfo, error) {
	return nil, nil
}
func (s *stubTaskEngine) BuildPlayURL(context.Context, media.PlayURLRequest) (*media.PlayURL, error) {
	return nil, nil
}
func (s *stubTaskEngine) AddCustomizePubSession(context.Context, string) (media.CustomizePubSession, error) {
	return nil, nil
}
func (s *stubTaskEngine) DelCustomizePubSession(context.Context, media.CustomizePubSession) error {
	return nil
}
func (s *stubTaskEngine) SubscribeEvents(context.Context, media.EventFilter) (<-chan media.Event, error) {
	return nil, nil
}
func (s *stubTaskEngine) SubscribeRTMPEvents(context.Context) (<-chan media.RTMPEvent, error) {
	return nil, nil
}
func (s *stubTaskEngine) SubscribeSRTEvents(context.Context) (<-chan media.SRTEvent, error) {
	return nil, nil
}
func (s *stubTaskEngine) SubscribeWHIPEvents(context.Context) (<-chan media.WHIPEvent, error) {
	return nil, nil
}
func (s *stubTaskEngine) SubscribeFrames(context.Context, media.SubscribeFramesRequest) (media.FrameSubscription, error) {
	return &stubFrameSub{}, nil
}

type stubFrameSub struct{}

func (s *stubFrameSub) ID() string { return "nvr-record-test" }
func (s *stubFrameSub) Frames() <-chan media.MediaFrame {
	ch := make(chan media.MediaFrame)
	close(ch)
	return ch
}
func (s *stubFrameSub) Err() <-chan error { return nil }
func (s *stubFrameSub) Close() error      { return nil }

func TestTaskManager_EnsureStopAndObserver(t *testing.T) {
	t.Parallel()
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "obs", VideoCodec: "h264", Active: true}}
	mgr := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	mgr.SetOwnerFunc(func(streamID string) StreamOwner {
		return StreamOwner{CameraID: "cam-1", Name: "Cam", Encoding: "h264"}
	})
	want := false
	mgr.SetShouldRecord(func(string) bool { return want })

	ctx := context.Background()
	require.NoError(t, mgr.Ensure(ctx, "obs"))
	require.True(t, mgr.Running("obs"))
	require.Equal(t, 1, mgr.Count())
	require.NoError(t, mgr.Ensure(ctx, "obs"))
	require.Equal(t, 1, mgr.Count())

	require.NoError(t, mgr.Stop(ctx, "obs", ReasonPlanInactive))
	require.False(t, mgr.Running("obs"))
	require.Equal(t, 0, mgr.Count())

	mgr.OnStreamDown(ctx, "obs")
	require.False(t, mgr.Running("obs"))

	want = true
	mgr.OnStreamUp(ctx, "obs")
	require.True(t, mgr.Running("obs"))
	require.NotNil(t, mgr.Recorder("obs"))
	require.NotEqual(t, model.StatusError, mgr.Status()["obs"])

	mgr.OnDeviceRemoved(ctx, "cam-1", "obs")
	require.False(t, mgr.Running("obs"))
}

func TestTaskManager_RejectsUnknownCodec(t *testing.T) {
	t.Parallel()
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "jpeg", VideoCodec: "jpeg", Active: true}}
	mgr := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	err := mgr.Ensure(context.Background(), "jpeg")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not recordable")
}

func TestTaskManager_PlanOnlyAudioDefaultAndOwnerOverride(t *testing.T) {
	engine := &stubTaskEngine{info: &media.StreamInfo{StreamID: "push", VideoCodec: "h264", AudioCodec: "aac", Active: true}}
	mgr := NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	rec, err := mgr.newRecorder(context.Background(), "push")
	require.NoError(t, err)
	require.True(t, rec.(*H264Recorder).AudioEnabled(), "plan-only streams must preserve source audio")
	mgr.SetOwnerFunc(func(string) StreamOwner { return StreamOwner{CameraID: "camera", AudioEnabled: false} })
	rec, err = mgr.newRecorder(context.Background(), "push")
	require.NoError(t, err)
	require.False(t, rec.(*H264Recorder).AudioEnabled(), "an explicit camera audio choice must be preserved")
}

// Done is evaluated when a lifecycle operation reaches its interruptible wait.
// This lets the tests prove contention without sleeps or scheduling assumptions.
type taskWaitContext struct {
	context.Context
	waiting chan struct{}
	proceed <-chan struct{}
	once    sync.Once
}

func (ctx *taskWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() {
		close(ctx.waiting)
		if ctx.proceed != nil {
			<-ctx.proceed
		}
	})
	return ctx.Context.Done()
}

func taskTestReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for task lifecycle")
		var zero T
		return zero
	}
}

func testTaskGate(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	release := sync.OnceFunc(func() { close(ch) })
	t.Cleanup(release)
	return ch, release
}

func TestTaskManagerConcurrentEnsureStartsOneWriter(t *testing.T) {
	mgr := NewTaskManager(&stubTaskEngine{}, nil, nil, nil, nil, time.Second)
	t.Cleanup(mgr.StopAll)
	allowBuild, releaseBuild := testTaskGate(t)
	buildEntered := make(chan struct{})
	var builds atomic.Int32
	mgr.SetOwnerFunc(func(id string) StreamOwner {
		if id == "same" && builds.Add(1) == 1 {
			close(buildEntered)
			<-allowBuild
		}
		return StreamOwner{CameraID: id, Encoding: "h264"}
	})
	ctx := context.Background()
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- mgr.Ensure(ctx, "same") }()
	taskTestReceive(t, buildEntered)

	wait := &taskWaitContext{Context: ctx, waiting: make(chan struct{})}
	go func() { second <- mgr.EnsureDerived(wait, "same") }()
	taskTestReceive(t, wait.waiting)
	require.EqualValues(t, 1, builds.Load())
	require.False(t, mgr.Running("same"))

	// The reservation is per stream, not a lock across all recorder I/O.
	other := make(chan error, 1)
	go func() { other <- mgr.Ensure(ctx, "other") }()
	require.NoError(t, taskTestReceive(t, other))
	releaseBuild()
	require.NoError(t, taskTestReceive(t, first))
	require.NoError(t, taskTestReceive(t, second))
	require.EqualValues(t, 1, builds.Load())
	require.True(t, mgr.IsExplicitDerived("same"))
}

type blockingTaskFrameSub struct {
	closing chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (*blockingTaskFrameSub) ID() string                      { return "blocking-task-test" }
func (*blockingTaskFrameSub) Frames() <-chan media.MediaFrame { return nil }
func (*blockingTaskFrameSub) Err() <-chan error               { return nil }
func (s *blockingTaskFrameSub) Close() error {
	s.once.Do(func() { close(s.closing) })
	<-s.release
	return nil
}

type lifecycleTaskEngine struct {
	stubTaskEngine
	first *blockingTaskFrameSub
	subs  chan media.FrameSubscription
	calls atomic.Int32
}

func (e *lifecycleTaskEngine) SubscribeFrames(context.Context, media.SubscribeFramesRequest) (media.FrameSubscription, error) {
	var sub media.FrameSubscription = &stubFrameSub{}
	if e.calls.Add(1) == 1 {
		sub = e.first
	}
	e.subs <- sub
	return sub, nil
}

func TestTaskManagerRebuildWaitsForStopAndJoinsOldStop(t *testing.T) {
	// Register cleanup in the order needed to release Close before StopAll.
	var mgr *TaskManager
	t.Cleanup(func() { mgr.StopAll() })
	allowClose, releaseClose := testTaskGate(t)
	sub := &blockingTaskFrameSub{closing: make(chan struct{}), release: allowClose}
	engine := &lifecycleTaskEngine{
		stubTaskEngine: stubTaskEngine{info: &media.StreamInfo{StreamID: "same", VideoCodec: "h264", Active: true}},
		first:          sub,
		subs:           make(chan media.FrameSubscription, 4),
	}
	mgr = NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	ctx := context.Background()
	require.NoError(t, mgr.Ensure(ctx, "same"))
	require.Same(t, sub, taskTestReceive(t, engine.subs))
	old := mgr.Recorder("same")

	stop, rejoin, rebuild := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() { stop <- mgr.Stop(ctx, "same", ReasonStreamDown) }()
	taskTestReceive(t, sub.closing)
	require.Same(t, old, mgr.Recorder("same"))

	waitEnsure := &taskWaitContext{Context: ctx, waiting: make(chan struct{})}
	go func() { rebuild <- mgr.Ensure(waitEnsure, "same") }()
	taskTestReceive(t, waitEnsure.waiting)
	allowJoin, releaseJoin := testTaskGate(t)
	waitStop := &taskWaitContext{Context: ctx, waiting: make(chan struct{}), proceed: allowJoin}
	go func() { rejoin <- mgr.Stop(waitStop, "same", ReasonStreamDown) }()
	taskTestReceive(t, waitStop.waiting)
	require.EqualValues(t, 1, engine.calls.Load())

	releaseClose()
	require.NoError(t, taskTestReceive(t, stop))
	require.NoError(t, taskTestReceive(t, rebuild))
	require.NotNil(t, taskTestReceive(t, engine.subs))
	fresh := mgr.Recorder("same")
	require.NotNil(t, fresh)
	require.NotSame(t, old, fresh)
	releaseJoin() // the duplicate stop resumes only after the new writer exists
	require.NoError(t, taskTestReceive(t, rejoin))
	require.Equal(t, model.StatusStopped, old.Status())
	require.Same(t, fresh, mgr.Recorder("same"))
}

func TestTaskManagerNotificationsRemainOrderedAcrossGenerations(t *testing.T) {
	mgr := NewTaskManager(&stubTaskEngine{}, nil, nil, nil, nil, time.Second)
	t.Cleanup(mgr.StopAll)
	allowOldHook, releaseOldHook := testTaskGate(t)
	oldHookEntered := make(chan model.Recorder, 1)
	type observation struct {
		start bool
		rec   model.Recorder
	}
	observed := make(chan observation, 4)
	var starts atomic.Int32
	mgr.SetOwnerFunc(func(id string) StreamOwner { return StreamOwner{CameraID: id, Encoding: "h264"} })
	mgr.SetLifecycleHooks(func(_ string, rec model.Recorder) {
		if starts.Add(1) == 1 {
			oldHookEntered <- rec
			<-allowOldHook
		}
		observed <- observation{start: true, rec: rec}
	}, func(_ string, rec model.Recorder) {
		observed <- observation{rec: rec}
	})
	ctx := context.Background()
	first := make(chan error, 1)
	go func() { first <- mgr.Ensure(ctx, "same") }()
	old := taskTestReceive(t, oldHookEntered)

	second := make(chan error, 1)
	go func() {
		if err := mgr.Stop(ctx, "same", ReasonStreamDown); err != nil {
			second <- err
			return
		}
		second <- mgr.Ensure(ctx, "same")
	}()
	require.NoError(t, taskTestReceive(t, second))
	fresh := mgr.Recorder("same")
	require.NotNil(t, fresh)
	require.NotSame(t, old, fresh)
	require.Empty(t, observed, "new notifications must not overtake the old callback")

	releaseOldHook()
	require.NoError(t, taskTestReceive(t, first))
	require.Equal(t, observation{start: true, rec: old}, taskTestReceive(t, observed))
	require.Equal(t, observation{rec: old}, taskTestReceive(t, observed))
	require.Equal(t, observation{start: true, rec: fresh}, taskTestReceive(t, observed))
	require.Same(t, fresh, mgr.Recorder("same"))
}

func TestTaskManagerLifecycleHookCanReenterSameStream(t *testing.T) {
	mgr := NewTaskManager(&stubTaskEngine{}, nil, nil, nil, nil, time.Second)
	mgr.SetOwnerFunc(func(id string) StreamOwner { return StreamOwner{CameraID: id, Encoding: "h264"} })
	ctx := context.Background()
	var old model.Recorder
	var stopErr, restartErr error
	mgr.SetLifecycleHooks(func(id string, rec model.Recorder) {
		// Read and stop synchronously from the first onStart callback.
		if old == nil {
			old = mgr.Recorder(id)
			stopErr = mgr.Stop(ctx, id, ReasonStreamDown)
		}
	}, func(id string, rec model.Recorder) {
		if rec == old {
			restartErr = mgr.Ensure(ctx, id)
		}
	})
	result := make(chan error, 1)
	go func() { result <- mgr.Ensure(ctx, "same") }()
	require.NoError(t, taskTestReceive(t, result))
	mgr.SetLifecycleHooks(nil, nil)
	t.Cleanup(mgr.StopAll)
	require.NoError(t, stopErr)
	require.NoError(t, restartErr)
	require.NotNil(t, old)
	require.Equal(t, model.StatusStopped, old.Status())
	require.NotNil(t, mgr.Recorder("same"))
	require.NotSame(t, old, mgr.Recorder("same"))
}
