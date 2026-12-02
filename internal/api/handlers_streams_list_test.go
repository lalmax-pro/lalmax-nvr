package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestStreamDisplayName_PrefersExplicitName(t *testing.T) {
	require.Equal(t, "会议室", streamDisplayName(streamSummary{StreamID: "room-1", Name: "会议室"}))
	require.Equal(t, "Front Door", streamDisplayName(streamSummary{StreamID: "cam-1", CameraName: "Front Door", Managed: true}))
	require.Equal(t, "obs-1", streamDisplayName(streamSummary{StreamID: "obs-1"}))
}

func TestFilterStreamSummaries_SearchByCameraName(t *testing.T) {
	items := []streamSummary{
		{StreamID: "cam-1", CameraName: "Front Door", Managed: true},
		{StreamID: "obs-room", Managed: false},
	}

	filtered := filterStreamSummaries(items, "front", nil, nil, "")
	require.Len(t, filtered, 1)
	require.Equal(t, "cam-1", filtered[0].StreamID)
}

func TestFilterStreamSummaries_ManagedOnly(t *testing.T) {
	items := []streamSummary{
		{StreamID: "cam-1", Managed: true},
		{StreamID: "obs-room", Managed: false},
	}

	managed := true
	filtered := filterStreamSummaries(items, "", &managed, nil, "")
	require.Len(t, filtered, 1)
	require.True(t, filtered[0].Managed)
}

func TestPaginateStreamSummaries(t *testing.T) {
	items := []streamSummary{
		{StreamID: "a"},
		{StreamID: "b"},
		{StreamID: "c"},
	}

	page, total := paginateStreamSummaries(items, 2, 1)
	require.Equal(t, 3, total)
	require.Len(t, page, 2)
	require.Equal(t, "b", page[0].StreamID)
	require.Equal(t, "c", page[1].StreamID)
}

func TestParseStreamListParams(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/streams?q=lobby&managed=true&active=false&status=offline&limit=5&offset=10", nil)
	search, managedFilter, activeFilter, statusFilter, limit, offset := parseStreamListParams(req)

	require.Equal(t, "lobby", search)
	require.NotNil(t, managedFilter)
	require.True(t, *managedFilter)
	require.NotNil(t, activeFilter)
	require.False(t, *activeFilter)
	require.Equal(t, streamOffline, statusFilter)
	require.Equal(t, 5, limit)
	require.Equal(t, 10, offset)
}

func TestFilterStreamSummaries_ActiveBeforePagination(t *testing.T) {
	items := []streamSummary{
		{StreamID: "live-lobby", Name: "Lobby", Managed: true, Active: true},
		{StreamID: "idle-lobby", Name: "Lobby", Managed: true},
		{StreamID: "idle-external", Name: "Lobby"},
	}
	managed, active := true, false
	page, total := paginateStreamSummaries(filterStreamSummaries(items, "lobby", &managed, &active, ""), 1, 0)
	require.Equal(t, 1, total)
	require.Len(t, page, 1)
	require.Equal(t, "idle-lobby", page[0].StreamID)
}

