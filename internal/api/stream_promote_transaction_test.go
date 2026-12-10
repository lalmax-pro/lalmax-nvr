package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

type promoteCreateGate struct {
	storage.APIRepository
	enter chan struct{}
	start chan struct{}
}

func (g promoteCreateGate) CreateCameraWithBinding(ctx context.Context, cam config.CameraConfig, meta storage.CameraCreateMetadata) error {
	g.enter <- struct{}{}
	<-g.start
	return g.APIRepository.CreateCameraWithBinding(ctx, cam, meta)
}

func TestPromoteStreamConcurrentClaimLeavesOnlyOneDevice(t *testing.T) {
	ctx := context.Background()
	db, store := setupTestDB(t)
	gate := promoteCreateGate{APIRepository: db, enter: make(chan struct{}, 2), start: make(chan struct{})}
	h := NewHandler(gate, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&stubMediaEngine{stream: &media.StreamInfo{
		StreamID: "shared", Active: true, VideoCodec: "h264",
		Publisher: &media.SessionInfo{Protocol: "rtmp"},
	}})
	router := h.Routes()
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, name := range []string{"first", "second"} {
		go func(name string) {
			req := httptest.NewRequest(http.MethodPost, "/api/streams/shared/promote", strings.NewReader(
				`{"name":"`+name+`","description":"`+name+`"}`))
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			results <- res
		}(name)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-gate.enter:
		case early := <-results:
			close(gate.start)
			t.Fatalf("request returned before the atomic creation: %d %s", early.Code, early.Body)
		}
	}
	close(gate.start)
	ok, conflict := <-results, <-results
	if conflict.Code == http.StatusOK {
		ok, conflict = conflict, ok
	}
	require.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
	var promoted map[string]string
	parseJSON(t, ok, &promoted)

	rows, err := db.ListCameras(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, promoted["camera_id"], rows[0].ID)
	require.Equal(t, rows[0].Name, rows[0].Description)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, rows[0].ID, "shared"))
	plans, err := db.ListRecordingPlans(ctx)
	require.NoError(t, err)
	require.Empty(t, plans)
}
