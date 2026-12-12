package camera

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func cameraForPauseTest(t *testing.T, cm *CameraManager) string {
	t.Helper()
	id, err := cm.AddCamera(context.Background(), config.CameraConfig{
		ID: "pause-fixture", Protocol: "rtsp", Encoding: "h264",
		URL: "rtsp://127.0.0.1:1/live", Enabled: true, ActivationState: config.ActivationPending,
	})
	require.NoError(t, err)
	return id
}

func TestManualRecordingPauseSurvivesRebindAndReload(t *testing.T) {
	cm, store, db, _ := newTestManager(t)
	ctx := context.Background()
	id := cameraForPauseTest(t, cm)

	// An event's temporary pause must not be stored as operator intent.
	cm.SetGroupWriter(recorder.NewGroupWriter(nil, nil, nil, nil, time.Second))
	t.Cleanup(cm.groupWriter.Close)
	require.NoError(t, cm.PauseRecording(ctx, id))
	configs, err := db.ListCameraConfigs(ctx)
	require.NoError(t, err)
	require.Len(t, configs, 1)
	require.False(t, configs[0].ManualRecordingPaused)

	require.NoError(t, cm.PauseRecordingManually(ctx, id))
	require.NoError(t, cm.SetCameraStreamIfCurrent(ctx, id, "latest", id))

	// Reload using the same sync path as NewApp, before any writer starts.
	cfg := &config.Config{}
	require.NoError(t, SyncCamerasFromStorage(ctx, cfg, db, ""))
	restored := NewCameraManager(cfg, store, db, "")
	require.True(t, restored.RecordingPaused(id))
	require.Equal(t, model.StatusPaused, restored.CameraStatus(id))
	require.Equal(t, "latest", restored.GetCameraConfig(id).StreamID)

	engine := &stubMediaEngine{streamCodec: "h264", activeStreams: map[string]bool{"latest": true}}
	tasks := recorder.NewTaskManager(engine, nil, nil, nil, nil, time.Second)
	t.Cleanup(tasks.StopAll)
	restored.SetRecordTasks(tasks)
	require.NoError(t, tasks.Ensure(ctx, "latest"), "simulate an automatic task before camera handoff")
	handled, retry := restored.ReconcilePlannedWriter(ctx, "latest", true)
	require.True(t, handled, "persisted pause fences a task-backed writer with an active plan")
	require.False(t, retry)
	require.False(t, tasks.HasWriter("latest"))

	require.NoError(t, restored.ResumeRecording(ctx, id), "events cannot clear the operator override")
	require.True(t, restored.RecordingPaused(id))
	restored.SetMediaEngine(engine)
	restored.SetRecordingReconciler(func() {})
	require.NoError(t, restored.ResumeRecordingManually(ctx, id))
	require.False(t, restored.RecordingPaused(id))
	configs, err = db.ListCameraConfigs(ctx)
	require.NoError(t, err)
	require.Len(t, configs, 1)
	require.False(t, configs[0].ManualRecordingPaused)
	require.Equal(t, "latest", configs[0].StreamID)
}

type pauseFailRepository struct {
	storage.CameraManagerRepository
	err error
}

func (db *pauseFailRepository) SetManualRecordingPaused(ctx context.Context, id string, paused bool) error {
	if db.err != nil {
		return db.err
	}
	return db.CameraManagerRepository.SetManualRecordingPaused(ctx, id, paused)
}

func TestManualRecordingPauseWriteFailureLeavesRuntimeUnchanged(t *testing.T) {
	cm, _, db, _ := newTestManager(t)
	ctx := context.Background()
	id := cameraForPauseTest(t, cm)
	group := recorder.NewGroupWriter(nil, nil, nil, nil, time.Second)
	t.Cleanup(group.Close)
	cm.SetGroupWriter(group)
	cm.SetRecordingReconciler(func() {})
	repo := &pauseFailRepository{CameraManagerRepository: db, err: errors.New("db write unavailable")}
	cm.db = repo
	require.ErrorIs(t, cm.PauseRecordingManually(ctx, id), repo.err)
	require.False(t, cm.RecordingPaused(id))

	repo.err = nil
	require.NoError(t, cm.PauseRecordingManually(ctx, id))
	repo.err = errors.New("db write unavailable")
	require.ErrorIs(t, cm.ResumeRecordingManually(ctx, id), repo.err)
	require.True(t, cm.RecordingPaused(id))
}
