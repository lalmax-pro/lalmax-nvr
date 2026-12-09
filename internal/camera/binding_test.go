package camera

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestBindingReconcilerUsesLatestCommittedStream(t *testing.T) {
	cm, _, db, _ := newTestManager(t)
	ctx := context.Background()
	id, err := cm.AddCamera(ctx, config.CameraConfig{
		ID: "retry-camera", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://127.0.0.1:1/live",
		Enabled: true, ActivationState: config.ActivationPending,
	})
	require.NoError(t, err)
	cm.getCameraConfigByID(id).ActivationState = config.ActivationActive
	t.Cleanup(func() { require.NoError(t, cm.Stop()) })
	engine := &stubMediaEngine{startErr: errors.New("media temporarily unavailable")}
	cm.SetMediaEngine(engine)
	old := &cam2Recorder{status: model.StatusRecording, stopErr: errors.New("writer still closing")}
	cm.recorders[id] = old

	require.NoError(t, cm.SetCameraStreamIfCurrent(ctx, id, "first", id))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, "first"))
	require.Same(t, old, cm.GetRecorder(id))
	require.Empty(t, engine.startPulls, "do not create another writer while the old one failed to stop")

	old.stopErr = nil
	cm.reconcilePendingBindings(ctx, time.Now().Add(time.Minute))
	require.Nil(t, cm.GetRecorder(id), "first restart attempt still fails at media start")
	require.Contains(t, cm.bindingRetries, id)

	// Cover a commit from another persistence entry, without a notification
	// to the worker. The retry must load the new target rather than replay first.
	require.NoError(t, db.SetCameraStream(ctx, id, "latest"))
	engine.startErr = nil
	cm.reconcilePendingBindings(ctx, time.Now().Add(time.Minute))
	require.NotNil(t, cm.GetRecorder(id))
	require.NotContains(t, cm.bindingRetries, id)
	require.Equal(t, "latest", cm.GetCameraConfig(id).StreamID)
	require.Len(t, engine.startPulls, 1)
	require.Equal(t, "latest", engine.startPulls[0].StreamID)
	require.Empty(t, engine.stopPulls, "never stop a shared upstream during a rebind")
}

func TestBindingReconcilerDoesNotResumePausedRecorder(t *testing.T) {
	cm, _, db, _ := newTestManager(t)
	ctx := context.Background()
	id, err := cm.AddCamera(ctx, config.CameraConfig{
		ID: "paused-camera", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://127.0.0.1:1/live",
		Enabled: true, ActivationState: config.ActivationPending,
	})
	require.NoError(t, err)
	cm.getCameraConfigByID(id).ActivationState = config.ActivationActive
	t.Cleanup(func() { require.NoError(t, cm.Stop()) })
	engine := &stubMediaEngine{}
	cm.SetMediaEngine(engine)
	old := &cam2PausableRecorder{cam2Recorder: cam2Recorder{status: model.StatusRecording}}
	cm.recorders[id] = old

	require.NoError(t, cm.PauseRecording(ctx, id))
	require.NoError(t, cm.SetCameraStreamIfCurrent(ctx, id, "alias", id))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, "alias"))
	cm.reconcilePendingBindings(ctx, time.Now().Add(time.Minute))
	require.True(t, cm.RecordingPaused(id))
	require.Zero(t, old.stopped)
	require.Empty(t, engine.startPulls)

	require.NoError(t, cm.ResumeRecording(ctx, id))
	require.False(t, cm.RecordingPaused(id))
	require.Equal(t, 1, old.stopped)
	require.Len(t, engine.startPulls, 1)
	require.Equal(t, "alias", engine.startPulls[0].StreamID)
}
