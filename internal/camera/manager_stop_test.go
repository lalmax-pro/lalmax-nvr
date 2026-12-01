package camera

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/q191201771/lal/pkg/base"
)

type stopTestSubscription struct {
	once   sync.Once
	frames chan media.MediaFrame
	closed chan struct{}
}

func (*stopTestSubscription) ID() string                        { return "recording-test" }
func (s *stopTestSubscription) Frames() <-chan media.MediaFrame { return s.frames }
func (*stopTestSubscription) Err() <-chan error                 { return nil }
func (s *stopTestSubscription) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

type stopTestEngine struct {
	stubMediaEngine
	subscriptions chan *stopTestSubscription
	rtpStops      int
}

func (e *stopTestEngine) SubscribeFrames(ctx context.Context, _ media.SubscribeFramesRequest) (media.FrameSubscription, error) {
	sub := &stopTestSubscription{frames: make(chan media.MediaFrame), closed: make(chan struct{})}
	select {
	case e.subscriptions <- sub:
		return sub, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *stopTestEngine) StopRTPReceive(context.Context, string) error {
	e.rtpStops++
	return nil
}

func TestStopCameraResourceLifecycle(t *testing.T) {
	const cameraID = "camera"
	const streamID = "camera-ingest"
	cases := []struct {
		name      string
		runtime   bool
		persisted bool
		explicit  bool
		withTask  bool
		withRec   bool
		protocol  string
	}{
		{name: "runtime recorder", runtime: true, withRec: true, protocol: "rtsp"},
		{name: "runtime with no subresources", runtime: true, protocol: "rtsp"},
		{name: "runtime task with explicit stream", runtime: true, explicit: true, withTask: true, protocol: "rtsp"},
		{name: "DB-only task with explicit stream", persisted: true, explicit: true, withTask: true, protocol: "rtsp"},
		{name: "DB-only task with legacy binding", persisted: true, withTask: true, protocol: "rtsp"},
		{name: "DB-only with no subresources", persisted: true, protocol: "rtsp"},
		{name: "GB28181 runtime with no recorder", runtime: true, protocol: "gb28181"},
		{name: "GB28181 DB-only with active task", persisted: true, explicit: true, withTask: true, protocol: "gb28181"},
		{name: "unknown camera"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			mgr, store, db, _ := newTestManager(t)
			cam := config.CameraConfig{ID: cameraID, Protocol: tc.protocol, Encoding: "h264"}
			if tc.explicit {
				cam.StreamID = streamID
			}
			if tc.runtime {
				mgr.cfg.Cameras = append(mgr.cfg.Cameras, cam)
			}
			if tc.persisted {
				require.NoError(t, db.UpsertCamera(ctx, cameraID, cameraID, tc.protocol, "h264", "", "", "", true, "", "", ""))
				require.NoError(t, db.SaveCameraExtras(ctx, cam))
			}
			ingestID := cameraID
			if tc.withTask {
				ingestID = streamID
				binding := streamID
				if tc.explicit {
					// The reverse index may be stale; the configured ingest wins.
					binding = "stale-index"
				}
				require.NoError(t, db.BindStreamToCamera(ctx, binding, cameraID))
			}

			engine := &stopTestEngine{subscriptions: make(chan *stopTestSubscription, 1)}
			engine.stopErr = &media.LalmaxAPIError{Code: base.ErrorCodeGroupNotFound}
			if tc.withTask {
				engine.stopErr = &media.LalmaxAPIError{Code: base.ErrorCodeSessionNotFound}
			}
			mgr.SetMediaEngine(engine)
			tasks := recorder.NewTaskManager(engine, store, db, nil, nil, time.Minute)
			tasks.SetOwnerFunc(func(string) recorder.StreamOwner {
				return recorder.StreamOwner{CameraID: cameraID, Encoding: "h264"}
			})
			mgr.SetRecordTasks(tasks)
			t.Cleanup(tasks.StopAll)

			var sub *stopTestSubscription
			if tc.withTask {
				require.NoError(t, tasks.Ensure(ctx, ingestID))
				select {
				case sub = <-engine.subscriptions:
				case <-time.After(5 * time.Second):
					t.Fatal("record task never subscribed to frames")
				}
				require.True(t, tasks.Running(ingestID))
			}
			rec := &cam2Recorder{status: model.StatusRecording}
			if tc.withRec {
				mgr.recorders[cameraID] = rec
			}

			if !tc.runtime && !tc.persisted {
				require.ErrorAs(t, mgr.StopCamera(ctx, cameraID), new(*model.CameraNotFoundError))
				require.Empty(t, engine.stopPulls)
				return
			}
			require.NoError(t, mgr.StopCamera(ctx, cameraID))
			require.NoError(t, mgr.StopCamera(ctx, cameraID))
			require.False(t, tasks.Running(ingestID))
			require.NotContains(t, mgr.snapshotRecorders(), cameraID)
			if tc.withRec {
				require.Equal(t, 1, rec.stopped)
			}
			if sub != nil {
				select {
				case <-sub.closed:
				default:
					t.Fatal("record task still owns its frame subscription")
				}
			}
			require.Zero(t, engine.rtpStops)
			switch {
			case tc.protocol == "gb28181":
				require.Empty(t, engine.stopPulls)
			case ingestID == cameraID:
				require.Equal(t, []string{cameraID, cameraID}, engine.stopPulls)
			default:
				require.Equal(t, []string{ingestID, cameraID, ingestID, cameraID}, engine.stopPulls)
			}
		})
	}
}

