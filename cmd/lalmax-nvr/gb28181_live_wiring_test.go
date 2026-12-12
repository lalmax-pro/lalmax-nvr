package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestRecoveryGuardReopensCommittedBindings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nvr.db")
	db, err := storage.New(path)
	require.NoError(t, err)
	require.NoError(t, db.Init(ctx))
	in := gb28181.PlayInput{DeviceID: "34020000001320000001", ChannelID: "34020000001320000002"}
	id := in.DeviceID + ":" + in.ChannelID
	_, err = db.CreateGB28181Camera(ctx, id, "camera", "")
	require.NoError(t, err)
	for _, stream := range []string{"alpha", "beta", "gamma"} {
		require.NoError(t, db.SetCameraStream(ctx, id, stream))
	}
	require.NoError(t, db.Close())
	db, err = storage.New(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	guard := recoveryGuard(db)
	check := func(stream string, want bool) {
		t.Helper()
		in.InternalID = stream
		allowed, err := guard(ctx, in)
		require.NoError(t, err)
		require.Equal(t, want, allowed, stream)
	}
	check(id, false)
	check("alpha", false)
	check("beta", false)
	check("gamma", true)
	_, err = db.ArchiveCameraRuntime(ctx, id)
	require.NoError(t, err)
	check("gamma", false)
	_, err = db.RestoreCameraRuntime(ctx, id)
	require.NoError(t, err)
	check("gamma", true)
}
