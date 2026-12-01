package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestAIAlarmIngestAndSnapshot(t *testing.T) {
	const workerToken = "worker-only"
	t.Setenv(aiAlarmTokenEnv, workerToken)
	db, store := setupTestDB(t)
	require.NoError(t, db.UpsertCamera(t.Context(), "alarm-camera", "Alarm camera", "rtsp",
		"h264", "rtsp://example.test/live", "", "", true, "", "", ""))
	hash, err := middleware.HashPassword("reader-password")
	require.NoError(t, err)
	handler := TestHandlerWithAuth(db, store, "reader", hash)
	router := handler.Routes()
	events := handler.eventHub.Subscribe()
	t.Cleanup(func() { handler.eventHub.Unsubscribe(events) })

	var jpegData bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpegData, image.NewRGBA(image.Rect(0, 0, 16, 8)), nil))
	trackID := 8
	occurredAt := time.Date(2026, time.December, 1, 7, 30, 0, 123000000, time.UTC)
	alarm := aiAlarmRequest{
		EventID:      "intrusion-12345",
		CameraID:     "alarm-camera",
		Type:         aiIntrusionType,
		OccurredAt:   occurredAt,
		SnapshotJPEG: jpegData.Bytes(),
		aiAlarmMetadata: aiAlarmMetadata{
			RuleID: "doorperson", ZoneID: "door", Label: "person",
			TrackID: &trackID, Box: []float64{0.125, 0.1, 0.24, 0.7},
		},
	}
	body, err := json.Marshal(alarm)
	require.NoError(t, err)
	post := func(auth string, payload []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/ai/alarms", bytes.NewReader(payload))
		req.Header.Set("Authorization", auth)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}

	require.Equal(t, http.StatusUnauthorized, post("", body).Code)
	require.Equal(t, http.StatusUnauthorized, post("Bearer wrong", body).Code)
	require.Equal(t, http.StatusBadRequest, post("Bearer "+workerToken, append(bytes.Clone(body), []byte(` {}`)...)).Code)
	encodedJPEG := base64.StdEncoding.EncodeToString(jpegData.Bytes())
	require.Equal(t, http.StatusBadRequest, post("Bearer "+workerToken, bytes.Replace(body, []byte(encodedJPEG), []byte("YQ=="), 1)).Code)
	require.Equal(t, http.StatusNotFound, post("Bearer "+workerToken, bytes.Replace(body, []byte("alarm-camera"), []byte("missing-camera"), 1)).Code)
	require.Equal(t, http.StatusRequestEntityTooLarge, post("Bearer "+workerToken, []byte(`{"snapshot_jpeg":"`+strings.Repeat("a", maxAlarmBodyBytes)+`"}`)).Code)

	first := post("Bearer "+workerToken, body)
	require.Equal(t, http.StatusCreated, first.Code, "%s", first.Body.String())
	var saved map[string]int64
	parseJSON(t, first, &saved)
	require.Positive(t, saved["id"])
	require.Len(t, events, 1)
	event := <-events
	require.Equal(t, saved["id"], event.ID)
	require.True(t, event.HasSnapshot)
	require.Equal(t, model.EventSourceAI, event.Source)
	require.Equal(t, aiIntrusionType, event.Type)
	require.Equal(t, occurredAt, event.StartedAt)
	require.Contains(t, event.Message, "person")

	replay := post("Bearer "+workerToken, body)
	require.Equal(t, http.StatusOK, replay.Code)
	var repeated map[string]int64
	parseJSON(t, replay, &repeated)
	require.Equal(t, saved, repeated)
	require.Empty(t, events)

	idURL := "/api/events/" + toString(saved["id"])
	res := doRequest(t, router, http.MethodGet, idURL, nil, "reader", "reader-password")
	require.Equal(t, http.StatusOK, res.Code)
	var persisted model.Event
	parseJSON(t, res, &persisted)
	require.True(t, persisted.HasSnapshot)
	expected, err := json.Marshal(alarm.aiAlarmMetadata)
	require.NoError(t, err)
	require.JSONEq(t, string(expected), persisted.Metadata)

	snapshotURL := idURL + "/snapshot"
	res = doRequest(t, router, http.MethodGet, snapshotURL, nil, "", "")
	require.Equal(t, http.StatusUnauthorized, res.Code)
	res = doRequest(t, router, http.MethodGet, snapshotURL, nil, "reader", "reader-password")
	require.Equal(t, http.StatusOK, res.Code)
	require.Equal(t, "image/jpeg", res.Header().Get("Content-Type"))
	require.Equal(t, jpegData.Bytes(), res.Body.Bytes())

	res = doRequest(t, router, http.MethodDelete, idURL, nil, "reader", "reader-password")
	require.Equal(t, http.StatusOK, res.Code)
	res = doRequest(t, router, http.MethodGet, snapshotURL, nil, "reader", "reader-password")
	require.Equal(t, http.StatusNotFound, res.Code)
}

func TestAIAlarmIngestDisabledWithoutToken(t *testing.T) {
	t.Setenv(aiAlarmTokenEnv, "")
	db, store := setupTestDB(t)
	router := TestHandler(db, store).Routes()
	res := doRequest(t, router, http.MethodPost, "/api/ai/alarms", nil, "", "")
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
}
