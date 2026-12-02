package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/stretchr/testify/require"
)

func TestTrafficHistoryRetainsOneDayAndBuckets(t *testing.T) {
	history := &trafficHistory{}
	base := time.Now().Unix()
	base -= base % 5
	for i := 0; i < trafficHistoryCap+3; i++ {
		history.add(trafficSnapshot{Sample: &trafficSample{Timestamp: base - int64(trafficHistoryCap-i)*5, InKbps: int64(i)}}, nil)
	}
	if history.count != trafficHistoryCap {
		t.Fatalf("count=%d", history.count)
	}
	all := history.since(base-86400, 5)
	if len(all) != trafficHistoryCap {
		t.Fatalf("samples=%d want %d", len(all), trafficHistoryCap)
	}
	recent := history.since(base-60, 30)
	if len(recent) < 2 || len(recent) > 4 {
		t.Fatalf("30-second buckets=%d", len(recent))
	}
	for i := 1; i < len(recent); i++ {
		if recent[i].Timestamp <= recent[i-1].Timestamp {
			t.Fatal("not chronological")
		}
	}
}

func TestTrafficHistoryCountsReportedAndMissingMediaRates(t *testing.T) {
	h := &Handler{trafficHistory: &trafficHistory{}}
	h.sampleTrafficHistory([]media.StreamInfo{
		{StreamID: "a/stream0", Active: true, Publisher: &media.SessionInfo{ReadBitrateKbits: 2000},
			Subscribers: []media.SessionInfo{{WriteBitrateKbits: 1100}, {Protocol: "nvr-record", SessionID: "nvr-record-1"}}},
		{StreamID: "b/stream0", Active: true, Publisher: &media.SessionInfo{},
			Subscribers: []media.SessionInfo{{WriteBitrateKbits: 900}, {}}},
	}, 123456)
	samples := h.trafficHistory.since(123456, 5)
	if len(samples) != 1 {
		t.Fatalf("samples=%d", len(samples))
	}
	s := samples[0]
	if s.InKbps != 2000 || s.OutKbps != 2000 || s.Publishers != 2 || s.Subscribers != 3 || s.UnknownIn != 1 || s.UnknownOut != 1 {
		t.Fatalf("sample=%+v", s)
	}
}

func TestTrafficCurrentAndHistoryThroughRoutes(t *testing.T) {
	streams := []media.StreamInfo{
		{
			StreamID: "front", AppName: "live", Active: true,
			Publisher: &media.SessionInfo{SessionID: "front-pub", Protocol: " RTSP ", ReadBitrateKbits: 2048},
			Subscribers: []media.SessionInfo{
				{SessionID: "flv-a", Protocol: "HTTP-FLV", WriteBitrateKbits: 1024},
				{SessionID: "idle-a", Protocol: "WHEP", WroteBytesSum: 4096},
				{SessionID: "nvr-record-front", WriteBitrateKbits: 4096},
			},
		},
		{StreamID: "waiting", Subscribers: []media.SessionInfo{{SessionID: "waiting-a", BitrateKbits: 99}}},
		{StreamID: "idle"},
		{
			StreamID: "private", Active: true,
			Publisher:   &media.SessionInfo{ReadBitrateKbits: 4096},
			Subscribers: []media.SessionInfo{{WriteBitrateKbits: 4096}},
		},
	}
	h := NewHandler(nil, nil, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetInternalMediaStreamCheck(func(id string) bool { return id == "private" })
	h.SetMediaEngine(&stubMediaEngine{streams: streams})
	router := h.Routes()
	get := func(path string, dest any) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), dest))
	}

	var current trafficSnapshot
	get("/api/metrics/traffic/current", &current)
	require.Nil(t, current.Sample)
	require.Equal(t, []trafficStream{}, current.Streams)
	require.Equal(t, []trafficProtocol{}, current.Protocols)

	h.sampleTrafficHistory(streams, time.Now().Add(-5*time.Second).Unix())
	get("/api/metrics/traffic/current", &current)
	require.Equal(t, 2, current.Sample.UnknownOut)
	require.Equal(t, "whep", current.Protocols[3].Protocol)
	require.Nil(t, current.Protocols[3].OutKbps, "an initial zero rate has no established counter baseline")

	h.sampleStreamMetrics(context.Background())
	get("/api/metrics/traffic/current", &current)
	require.Equal(t, int64(2048), current.Sample.InKbps)
	require.Equal(t, int64(1024), current.Sample.OutKbps)
	require.Equal(t, trafficCounts{Publishers: 1, Subscribers: 3, UnknownOut: 1}, current.Sample.trafficCounts)
	require.Len(t, current.Streams, 2)
	require.Equal(t, "front", current.Streams[0].StreamID)
	require.Equal(t, "live", current.Streams[0].AppName)
	require.Equal(t, "waiting", current.Streams[1].StreamID)
	require.Nil(t, current.Streams[1].OutKbps, "aggregate bitrate cannot establish a directional rate")
	require.Len(t, current.Protocols, 4)
	require.Equal(t, "rtsp", current.Protocols[1].Protocol)
	require.Equal(t, "unknown", current.Protocols[2].Protocol)
	require.Equal(t, "whep", current.Protocols[3].Protocol)
	require.Equal(t, new(int64), current.Protocols[3].OutKbps, "a stable directional byte count indicates measured zero")

	var history []trafficSample
	get("/api/metrics/traffic/history?period=5m", &history)
	require.Len(t, history, 2)
	require.Equal(t, *current.Sample, history[1])
}
