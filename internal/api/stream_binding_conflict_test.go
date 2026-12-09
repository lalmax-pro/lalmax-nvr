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
