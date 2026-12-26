package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantCatalogRecordingHealth(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := t.Context()
	cfg, err := db.GetHomeAssistantSettings(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	for _, id := range []string{"driveway", "event", "idle", "missing"} {
		cfg.Streams = append(cfg.Streams, storage.HomeAssistantPublication{StreamID: id, AppName: "live"})
	}
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	for _, id := range []string{"driveway", "event", "missing", "private-plan"} {
		mode := storage.RecordingModeContinuous
		if id == "event" {
			mode = storage.RecordingModeEvent
		}
		require.NoError(t, db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{ID: id, StreamID: id, Mode: mode, Enabled: true}))
	}
	engine := &haTestEngine{&stubMediaEngine{streams: []media.StreamInfo{{StreamID: "driveway", Active: true}, {StreamID: "idle", Active: true}}}}
	h := NewHandler(db, nil, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(engine)
	type catalogResponse struct {
		Free    *int64 `json:"storage_free_bytes"`
		Streams []struct {
			Recording map[string]any `json:"recording"`
		} `json:"streams"`
	}
	catalog := func() catalogResponse {
		t.Helper()
		res := doRequest(t, h.Routes(), http.MethodGet, "/api/integrations/home-assistant", nil, "", "")
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.NotContains(t, res.Body.String(), "private-plan")
		require.NotContains(t, res.Body.String(), store.RootDir())
		var result catalogResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
		return result
	}
	first := catalog()
	require.Nil(t, first.Free)
	require.Equal(t, map[string]any{"active": nil, "problem": nil, "plan_enabled": nil}, first.Streams[0].Recording)

	cams := &config.Config{Cameras: []config.CameraConfig{{ID: "cam", StreamID: "driveway", Enabled: true}}}
	h.camMgr = camera.NewCameraManager(cams, store, db, "")
	h.store = store
	h.SetGroupStreamSource(flowTestWriter{})
	h.SetDerivedRecorder(recorder.NewTaskManager(engine, store, db, nil, nil, time.Minute))
	planner := recorder.NewRecordingPlanner(db)
	require.NoError(t, planner.Refresh(ctx))
	h.SetRecordingPlanner(planner)
	got := catalog()
	require.NotNil(t, got.Free)
	total, _, err := store.GetDiskUsage()
	require.NoError(t, err)
	require.GreaterOrEqual(t, *got.Free, int64(0))
	require.LessOrEqual(t, *got.Free, total)
	rows := got.Streams
	require.Len(t, rows, 4)
	require.Equal(t, map[string]any{"active": true, "problem": false, "plan_enabled": true}, rows[0].Recording)
	require.Equal(t, map[string]any{"active": false, "problem": false, "plan_enabled": true}, rows[1].Recording)
	require.Equal(t, map[string]any{"active": false, "problem": false, "plan_enabled": false}, rows[2].Recording)
	require.Equal(t, map[string]any{"active": false, "problem": true, "plan_enabled": true}, rows[3].Recording)

	engine.streams = nil
	require.Equal(t, map[string]any{"active": false, "problem": true, "plan_enabled": true}, catalog().Streams[0].Recording)
	require.NoError(t, db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{ID: "missing", StreamID: "missing", Mode: storage.RecordingModeContinuous, Enabled: false}))
	require.NoError(t, planner.Refresh(ctx))
	require.Equal(t, map[string]any{"active": false, "problem": false, "plan_enabled": false}, catalog().Streams[3].Recording)
	cfg.Enabled = false
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	disabled := catalog()
	require.Nil(t, disabled.Free)
	require.Empty(t, disabled.Streams)
}
