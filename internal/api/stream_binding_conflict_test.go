package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

type rebindAfterStreamLookup struct {
	storage.APIRepository
	afterLookup func(context.Context)
}

func (r rebindAfterStreamLookup) GetStreamBinding(ctx context.Context, streamID string) (*storage.StreamBinding, error) {
	binding, err := r.APIRepository.GetStreamBinding(ctx, streamID)
	if err == nil && binding != nil {
		r.afterLookup(ctx)
	}
	return binding, err
}

func TestStreamBindingConflictResponses(t *testing.T) {
	h, engine, db, _ := api2sysStreamHandler(t)
	ctx := context.Background()
	for _, id := range []string{"owner", "other"} {
		api2sysSeedCamera(t, db, id, id, "rtsp", "h264", "", true)
	}
	require.NoError(t, db.SetCameraStream(ctx, "owner", "old-stream"))
	engine.stream = &media.StreamInfo{StreamID: "old-stream", Active: true}
	rr := doRequest(t, h.Routes(), "POST", "/api/streams/old-stream/bind-camera", strings.NewReader(`{"camera_id":"other"}`), "", "")
	api2sysStatus(t, rr, http.StatusConflict)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "owner", "old-stream"))

	h.db = rebindAfterStreamLookup{APIRepository: db, afterLookup: func(ctx context.Context) {
		require.NoError(t, db.SetCameraStream(ctx, "owner", "new-stream"))
	}}
	rr = doRequest(t, h.Routes(), "POST", "/api/streams/old-stream/unbind-camera", nil, "", "")
	api2sysStatus(t, rr, http.StatusConflict)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "owner", "new-stream"))
}

func TestOfflineDeleteRespectsCommittedOwner(t *testing.T) {
	ctx := context.Background()
	db, store := setupTestDB(t)
	defer db.Close()
	for _, id := range []string{"first", "second"} {
		seedCameraWithEncoding(t, db, id, "h264")
	}
	require.NoError(t, db.SetCameraStream(ctx, "first", "elsewhere"))
	require.NoError(t, db.SetCameraStream(ctx, "second", "first"))
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&stubMediaEngine{})
	rr := doRequest(t, h.Routes(), "DELETE", "/api/streams/first", nil, "admin", "pass")
	require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "first", "elsewhere"))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "second", "first"))
	rr = doRequest(t, h.Routes(), "DELETE", "/api/streams/elsewhere", nil, "admin", "pass")
	require.Equal(t, http.StatusConflict, rr.Code)
	require.NoError(t, db.SetCameraStream(ctx, "second", "second"))
	rr = doRequest(t, h.Routes(), "DELETE", "/api/streams/elsewhere", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "first", "first"))
	rr = doRequest(t, h.Routes(), "DELETE", "/api/streams/first", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, db.SetCameraStream(ctx, "second", "first"))
	_, err := db.RestoreCameraRuntime(ctx, "first")
	require.ErrorIs(t, err, storage.ErrStreamAlreadyBound)
	row, err := db.GetCamera(ctx, "first")
	require.NoError(t, err)
	require.True(t, row.Archived)
	require.NoError(t, db.SetCameraStream(ctx, "second", "second"))
	_, err = db.RestoreCameraRuntime(ctx, "first")
	require.NoError(t, err)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "first", "first"))
}

func TestOfflineDeleteUnknownMediaPreservesCamera(t *testing.T) {
	db, store := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	seedCameraWithEncoding(t, db, "unknown", "h264")
	require.NoError(t, db.SetCameraStream(ctx, "unknown", "unknown"))
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&stubMediaEngine{getErr: context.DeadlineExceeded})
	rr := doRequest(t, h.Routes(), "DELETE", "/api/streams/unknown", nil, "admin", "pass")
	require.Equal(t, http.StatusServiceUnavailable, rr.Code)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "unknown", "unknown"))
	row, err := db.GetCamera(ctx, "unknown")
	require.NoError(t, err)
	require.False(t, row.Archived)
}
