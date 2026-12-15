package camera

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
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

func TestPlannedWriterRebindPreservesManualPause(t *testing.T) {
	cm, _, db, _ := newTestManager(t)
	ctx := context.Background()
	id, err := cm.AddCamera(ctx, config.CameraConfig{
		ID: "planned-camera", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://127.0.0.1:1/live",
		Enabled: true, ActivationState: config.ActivationPending,
	})
	require.NoError(t, err)
	engine := &stubMediaEngine{streamCodec: "h264", activeStreams: map[string]bool{"latest": true}}
	tasks := recorder.NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	group := recorder.NewGroupWriter(nil, nil, nil, nil, time.Second)
	cm.SetGroupWriter(group)
	cm.SetMediaEngine(engine)
	cm.SetRecordTasks(tasks)
	t.Cleanup(group.Close)
	t.Cleanup(tasks.StopAll)
	kicks := 0
	cm.SetRecordingReconciler(func() { kicks++ })
	cm.SetRecordingDecision(func(string) (bool, bool) { return false, true })

	cm.maybePauseOnStart(ctx, id)
	require.False(t, cm.RecordingPaused(id), "waiting for a plan is not a manual pause")
	require.NoError(t, cm.PauseRecording(ctx, id))
	require.NoError(t, tasks.Ensure(ctx, "latest"), "latest starts with a standalone writer")
	require.NoError(t, cm.SetCameraStreamIfCurrent(ctx, id, "missing", id))
	require.NoError(t, cm.SetCameraStreamIfCurrent(ctx, id, "latest", "missing"))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, "latest"))
	require.Equal(t, 3, kicks, "pause and each binding commit kick the scheduler")

	// A concurrent lifecycle operation must defer the decision, not start
	// a second writer while the target stream is being changed.
	unlock := cm.lockCamera(id)
	handled, retry := cm.ReconcilePlannedWriter(ctx, "latest", true)
	unlock()
	require.True(t, handled)
	require.True(t, retry)
	require.True(t, tasks.HasWriter("latest"))
	handled, retry = cm.ReconcilePlannedWriter(ctx, "latest", true)
	require.True(t, handled)
	require.False(t, retry)
	require.False(t, tasks.HasWriter("latest"))
	require.True(t, cm.RecordingPaused(id))
	require.Empty(t, engine.stopPulls)
	require.NoError(t, cm.ResumeRecording(ctx, id))
	require.False(t, cm.RecordingPaused(id))
	require.Equal(t, 4, kicks)
}

func TestBindingAuditRecoversMissedCommitsWhilePaused(t *testing.T) {
	cm, _, db, _ := newTestManager(t)
	ctx := context.Background()
	id, err := cm.AddCamera(ctx, config.CameraConfig{ID: "audit", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://127.0.0.1:1/live", Enabled: true, ActivationState: config.ActivationPending})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cm.Stop()) })
	require.NoError(t, cm.PauseRecordingManually(ctx, id))
	kicks := 0
	cm.SetRecordingReconciler(func() { kicks++ })
	require.NoError(t, db.SetCameraStream(ctx, id, "beta"))
	unlock := cm.lockCamera(id)
	cm.auditBindings(ctx)
	unlock()
	require.Equal(t, id, cm.GetCameraConfig(id).StreamID)
	require.NoError(t, db.SetCameraStream(ctx, id, "gamma"))
	cm.auditBindings(ctx)
	cm.auditBindings(ctx)
	require.Equal(t, "gamma", cm.GetCameraConfig(id).StreamID)
	require.Nil(t, cm.CameraByStream("beta"))
	require.True(t, cm.RecordingPaused(id))
	require.Nil(t, cm.GetRecorder(id))
	require.Equal(t, 1, kicks)
}

func TestIssue259AuditMissedABA(t *testing.T) {
	cm, _, db, _ := newTestManager(t)
	ctx := context.Background()
	id, err := cm.AddCamera(ctx, config.CameraConfig{ID: "aba", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://127.0.0.1:1/live", Enabled: true, ActivationState: config.ActivationPending})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cm.Stop()) })
	require.NoError(t, cm.SetCameraStream(ctx, id, "A"))
	cm.auditBindings(ctx)
	kicks := 0
	cm.SetRecordingReconciler(func() { kicks++ })
	for _, stream := range []string{"B", "A"} {
		require.NoError(t, db.SetCameraStream(ctx, id, stream))
	}
	cm.auditBindings(ctx)
	cm.auditBindings(ctx)
	require.Equal(t, 1, kicks, "missed ABA must reconcile exactly once")
}
