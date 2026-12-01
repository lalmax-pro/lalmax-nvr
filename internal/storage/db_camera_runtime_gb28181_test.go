package storage

import (
	"context"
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
