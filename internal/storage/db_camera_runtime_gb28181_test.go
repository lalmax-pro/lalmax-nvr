package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateGB28181CameraRollsBackOnBindingConflict(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "camera.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	require.NoError(t, db.Init(ctx))

	const id = "stream-id"
	const url = "rtsp://127.0.0.1:5544/live/stream-id"
	require.NoError(t, db.UpsertCamera(ctx, "old", "other camera", "rtsp", "h264", url, "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "old", id))

	// The camera INSERT succeeds, but the binding INSERT conflicts. Neither
	// the new camera nor a change to the existing binding should commit.
	_, err = db.CreateGB28181Camera(ctx, id, "new", url)
	require.ErrorContains(t, err, "stream_bindings")
	row, err := db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.Nil(t, row)
	binding, err := db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, "old", binding.CameraID)

	require.NoError(t, db.UnbindStreamFromCamera(ctx, id))
	runtime, err := db.CreateGB28181Camera(ctx, id, "new", url)
	require.NoError(t, err)
	require.Equal(t, id, runtime.StreamID)
	require.Equal(t, "new", runtime.Name)
	binding, err = db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
}

func TestCreateGB28181CameraReclaimsLegacyOrphanedBinding(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	db.DB().SetMaxOpenConns(1)
	_, err := db.DB().ExecContext(ctx, `PRAGMA foreign_keys = OFF`)
	require.NoError(t, err)

	const id = "device:channel"
	const url = "rtsp://127.0.0.1:5544/live/device:channel"
	require.NoError(t, db.BindStreamToCamera(ctx, id, id))

	runtime, err := db.CreateGB28181Camera(ctx, id, "recreated", url)
	require.NoError(t, err)
	require.Equal(t, id, runtime.StreamID)
	binding, err := db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
}

func TestDeleteCameraRemovesOnlyOwnStreamBindings(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	db.DB().SetMaxOpenConns(1)
	_, err := db.DB().ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	require.NoError(t, err)

	const id = "device:channel"
	const alias = "alias"
	const other = "another-device:channel"
	const url = "rtsp://127.0.0.1:5544/live/device:channel"
	for _, cameraID := range []string{id, other} {
		_, err := db.CreateGB28181Camera(ctx, cameraID, cameraID, url)
		require.NoError(t, err)
	}
	require.NoError(t, db.BindStreamToCamera(ctx, alias, id))

	_, err = db.DB().ExecContext(ctx, `CREATE TRIGGER reject_camera_delete
		BEFORE DELETE ON cameras
		BEGIN SELECT RAISE(ABORT, 'test camera delete failure'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, db.DeleteCamera(ctx, id), "test camera delete failure")
	for _, streamID := range []string{id, alias} {
		binding, err := db.GetStreamBinding(ctx, streamID)
		require.NoError(t, err)
		require.NotNil(t, binding)
		require.Equal(t, id, binding.CameraID)
	}

	_, err = db.DB().ExecContext(ctx, `DROP TRIGGER reject_camera_delete`)
	require.NoError(t, err)
	require.NoError(t, db.DeleteCamera(ctx, id))
	require.ErrorIs(t, db.DeleteCamera(ctx, id), sql.ErrNoRows)
	for _, streamID := range []string{id, alias} {
		binding, err := db.GetStreamBinding(ctx, streamID)
		require.NoError(t, err)
		require.Nil(t, binding)
	}
	binding, err := db.GetStreamBinding(ctx, other)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, other, binding.CameraID)
}
