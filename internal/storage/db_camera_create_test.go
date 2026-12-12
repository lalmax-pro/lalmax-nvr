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
	binding, err = db.GetStreamBinding(ctx, "alias")
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.NotEmpty(t, binding.Revision)
	cam.BindingRevision = binding.Revision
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

func TestLegacyBatchAtomicReplay(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	a := config.CameraConfig{ID: "a", Name: "first", Protocol: "rtsp", StreamID: " x ", AudioEnabled: true}
	b := config.CameraConfig{ID: "b", Protocol: "rtsp", StreamID: "x"}
	require.ErrorIs(t, db.ImportLegacyCameras(ctx, []config.CameraConfig{a, b}), ErrStreamAlreadyBound)
	rows, err := db.ListCameras(ctx)
	require.NoError(t, err)
	require.Empty(t, rows)
	bindings, err := db.ListStreamBindings(ctx)
	require.NoError(t, err)
	require.Empty(t, bindings)
	require.Error(t, db.ImportLegacyCameras(ctx, []config.CameraConfig{a, a}))
	require.NoError(t, db.UpsertCamera(ctx, "a", "existing", "rtsp", "", "", "", "", true, "", "", ""))
	require.NoError(t, db.ImportLegacyCameras(ctx, []config.CameraConfig{a}))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "a", "x"))
	require.NoError(t, db.UnbindStreamFromCamera(ctx, "x"))
	require.NoError(t, db.ImportLegacyCameras(ctx, []config.CameraConfig{a}))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "a", "x"))
	rows, err = db.ListCameras(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "existing", rows[0].Name)
	require.NoError(t, db.SetCameraStream(ctx, "a", "new"))
	require.ErrorIs(t, db.ImportLegacyCameras(ctx, []config.CameraConfig{a}), ErrCameraStreamBindingChanged)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "a", "new"))
	_, err = db.execContext(ctx, "UPDATE cameras SET archived=1 WHERE id='a'")
	require.NoError(t, err)
	a.StreamID = "new"
	require.ErrorIs(t, db.ImportLegacyCameras(ctx, []config.CameraConfig{a}), ErrCameraStreamBindingChanged)
}