func TestStopCameraJoinsErrorsWithoutSkippingOtherCleanup(t *testing.T) {
	ctx := context.Background()
	mgr, _, _, _ := newTestManager(t)
	recErr := errors.New("recorder stop failed")
	pullErr := errors.New("lalmax returned HTTP 404")
	rec := &cam2Recorder{stopErr: recErr}
	engine := &stubMediaEngine{stopErr: pullErr}
	mgr.recorders["cam-h264"] = rec
	mgr.SetMediaEngine(engine)
	err := mgr.StopCamera(ctx, "cam-h264")
	require.ErrorIs(t, err, recErr)
	require.ErrorIs(t, err, pullErr)
	require.Equal(t, 1, rec.stopped)
	require.Equal(t, []string{"cam-h264"}, engine.stopPulls)
	require.Same(t, rec, mgr.snapshotRecorders()["cam-h264"])
	engine.stopErr = nil
	rec.stopErr = nil
	require.NoError(t, mgr.StopCamera(ctx, "cam-h264"))
	require.NoError(t, mgr.StopCamera(ctx, "cam-h264"))
	require.Equal(t, 2, rec.stopped)
	require.NotContains(t, mgr.snapshotRecorders(), "cam-h264")
}

func TestStopCameraRejectsUnresolvedPersistedIngest(t *testing.T) {
	ctx := context.Background()
	mgr, _, db, _ := newTestManager(t)
	require.NoError(t, db.UpsertCamera(ctx, "broken", "broken", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.Close())
	engine := &stubMediaEngine{}
	mgr.SetMediaEngine(engine)
	require.Error(t, mgr.StopCamera(ctx, "broken"))
	require.Empty(t, engine.stopPulls, "never guess a stream when persisted identity cannot be decoded")
}

func TestStopCameraRejectsAmbiguousPersistedBinding(t *testing.T) {
	ctx := context.Background()
	mgr, _, db, _ := newTestManager(t)
	require.NoError(t, db.UpsertCamera(ctx, "ambiguous", "ambiguous", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "stream-a", "ambiguous"))
	require.NoError(t, db.BindStreamToCamera(ctx, "stream-b", "ambiguous"))
	engine := &stubMediaEngine{}
	mgr.SetMediaEngine(engine)
	require.ErrorContains(t, mgr.StopCamera(ctx, "ambiguous"), "multiple stream bindings")
	require.Empty(t, engine.stopPulls)
}
