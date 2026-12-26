package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantEventScopeAndLiveRevocation(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.UpsertCamera(ctx, "camera", "Camera", "rtsp_h264", "h264", "rtsp://private/source", "", "", false, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "published", "camera"))
	cfg, err := db.GetHomeAssistantSettings(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.Streams = []storage.HomeAssistantPublication{{StreamID: "published"}}
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	server := httptest.NewServer(h.Routes())
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(server.URL + "/api/integrations/home-assistant/events")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	ev := model.Event{ID: 1, CameraID: "camera", Source: "ai", Type: "ai_detection", StartedAt: time.Now().UTC(), Message: "private password", SnapshotPath: "/private/snapshot", Metadata: `{"source_url":"rtsp://private/source","detections":[{"label":"Person"},{"label":"person"},{"label":"car"}]}`}
	h.eventHub.Publish(ev)
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "event: nvr\n", line)
	line, err = reader.ReadString('\n')
	require.NoError(t, err)
	var got homeAssistantEvent
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data: "))), &got))
	require.Equal(t, "published", got.StreamID)
	require.Equal(t, cfg.InstanceID, got.InstanceID)
	require.Equal(t, []string{"person", "car"}, got.Labels)
	require.NotContains(t, line, "private")
	// A running SSE connection reevaluates scope for each event.
	cfg.Streams = nil
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	filtered, err := h.homeAssistantEvents(ctx, ev)
	require.NoError(t, err)
	require.Empty(t, filtered)
	cfg.Streams = []storage.HomeAssistantPublication{{StreamID: "published"}}
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	ev.CameraID = "unpublished"
	filtered, err = h.homeAssistantEvents(ctx, ev)
	require.NoError(t, err)
	require.Empty(t, filtered)
	ev.CameraID, ev.Source, ev.Type, ev.Metadata = "camera", "mqtt", "mqtt_trigger", `{"action":"motion"}`
	filtered, err = h.homeAssistantEvents(ctx, ev)
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	require.Equal(t, "motion", filtered[0].Type)
	cfg.Enabled = false
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	filtered, err = h.homeAssistantEvents(ctx, ev)
	require.NoError(t, err)
	require.Empty(t, filtered)
}

func TestHomeAssistantEventResume(t *testing.T) {
	db, store := setupTestDB(t)
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "door"}, storage.HomeAssistantPublication{StreamID: "other"})
	require.NoError(t, db.UpsertCamera(t.Context(), "camera", "Camera", "rtsp_h264", "h264", "rtsp://private/source", "", "", false, "", "", ""))
	for _, sid := range []string{"door", "other"} {
		require.NoError(t, db.BindStreamToCamera(t.Context(), sid, "camera"))
	}
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	server := httptest.NewServer(h.Routes())
	defer server.Close()
	cfg, err := db.GetHomeAssistantSettings(t.Context())
	require.NoError(t, err)
	url := server.URL + "/api/integrations/home-assistant/events?resume=" + cfg.InstanceID
	connect := func(cursor string) *http.Response {
		t.Helper()
		req, err := http.NewRequest("GET", url, nil)
		require.NoError(t, err)
		if cursor != "" {
			req.Header.Set("Last-Event-ID", cursor)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		require.NoError(t, err)
		return resp
	}
	bad := connect("-1")
	bad.Body.Close()
	require.Equal(t, 400, bad.StatusCode)
	first := connect("")
	defer first.Body.Close()
	reader := bufio.NewReader(first.Body)
	read := func() string {
		t.Helper()
		var frame strings.Builder
		for {
			line, err := reader.ReadString('\n')
			require.NoError(t, err)
			if line == "\n" {
				return strings.TrimSpace(frame.String())
			}
			frame.WriteString(line)
		}
	}
	require.Equal(t, "id: 0", read())
	first.Body.Close()
	startedAt := time.Now().UTC()
	insert := func(cam string) {
		t.Helper()
		startedAt = startedAt.Add(-time.Second)
		_, err := db.InsertEvent(t.Context(), model.Event{StartedAt: startedAt, CameraID: cam, Source: model.EventSourceAI, Type: "ai_detection", Message: "private"})
		require.NoError(t, err)
	}
	insert("camera")
	insert("hidden")
	insert("camera")
	initial := connect("")
	defer initial.Body.Close()
	reader = bufio.NewReader(initial.Body)
	require.Equal(t, "id: 3", read())
	initial.Body.Close()
	resumed := connect("1")
	defer resumed.Body.Close()
	reader = bufio.NewReader(resumed.Body)
	for i := 0; i < 2; i++ {
		frame := read()
		require.Contains(t, frame, `"id":3`)
		require.Contains(t, frame, `"replayed":true`)
		require.NotContains(t, frame, "private")
	}
	require.Equal(t, "id: 3", read())
	insert("camera")
	for i := 0; i < 2; i++ {
		frame := read()
		require.Contains(t, frame, `"id":4`)
		require.NotContains(t, frame, "replayed")
	}
	require.Equal(t, "id: 4", read())
	resumed.Body.Close()
	for range homeAssistantReplayLimit + 1 {
		insert("camera")
	}
	gap := connect("4")
	defer gap.Body.Close()
	reader = bufio.NewReader(gap.Body)
	require.Contains(t, read(), "event: gap")
	require.Contains(t, read(), `"id":6`)
}
