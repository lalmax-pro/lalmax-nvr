package api

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantTimeline(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := t.Context()
	require.NoError(t, db.UpsertCamera(ctx, "camera", "Camera", "rtsp_h264", "h264", "rtsp://private/source", "", "", false, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "door", "camera"))
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "door", AppName: "live"})
	router := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil).Routes()
	start := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	base := "/api/integrations/home-assistant/streams/"
	path := fmt.Sprintf("%sdoor/timeline?start=%d&end=%d&kind=", base, start.Unix(), end.Unix())
	for _, url := range []string{base + "door/timeline", path + "other", path + "events&offset=-1", base + "door/timeline?kind=events&start=10&end=9", base + "door/timeline?kind=events&start=1&end=999999"} {
		require.Equal(t, 400, doRequest(t, router, "GET", url, nil, "", "").Code, url)
	}
	require.Equal(t, 404, doRequest(t, router, "GET", base+"hidden/timeline", nil, "", "").Code)
	for _, r := range []model.Recording{
		{ID: "before", StreamID: "door", CameraID: "camera", FilePath: "before.mp4", StartedAt: start.Add(-time.Hour), EndedAt: start},
		{ID: "spans", StreamID: "door", CameraID: "camera", FilePath: "private.mp4", StartedAt: start.Add(-time.Minute), EndedAt: start.Add(time.Minute)},
		{ID: "hidden", StreamID: "hidden", CameraID: "camera", FilePath: "hidden.mp4", StartedAt: start, EndedAt: end},
		{ID: "after", StreamID: "door", CameraID: "camera", FilePath: "after.mp4", StartedAt: end, EndedAt: end.Add(time.Minute)},
	} {
		seedRecording(t, db, &r)
	}
	result := doRequest(t, router, "GET", path+"recordings", nil, "", "")
	require.Equal(t, 200, result.Code)
	require.Contains(t, result.Body.String(), `"id":"spans"`)
	require.Contains(t, result.Body.String(), `"total":1`)
	require.NotContains(t, result.Body.String(), "private")
	for _, at := range []time.Time{start.Add(-time.Nanosecond), start, end.Add(-time.Nanosecond), end} {
		_, err := db.InsertEvent(ctx, model.Event{CameraID: "camera", StartedAt: at, Source: model.EventSourceAI, Type: "ai_detection", Message: "private", Metadata: `{"detections":[{"label":"Person"}]}`})
		require.NoError(t, err)
	}
	_, err := db.InsertEvent(ctx, model.Event{CameraID: "other", StartedAt: start.Add(time.Minute), Source: model.EventSourceAI, Type: "ai_detection"})
	require.NoError(t, err)
	for index, at := range []time.Time{end.Add(-time.Nanosecond), start} {
		result = doRequest(t, router, "GET", path+fmt.Sprintf("events&offset=%d&limit=1", index), nil, "", "")
		require.Equal(t, 200, result.Code)
		require.NotContains(t, result.Body.String(), "private")
		require.NotContains(t, result.Body.String(), "camera")
		var page struct {
			Events []struct {
				StartedAt time.Time `json:"started_at"`
				Labels    []string  `json:"labels"`
			} `json:"events"`
			Total int `json:"total"`
		}
		require.NoError(t, json.Unmarshal(result.Body.Bytes(), &page))
		require.Equal(t, 2, page.Total)
		require.Len(t, page.Events, 1)
		require.Equal(t, at, page.Events[0].StartedAt)
		require.Equal(t, []string{"person"}, page.Events[0].Labels)
	}
}
