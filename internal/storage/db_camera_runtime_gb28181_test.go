package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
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

func TestSetCameraStreamIfUnboundPreservesReboundStream(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const id = "device:channel"
	const alias = "rebound-stream"
	const url = "rtsp://127.0.0.1:5544/live/device:channel"
	require.NoError(t, db.UpsertCamera(ctx, id, "camera", "gb28181", "h264", url, "", "", true, "", "", ""))

	assertBinding := func(streamID string) {
		t.Helper()
		binding, err := db.GetStreamBinding(ctx, streamID)
		require.NoError(t, err)
		require.NotNil(t, binding)
		require.Equal(t, id, binding.CameraID)
		configs, err := db.ListCameraConfigs(ctx)
		require.NoError(t, err)
		require.Len(t, configs, 1)
		require.Equal(t, id, configs[0].ID)
		require.Equal(t, streamID, configs[0].StreamID)
	}

	require.NoError(t, db.SetCameraStreamIfUnbound(ctx, id, id))
	assertBinding(id)
	require.NoError(t, db.SetCameraStream(ctx, id, alias))
	require.ErrorIs(t, db.SetCameraStreamIfUnbound(ctx, id, id), ErrCameraStreamBindingChanged)
	assertBinding(alias)
	defaultBinding, err := db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.Nil(t, defaultBinding)
}

func TestSetCameraStreamIfUnboundPreservesOtherOwner(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const owner = "a-owner"
	const candidate = "b-candidate"
	const streamID = "shared-stream"
	const url = "rtsp://127.0.0.1:5544/live/shared-stream"
	for _, id := range []string{owner, candidate} {
		require.NoError(t, db.UpsertCamera(ctx, id, id, "gb28181", "h264", url, "", "", true, "", "", ""))
	}
	require.NoError(t, db.SetCameraStream(ctx, owner, streamID))

	require.Error(t, db.SetCameraStreamIfUnbound(ctx, candidate, streamID))
	binding, err := db.GetStreamBinding(ctx, streamID)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, owner, binding.CameraID)
	configs, err := db.ListCameraConfigs(ctx)
	require.NoError(t, err)
	require.Len(t, configs, 2)
	require.Equal(t, owner, configs[0].ID)
	require.Equal(t, streamID, configs[0].StreamID)
	require.Equal(t, candidate, configs[1].ID)
	require.Empty(t, configs[1].StreamID)
}

func TestCheckCameraStreamBinding(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const id = "device:channel"
	const other = "other-device:channel"
	const alias = "rebound-stream"
	for _, cameraID := range []string{id, other} {
		require.NoError(t, db.UpsertCamera(ctx, cameraID, cameraID, "gb28181", "h264",
			"rtsp://127.0.0.1:5544/live/stream", "", "", true, "", "", ""))
	}

	require.ErrorIs(t, db.CheckCameraStreamBinding(ctx, id, id), ErrCameraStreamBindingChanged)
	require.NoError(t, db.BindStreamToCamera(ctx, id, other))
	require.ErrorIs(t, db.CheckCameraStreamBinding(ctx, id, id), ErrCameraStreamBindingChanged)

	// Older cameras can have a binding index entry and no stream ID in extras.
	require.NoError(t, db.UnbindStreamFromCamera(ctx, id))
	require.NoError(t, db.BindStreamToCamera(ctx, id, id))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, id))

	// A stale index entry must not override an explicit stream ID in extras.
	require.NoError(t, db.SaveCameraExtras(ctx, config.CameraConfig{ID: id, StreamID: alias}))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, id), "stale ordinary save cannot change ownership")
	// Simulate an inconsistent pre-upgrade database, not a regular settings write.
	raw, err := marshalCameraExtras(config.CameraConfig{ID: id, StreamID: alias})
	require.NoError(t, err)
	_, err = db.execContext(ctx, "UPDATE cameras SET extras_json=? WHERE id=?", raw, id)
	require.NoError(t, err)
	require.ErrorIs(t, db.CheckCameraStreamBinding(ctx, id, id), ErrCameraStreamBindingChanged)
	require.NoError(t, db.BindStreamToCamera(ctx, alias, id))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, alias))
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
