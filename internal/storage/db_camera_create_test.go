package storage

import (
	"context"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/stretchr/testify/require"
)

func TestCreateCameraWithBindingRollsBackOnBindingWriteFailure(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	cam := config.CameraConfig{
		ID: "new-camera", Name: "New camera", StreamID: " alias ", Protocol: "rtsp",
		Encoding: "h264", RTSPTransport: "udp", URL: "rtsp://camera/stream",
		Username: "operator", Password: "test-password", Enabled: true, AudioEnabled: true,
		StableID: "SN-123", ActivationState: config.ActivationPending, SourceType: "relay_pull",
	}
	meta := CameraCreateMetadata{Description: "entry", Location: "north", ProfileName: "main"}
	_, err := db.execContext(ctx, `CREATE TRIGGER refuse_binding BEFORE INSERT ON stream_bindings
		WHEN NEW.stream_id = 'alias' BEGIN SELECT RAISE(ABORT, 'test binding failure'); END`)
	require.NoError(t, err)

	err = db.CreateCameraWithBinding(ctx, cam, meta)
	require.ErrorContains(t, err, "test binding failure")
	rows, err := db.ListCameras(ctx)
	require.NoError(t, err)
	require.Empty(t, rows)
	binding, err := db.GetStreamBinding(ctx, "alias")
	require.NoError(t, err)
	require.Nil(t, binding)

	_, err = db.execContext(ctx, `DROP TRIGGER refuse_binding`)
	require.NoError(t, err)
	require.NoError(t, db.CreateCameraWithBinding(ctx, cam, meta))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, cam.ID, "alias"))
	stored, err := db.ListCameraConfigs(ctx)
	require.NoError(t, err)
	cam.StreamID = "alias"
	require.Equal(t, []config.CameraConfig{cam}, stored)
	row, err := db.GetCamera(ctx, cam.ID)
	require.NoError(t, err)
	require.Equal(t, meta.Description, row.Description)
	require.Equal(t, meta.Location, row.Location)
	require.Equal(t, meta.ProfileName, row.ProfileName)

	// Creation is insert-only, and cannot overwrite an existing camera or bind a second stream.
	cam.Name, cam.StreamID = "replacement", "new-alias"
	require.Error(t, db.CreateCameraWithBinding(ctx, cam, CameraCreateMetadata{}))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, cam.ID, "alias"))
	require.ErrorIs(t, db.CheckCameraStreamBinding(ctx, cam.ID, "new-alias"), ErrCameraStreamBindingChanged)
}
