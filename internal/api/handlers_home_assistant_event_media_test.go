package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantEventMedia(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.UpsertCamera(ctx, "camera", "Camera", "rtsp_h264", "h264", "rtsp://private/source", "", "", false, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "door", "camera"))
	cfg, err := db.GetHomeAssistantSettings(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.Streams = []storage.HomeAssistantPublication{{StreamID: "door"}, {StreamID: "other"}}
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	router := h.Routes()
	now := time.Now().UTC()
	jpeg := []byte("event jpeg")
	id, _, err := db.InsertAIAlarm(ctx, "alarm", model.Event{CameraID: "camera", Type: aiIntrusionType, StartedAt: now, Metadata: `{"label":"Person","rule_id":"private"}`}, jpeg)
	require.NoError(t, err)
	event, err := db.GetEvent(ctx, id)
	require.NoError(t, err)
	events, err := h.homeAssistantEvents(ctx, *event)
	require.NoError(t, err)
	require.Len(t, events, 1)
	payload, err := json.Marshal(events[0])
	require.NoError(t, err)
	require.Contains(t, string(payload), `"has_snapshot":true`)
	require.Contains(t, string(payload), `"type":"ai_intrusion"`)
	require.Contains(t, string(payload), `"labels":["person"]`)
	require.NotContains(t, string(payload), "private")
	path := func(sid string, eventID int64) string {
		return fmt.Sprintf("/api/integrations/home-assistant/streams/%s/events/%d/", sid, eventID)
	}
	base := path("door", id)
	snapshot := doRequest(t, router, "GET", base+"snapshot", nil, "", "")
	require.Equal(t, 200, snapshot.Code)
	require.Equal(t, "image/jpeg", snapshot.Header().Get("Content-Type"))
	require.Equal(t, jpeg, snapshot.Body.Bytes())
	for _, rec := range []model.Recording{
		{ID: "hidden", CameraID: "camera", StreamID: "secret", FilePath: "hidden.mp4", StartedAt: now.Add(-time.Minute), EndedAt: now.Add(time.Minute)},
		{ID: "previous", CameraID: "camera", StreamID: "door", FilePath: "previous.mp4", StartedAt: now.Add(-time.Minute), EndedAt: now},
		{ID: "wrong-format", CameraID: "camera", StreamID: "door", FilePath: "recording.ts", StartedAt: now.Add(-time.Minute), EndedAt: now.Add(time.Minute)},
	} {
		seedRecording(t, db, &rec)
	}
	require.Equal(t, 404, doRequest(t, router, "GET", base+"recording", nil, "", "").Code)
	start := now.Add(-22500 * time.Millisecond)
	seedRecording(t, db, &model.Recording{ID: "clip", CameraID: "camera", StreamID: "door", FilePath: "private.mp4", StartedAt: start, EndedAt: now.Add(time.Minute)})
	result := doRequest(t, router, "GET", base+"recording", nil, "", "")
	require.Equal(t, 200, result.Code)
	require.JSONEq(t, `{"recording_id":"clip","offset_seconds":12.5}`, result.Body.String())
	early, err := db.InsertEvent(ctx, model.Event{CameraID: "camera", Source: model.EventSourceAI, Type: "ai_detection", RecordingID: "clip", StartedAt: start})
	require.NoError(t, err)
	require.JSONEq(t, `{"recording_id":"clip","offset_seconds":0}`, doRequest(t, router, "GET", path("door", early)+"recording", nil, "", "").Body.String())
	require.Equal(t, 404, doRequest(t, router, "GET", path("door", early)+"snapshot", nil, "", "").Code)
	for _, resource := range []string{"snapshot", "recording"} {
		require.Equal(t, 404, doRequest(t, router, "GET", path("other", id)+resource, nil, "", "").Code)
		require.Equal(t, 404, doRequest(t, router, "GET", path("door", 9999)+resource, nil, "", "").Code)
	}
	cfg.Streams = cfg.Streams[1:]
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	for _, resource := range []string{"snapshot", "recording"} {
		require.Equal(t, 404, doRequest(t, router, "GET", base+resource, nil, "", "").Code)
	}
}