func TestStreamStatusConsistentAcrossListDetailAndFlow(t *testing.T) {
	db, store := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	for _, streamID := range []string{"push-new", "push-ended", "push-online"} {
		require.NoError(t, db.InsertCreatedStream(ctx, storage.CreatedStream{StreamID: streamID, InputMode: storage.CreatedStreamPush}))
	}
	// The closed session is older than the list's recent-history window.
	started := time.Now().Add(-2 * streamIdleHistoryMaxAge)
	require.NoError(t, db.InsertStreamHistory(ctx, &storage.StreamHistory{
		StreamID: "push-ended", AppName: "live", Protocol: "RTMP", SessionID: "ended", StartedAt: started,
	}))
	require.NoError(t, db.FinishStreamHistory(ctx, "push-ended", "ended", started.Add(time.Hour), "publisher_stopped", "", 0, 0))
	recentlyEnded := time.Now().Add(-time.Minute)
	require.NoError(t, db.InsertStreamHistory(ctx, &storage.StreamHistory{
		StreamID: "long-running-source", AppName: "live", Protocol: "RTMP", SessionID: "long-running", StartedAt: started,
	}))
	require.NoError(t, db.FinishStreamHistory(ctx, "long-running-source", "long-running", recentlyEnded, "publisher_stopped", "", 0, 0))
	require.NoError(t, db.InsertStreamHistory(ctx, &storage.StreamHistory{
		StreamID: "gb-resumed:channel", AppName: "rtp", Protocol: "RTP", SessionID: "gb-old", StartedAt: started,
	}))
	require.NoError(t, db.FinishStreamHistory(ctx, "gb-resumed:channel", "gb-old", started.Add(time.Hour), "source_ended", "", 0, 0))
	require.NoError(t, db.UpsertCamera(ctx, "camera-gb", "GB camera", "gb28181", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "camera-gb", "gb-device:channel"))

	active := media.StreamInfo{
		StreamID: "push-online", AppName: "live", Active: true,
		Publisher: &media.SessionInfo{SessionID: "publishing", Protocol: "RTMP"},
	}
	gbPending := media.StreamInfo{
		StreamID: "gb-pending:channel", AppName: "rtp", Active: true,
		Publisher: &media.SessionInfo{SessionID: "rtp-pending", Protocol: "RTP"},
	}
	gbReady := media.StreamInfo{
		StreamID: "gb-ready:channel", AppName: "rtp", Active: true, LastFrameTime: time.Now(),
		Publisher: &media.SessionInfo{SessionID: "rtp-ready", Protocol: "RTP"},
	}
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&stubMediaEngine{
		streams: []media.StreamInfo{active, gbPending, gbReady},
		streamsByID: map[string]*media.StreamInfo{
			active.StreamID: &active, gbPending.StreamID: &gbPending, gbReady.StreamID: &gbReady,
		},
	})
	h.SetGB28181Server(&stubGB28181StreamStatus{playing: map[string]bool{
		"gb-device:channel": true, "gb-resumed:channel": true, gbPending.StreamID: true, gbReady.StreamID: true,
	}})
	routes := h.Routes()

	get := func(t *testing.T, path string, result any) {
		t.Helper()
		rr := doRequest(t, routes, http.MethodGet, path, nil, "admin", "pass")
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), result))
	}
	for _, tc := range []struct {
		streamID string
		status   streamStatus
		active   bool
	}{
		{"push-new", streamWaiting, false},
		{"push-ended", streamOffline, false},
		{"long-running-source", streamOffline, false},
		{"push-online", streamOnline, true},
		{"gb-device:channel", streamWaiting, true},
		{gbPending.StreamID, streamWaiting, true},
		{gbReady.StreamID, streamOnline, true},
	} {
		t.Run(tc.streamID, func(t *testing.T) {
			var list streamListResponse
			get(t, "/api/streams?q="+tc.streamID+"&status="+string(tc.status), &list)
			require.Len(t, list.Streams, 1)
			require.Equal(t, tc.status, list.Streams[0].Status)
			require.Equal(t, tc.active, list.Streams[0].Active)

			var detail streamSummary
			get(t, "/api/streams/"+tc.streamID, &detail)
			require.Equal(t, tc.status, detail.Status)
			require.Equal(t, tc.active, detail.Active)

			var flow flowCameraResponse
			get(t, "/api/streams/"+tc.streamID+"/flow", &flow)
			require.Equal(t, tc.status, flow.StreamStatus)
		})
	}
	var waitingLegacyActive streamListResponse
	get(t, "/api/streams?status=waiting&active=true", &waitingLegacyActive)
	require.Len(t, waitingLegacyActive.Streams, 2)
	require.Equal(t, "gb-device:channel", waitingLegacyActive.Streams[0].StreamID)
	require.Equal(t, gbPending.StreamID, waitingLegacyActive.Streams[1].StreamID)

	var resumed streamSummary
	get(t, "/api/streams/gb-resumed:channel", &resumed)
	require.True(t, resumed.Active)
	require.Equal(t, streamWaiting, resumed.Status)
	var resumedFlow flowCameraResponse
	get(t, "/api/streams/gb-resumed:channel/flow", &resumedFlow)
	require.Equal(t, streamWaiting, resumedFlow.StreamStatus)
}

func TestSessionStatusesFromInfo_OmitsInternalRecorder(t *testing.T) {
	t.Helper()
	t.Parallel()

	got := sessionStatusesFromInfo([]media.SessionInfo{
		{SessionID: "nvr-record-cam-1-1", Protocol: "NVR-RECORD", Remote: "in-process"},
		{SessionID: "sub-hls", Protocol: "hls", Remote: "10.0.0.2"},
	})
	require.Len(t, got, 1)
	require.Equal(t, "hls", got[0].Protocol)

	require.Nil(t, sessionStatusesFromInfo([]media.SessionInfo{
		{SessionID: "nvr-record-only", Protocol: "nvr-record"},
	}))
}
