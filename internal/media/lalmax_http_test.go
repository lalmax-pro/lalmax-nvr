package media

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/logic"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestGroupToStreamInfoAudioOnlyCustomizePublisherActive(t *testing.T) {
	pub := logic.NewCustomizePubSessionContext("voip_audio")
	defer pub.Dispose()
	// Use lal's actual statistics representation: audio publishers have no video FPS.
	data, err := json.Marshal(base.StatGroup{
		StreamName: "voip_audio", AudioCodec: "OPUS", StatPub: base.Session2StatPub(pub),
	})
	require.NoError(t, err)
	var group groupPayload
	require.NoError(t, json.Unmarshal(data, &group))
	info := groupToStreamInfo(group)
	require.True(t, info.Active)
	require.Equal(t, "OPUS", info.AudioCodec)
	require.Zero(t, info.InFPS)
	require.NotNil(t, info.Publisher)
	require.Equal(t, pub.UniqueKey(), info.Publisher.SessionID)
	require.Equal(t, "CUSTOMIZE", info.Publisher.Protocol)
}

func TestGroupToStreamInfoRuntimeStats(t *testing.T) {
	t.Parallel()

	info := groupToStreamInfo(groupPayload{
		StreamName: "cam1",
		AppName:    "live",
		Pub:        sessionPayload{SessionID: "pub-1", Protocol: "RTMP", BitrateKbits: 3200, ReadBitrateKbits: 3180, WriteBitrateKbits: 12},
		Subs: []sessionPayload{
			{SessionID: "sub-1", Protocol: "FLV", Remote: "127.0.0.1:10001", BitrateKbits: 3100, WriteBitrateKbits: 3090},
			{SessionID: "sub-2", Protocol: "HLS", Remote: "127.0.0.1:10002", BitrateKbits: 2800, WriteBitrateKbits: 2790},
		},
		FPS: []struct {
			UnixSec int64   `json:"unix_sec"`
			V       float64 `json:"v"`
			Value   float64 `json:"value"`
			Num     float64 `json:"num"`
			FPS     float64 `json:"fps"`
		}{
			{UnixSec: 1000, V: 30},
			{UnixSec: 1001, V: 29},
			{UnixSec: 1002, V: 31},
		},
	})

	require.True(t, info.Active)
	require.NotNil(t, info.Publisher)
	require.Equal(t, 3200, info.Publisher.BitrateKbits)
	require.Equal(t, 3180, info.Publisher.ReadBitrateKbits)
	require.Len(t, info.Subscribers, 2)
	require.Equal(t, 3100, info.Subscribers[0].BitrateKbits)
	require.Equal(t, 3090, info.Subscribers[0].WriteBitrateKbits)
	require.InDelta(t, 30.0, info.InFPS, 0.01)
	require.Equal(t, time.Unix(1002, 0), info.LastFrameTime)
}

func TestGroupToStreamInfo_PullSessionActive(t *testing.T) {
	t.Parallel()

	// Simulate a relay pull stream where pub is empty but pull is active
	info := groupToStreamInfo(groupPayload{
		StreamName: "cam-onvif",
		AppName:    "live",
		Pub:        sessionPayload{}, // Empty pub for pull streams
		Pull:       sessionPayload{SessionID: "RTSPPULL1", Protocol: "RTSP", Remote: "192.168.1.100:554", BitrateKbits: 690, ReadBitrateKbits: 690},
		FPS: []struct {
			UnixSec int64   `json:"unix_sec"`
			V       float64 `json:"v"`
			Value   float64 `json:"value"`
			Num     float64 `json:"num"`
			FPS     float64 `json:"fps"`
		}{
			{UnixSec: 1000, V: 15},
		},
	})

	require.True(t, info.Active, "stream with active pull session should be Active=true")
	require.NotNil(t, info.Publisher)
	require.Equal(t, "RTSPPULL1", info.Publisher.SessionID)
	require.Equal(t, "RTSP", info.Publisher.Protocol)
	require.Equal(t, 690, info.Publisher.BitrateKbits)
	require.InDelta(t, 15.0, info.InFPS, 0.01)
}

func TestGroupToStreamInfo_InactiveStream(t *testing.T) {
	t.Parallel()

	// Simulate an inactive stream where both pub and pull are empty
	info := groupToStreamInfo(groupPayload{
		StreamName: "cam-idle",
		AppName:    "live",
		Pub:        sessionPayload{},
		Pull:       sessionPayload{},
	})

	require.False(t, info.Active, "stream with no pub or pull session should be Active=false")
	require.Nil(t, info.Publisher)
}

