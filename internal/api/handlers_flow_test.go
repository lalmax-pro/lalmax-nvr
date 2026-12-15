package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestCameraFlowReportsIndependentMediaAndSourceStates(t *testing.T) {
	h, engine := newCreatedStreamHarness(t, &config.Config{})
	seedBoundCamera(t, h.db, "cam-flow", "Flow camera", "rtsp", "h264")
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	h.store = store
	obs := store.BeginWriter("cam-flow", "cam-flow", "flv")
	obs.Mark("waiting_keyframe", "")
	subID := media.SubStreamID("cam-flow")
	engine.streamsByID = map[string]*media.StreamInfo{
		"cam-flow": {
			Active: true,
			Subscribers: []media.SessionInfo{
				{SessionID: "play-1", Protocol: " WebRTC "},
				{SessionID: "nvr-record-1", Protocol: "nvr-record"},
			},
		},
		subID: {Active: true},
	}
	router := h.Routes()
	response := doRequest(t, router, http.MethodGet, "/api/cameras/cam-flow/flow", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "last_frame_age_s")
	var flow flowCameraResponse
	parseJSON(t, response, &flow)
	require.Equal(t, "media", flow.Path)
	require.Equal(t, "cam-flow", flow.StreamID)
	require.Equal(t, "cam-flow", flow.Recording.CommittedStream)
	require.NotNil(t, flow.Recording.Progress)
	require.Equal(t, "waiting_keyframe", flow.Recording.Progress.Phase)
	require.Empty(t, flow.Recording.Progress.FirstIndexed)
	require.Equal(t, "active", flow.Media)
	require.Equal(t, "unknown", flow.Source.Status)
	require.Equal(t, map[string]int{"webrtc": 1}, flow.Viewers)
	require.Equal(t, flowSubstream{Active: true, StreamID: subID, Status: "active"}, flow.Substream)

	h.SetGroupStreamSource(flowTestWriter{})
	request := httptest.NewRequest(http.MethodGet, "/api/cameras/cam-flow/flow", nil)
	cam, err := h.db.GetCamera(request.Context(), "cam-flow")
	require.NoError(t, err)
	require.NotNil(t, cam)
	cam.RecordingPaused = true
	flow = h.buildFlow(request, cam, map[string]model.RecorderStatus{cam.ID: model.StatusPaused})
	require.False(t, flow.Recording.Paused)
	require.Equal(t, "writing", flow.Recording.Status)

	engine.getErr = errors.New("engine unavailable")
	response = doRequest(t, router, http.MethodGet, "/api/cameras/cam-flow/flow", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var unavailable flowCameraResponse
	parseJSON(t, response, &unavailable)
	require.Equal(t, "unknown", unavailable.Media)
	require.Nil(t, unavailable.Engine)
}

func TestStreamFlowStandaloneLiveAndHistorical(t *testing.T) {
	h, engine := newCreatedStreamHarness(t, &config.Config{})
	id := "live/standalone"
	engine.streamsByID = map[string]*media.StreamInfo{
		id: {
			StreamID: id, Active: true, VideoCodec: "H264", InFPS: 25,
			Publisher: &media.SessionInfo{Protocol: "RTMP", SessionID: "pub-1", Remote: "192.0.2.25:1935"},
			Subscribers: []media.SessionInfo{
				{Protocol: "FLV", SessionID: "viewer-1"},
				{Protocol: "nvr-record", SessionID: "nvr-record-1"},
			},
		},
	}
	router := h.Routes()
	path := "/api/streams/live%2Fstandalone/flow"
	response := doRequest(t, router, http.MethodGet, path, nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var flow flowCameraResponse
	parseJSON(t, response, &flow)
	require.Equal(t, id, flow.StreamID)
	require.Empty(t, flow.CameraID)
	require.Equal(t, "media", flow.Path)
	require.Equal(t, "active", flow.Media)
	require.Equal(t, "RTMP", flow.Protocol)
	require.Equal(t, "192.0.2.25:1935", flow.Source.URLHost)
	require.Equal(t, map[string]int{"flv": 1}, flow.Viewers)
	require.Equal(t, 25.0, flow.Engine.FPS)

	h.SetInternalMediaStreamCheck(func(streamID string) bool { return streamID == id })
	response = doRequest(t, router, http.MethodGet, path, nil, "admin", "pass")
	require.Equal(t, http.StatusNotFound, response.Code)
	h.SetInternalMediaStreamCheck(nil)

	delete(engine.streamsByID, id)
	require.NoError(t, h.db.(*storage.DB).InsertStreamHistory(context.Background(), &storage.StreamHistory{
		StreamID: id, AppName: "live", Protocol: "RTMP", SessionID: "pub-1", StartedAt: time.Now(),
	}))
	response = doRequest(t, router, http.MethodGet, path, nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var idle flowCameraResponse
	parseJSON(t, response, &idle)
	require.Equal(t, "idle", idle.Media)
	require.Equal(t, "idle", idle.Source.Status)
	require.Equal(t, "RTMP", idle.Protocol)
	require.Nil(t, idle.Engine)
}

func TestStreamFlowPreservesUnknownForConfiguredStream(t *testing.T) {
	h, engine := newCreatedStreamHarness(t, &config.Config{})
	id := "standalone-pull"
	ctx := context.Background()
	require.NoError(t, h.db.InsertCreatedStream(ctx, storage.CreatedStream{
		StreamID: id, Name: "Remote input", InputMode: storage.CreatedStreamPull,
		SourceURL: "rtsp://user:password@192.0.2.42:554/live?token=secret",
	}))
	require.NoError(t, h.db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{
		ID: "plan-flow", StreamID: id, Name: "Record remote input", Mode: storage.RecordingModeContinuous, Enabled: true,
	}))
	planner := recorder.NewRecordingPlanner(h.db.(*storage.DB))
	require.NoError(t, planner.Refresh(ctx))
	h.SetRecordingPlanner(planner)
	engine.getErr = errors.New("media engine is unreachable")
	router := h.Routes()
	response := doRequest(t, router, http.MethodGet, "/api/streams/standalone-pull/flow", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "secret")
	require.NotContains(t, response.Body.String(), "password")
	var flow flowCameraResponse
	parseJSON(t, response, &flow)
	require.Equal(t, "unknown", flow.Media)
	require.Equal(t, "unknown", flow.Source.Status)
	require.Equal(t, "unknown", flow.Recording.Status)
	require.Equal(t, "rtsp", flow.Protocol)
	require.Equal(t, "192.0.2.42:554", flow.Source.URLHost)

	engine.getErr = nil
	response = doRequest(t, router, http.MethodGet, "/api/streams/standalone-pull/flow", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var idle flowCameraResponse
	parseJSON(t, response, &idle)
	require.Equal(t, "idle", idle.Media)
	require.Equal(t, "waiting", idle.Recording.Status)
}

func TestStreamFlowUsesBoundCameraAndHidesProtectedSubstream(t *testing.T) {
	h, engine := newCreatedStreamHarness(t, &config.Config{})
	id := "bound:channel"
	camID := "flow-camera"
	require.NoError(t, h.db.UpsertCamera(context.Background(), camID, "Lobby", "rtsp", "h264", "rtsp://192.0.2.25/live", "", "", true, "", "", ""))
	bindTestStream(t, h.db, id, camID)
	subID := media.SubStreamID(id)
	engine.streamsByID = map[string]*media.StreamInfo{
		id:    {StreamID: id, Active: true, VideoCodec: "H264", Publisher: &media.SessionInfo{Protocol: "RTSP"}},
		subID: {StreamID: subID, Active: true},
	}
	h.SetInternalMediaStreamCheck(func(streamID string) bool { return streamID == subID })
	response := doRequest(t, h.Routes(), http.MethodGet, "/api/streams/bound%3Achannel/flow", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var flow flowCameraResponse
	parseJSON(t, response, &flow)
	require.Equal(t, id, flow.StreamID)
	require.Equal(t, camID, flow.CameraID)
	require.Equal(t, "Lobby", flow.Name)
	require.Equal(t, "active", flow.Media)
	require.Equal(t, "192.0.2.25", flow.Source.URLHost)
	require.Empty(t, flow.Substream.StreamID)
}

func TestStreamFlowOmitsCameraForPreviousInput(t *testing.T) {
	h, engine := newCreatedStreamHarness(t, &config.Config{})
	camID := "flow-device"
	seedBoundCamera(t, h.db, camID, "Lobby", "rtsp", "h264")
	bindTestStream(t, h.db, "other-input", camID)
	older := "other-input"
	if h.cameraIngestStreamID(context.Background(), camID) == older {
		older = camID
	}
	engine.streamsByID = map[string]*media.StreamInfo{older: {StreamID: older, Active: true}}
	response := doRequest(t, h.Routes(), http.MethodGet, "/api/streams/"+older+"/flow", nil, "admin", "pass")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var flow flowCameraResponse
	parseJSON(t, response, &flow)
	require.Equal(t, older, flow.StreamID)
	require.Empty(t, flow.CameraID)
	require.Equal(t, "active", flow.Media)
}

type flowTestWriter struct{ api3GroupSource }

func (flowTestWriter) State(string) (bool, bool) { return true, true }

func TestCameraFlowRecordingUsesRuntimeStatus(t *testing.T) {
	h := &Handler{}
	r := httptest.NewRequest(http.MethodGet, "/api/cameras/capture/flow", nil)
	cam := &storage.CameraRow{ID: "capture", Enabled: true, Protocol: "http", Encoding: "jpeg", URL: "http://user:password@capture.example?token=secret"}
	for _, tc := range []struct {
		status model.RecorderStatus
		want   string
	}{
		{model.StatusRecording, "writing"},
		{model.StatusStopped, "idle"},
		{model.StatusReconnecting, "reconnecting"},
		{model.StatusError, "error"},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			flow := h.buildFlow(r, cam, map[string]model.RecorderStatus{cam.ID: tc.status})
			require.Equal(t, "direct", flow.Path)
			require.Equal(t, "capture.example", flow.Source.URLHost)
			require.Equal(t, tc.want, flow.Recording.Status)
			require.Nil(t, flow.Engine)
		})
	}
	require.Equal(t, "paused", cameraFlowRecordingStatus(model.StatusRecording, true, "media", "active"))
	require.Equal(t, "waiting", cameraFlowRecordingStatus(model.StatusRecording, false, "media", "idle"))
}