func TestGroupToStreamInfo_CustomizePublishWithRecentFramesActive(t *testing.T) {
	t.Parallel()

	info := groupToStreamInfo(groupPayload{
		StreamName: "iptv-channel",
		VideoCodec: "H264",
		FPS: []struct {
			UnixSec int64   `json:"unix_sec"`
			V       float64 `json:"v"`
			Value   float64 `json:"value"`
			Num     float64 `json:"num"`
			FPS     float64 `json:"fps"`
		}{{UnixSec: time.Now().Unix(), FPS: 25}},
	})

	require.True(t, info.Active)
	require.Equal(t, "customize", info.Publisher.Protocol)
	require.InDelta(t, 25.0, info.InFPS, 0.01)
}

func TestGroupToStreamInfo_OmitsInternalRecorder(t *testing.T) {
	t.Parallel()

	info := groupToStreamInfo(groupPayload{
		StreamName: "cam1",
		AppName:    "live",
		Pub:        sessionPayload{SessionID: "pub-1", Protocol: "RTSP"},
		Subs: []sessionPayload{
			{SessionID: "nvr-record-cam1-1", Protocol: "NVR-RECORD", Remote: "in-process"},
			{SessionID: "sub-hls", Protocol: "HLS", Remote: "10.0.0.2"},
		},
	})
	require.Len(t, info.Subscribers, 1)
	require.Equal(t, "HLS", info.Subscribers[0].Protocol)
	require.Equal(t, "sub-hls", info.Subscribers[0].SessionID)
}

func TestLalmaxHTTPBuildPlayURL_WSFLV(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:8080",
		PublicURL: "https://stream.example.com",
		HTTPPort:  8080,
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "ws-flv",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "ws-flv", playURL.Protocol)
	require.Equal(t, "wss://stream.example.com:8080/live/cam1.flv", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_HLS(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:1290",
		PublicURL: "http://127.0.0.1:1290",
		HTTPPort:  8080,
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "hls",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "hls", playURL.Protocol)
	require.Equal(t, "http://127.0.0.1:8080/hls/cam1.m3u8", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_LLHLS(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:1290",
		PublicURL: "http://127.0.0.1:1290",
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "ll-hls",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "ll-hls", playURL.Protocol)
	require.Equal(t, "http://127.0.0.1:1290/live/hls/cam1/index.m3u8?app_name=live&ll-hls=1", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_RTMP(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:1290",
		PublicURL: "http://127.0.0.1:1290",
		RTMPPort:  1935,
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "rtmp",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "rtmp", playURL.Protocol)
	require.Equal(t, "rtmp://127.0.0.1:1935/live/cam1", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_RTSP(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:1290",
		PublicURL: "http://127.0.0.1:1290",
		RTSPPort:  5544,
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "rtsp",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "rtsp", playURL.Protocol)
	require.Equal(t, "rtsp://127.0.0.1:5544/live/cam1", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_RTSPDefaultPort(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:12090",
		PublicURL: "http://nvr.example.com:12090",
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "rtsp",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "rtsp://nvr.example.com:15544/live/cam1", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_WHIP(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:12090",
		PublicURL: "http://nvr.example.com:12090",
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "front-door",
		Protocol: "whip",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "whip", playURL.Protocol)
	require.Equal(t, "http://nvr.example.com:12090/webrtc/whip?streamid=front-door", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_FLV(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:1290",
		PublicURL: "http://127.0.0.1:1290",
		HTTPPort:  8080,
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "flv",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "flv", playURL.Protocol)
	require.Equal(t, "http://127.0.0.1:8080/live/cam1.flv", playURL.URL)
}

func TestLalmaxHTTPBuildPlayURL_WebRTC(t *testing.T) {
	t.Parallel()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{
		BaseURL:   "http://127.0.0.1:1290",
		PublicURL: "http://127.0.0.1:1290",
	})
	require.NoError(t, err)

	playURL, err := engine.BuildPlayURL(context.Background(), PlayURLRequest{
		StreamID: "cam1",
		AppName:  "live",
		Protocol: "webrtc",
	})
	require.NoError(t, err)
	require.NotNil(t, playURL)
	require.Equal(t, "whep", playURL.Protocol)
	require.Equal(t, "http://127.0.0.1:1290/webrtc/whep?app_name=live&streamid=cam1", playURL.URL)
}

func TestLalmaxHTTP_GetStream_GroupNotFound(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/stat/group", r.URL.Path)
		require.Equal(t, "34020000001320000001:34020000001320000001", r.URL.Query().Get("stream_name"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code": 1001,
			"desp":       "group not found",
			"data":       nil,
		})
	}))
	t.Cleanup(srv.Close)

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{BaseURL: srv.URL})
	require.NoError(t, err)

	info, err := engine.GetStream(context.Background(), "34020000001320000001:34020000001320000001")
	require.NoError(t, err)
	require.Nil(t, info)
}

func TestLalmaxHTTPClientPropagatesTraceAndDoesNotRecordQuery(t *testing.T) {
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})

	var traceparent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent = r.Header.Get("traceparent")
		_, _ = w.Write([]byte(`{"error_code":1001,"desp":"group not found","data":{}}`))
	}))
	defer server.Close()

	engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{BaseURL: server.URL})
	require.NoError(t, err)
	ctx, parent := observability.StartBusinessSpan(context.Background(), "media.lookup")
	_, err = engine.GetStream(ctx, "private-stream-name")
	require.NoError(t, err)
	parent.End()

	spans := recorder.Ended()
	require.GreaterOrEqual(t, len(spans), 2)
	var clientSpan sdktrace.ReadOnlySpan
	for _, span := range spans {
		if span.Name() == "HTTP GET" {
			clientSpan = span
			break
		}
	}
	require.Equal(t, parent.SpanContext().TraceID().String(), clientSpan.SpanContext().TraceID().String())
	require.Contains(t, traceparent, parent.SpanContext().TraceID().String())
	for _, attr := range clientSpan.Attributes() {
		require.NotEqual(t, "private-stream-name", attr.Value.AsString(), "client spans must not capture query values")
	}
}

func TestIsLalGroupNotFound(t *testing.T) {
	t.Parallel()
	require.True(t, isLalGroupNotFound(fmt.Errorf("lalmax error 1001: group not found")))
	require.False(t, isLalGroupNotFound(fmt.Errorf("lalmax error 2002: listen fail")))
	require.False(t, isLalGroupNotFound(nil))
}

func TestRTPStopRecognizesOnlyExactMediaNotFoundCode(t *testing.T) {
	for _, tc := range []struct {
		code int
		wantNotFound bool
	}{
		{0, false}, {1001, false}, {1003, true}, {1004, false}, {2002, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/ctrl/stop_rtp_pub" ||
				r.URL.Query().Get("session_id") != "old-receiver" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error_code": tc.code, "desp": "rtp pub session not found", "data": nil,
			})
		}))
		engine, err := NewLalmaxHTTP(LalmaxHTTPConfig{BaseURL: srv.URL})
		require.NoError(t, err)
		err = engine.StopRTPReceive(context.Background(), "old-receiver")
		require.Equal(t, tc.wantNotFound, IsRTPReceiveSessionNotFound(err))
		if tc.code == 0 {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
			var typed *LalmaxAPIError
			require.ErrorAs(t, err, &typed)
			require.Equal(t, tc.code, typed.Code)
		}
		srv.Close()
	}
	require.False(t, IsRTPReceiveSessionNotFound(fmt.Errorf("lalmax error 1003: rtp pub session not found")))
	require.False(t, IsRTPReceiveSessionNotFound(fmt.Errorf("backend unavailable: %w", context.DeadlineExceeded)))
}

func TestGroupToStreamInfoAudioTranscode(t *testing.T) {
	var group groupPayload
	require.NoError(t, json.Unmarshal([]byte(`{"stream_name":"one","audio_transcode":{"input_codec":"PCMU","output_codec":"AAC","readers":8,"encoders":1,"source_av_offset_ms":0,"errors":2}}`), &group))
	stats := groupToStreamInfo(group).AudioTranscode
	require.NotNil(t, stats)
	require.Equal(t, "PCMU", stats.InputCodec)
	require.Equal(t, "AAC", stats.OutputCodec)
	require.Equal(t, 8, stats.Readers)
	require.Equal(t, 1, stats.Encoders)
	require.Equal(t, uint64(2), stats.Errors)
	require.NotNil(t, stats.SourceAVOffsetMS)
	require.Zero(t, *stats.SourceAVOffsetMS)
	require.Nil(t, groupToStreamInfo(groupPayload{}).AudioTranscode)
}
