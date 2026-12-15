package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
)

func TestTrafficHistoryFromHandlerSampler(t *testing.T) {
	h := NewHandler(nil, nil, func(next http.Handler) http.Handler { return next }, nil, nil, "", nil, nil)
	h.SetMediaEngine(&stubMediaEngine{streams: []media.StreamInfo{
		{StreamID: "test", Active: true, Publisher: &media.SessionInfo{ReadBitrateKbits: 1234}},
	}})
	h.sampleStreamMetrics(context.Background())

	rec := httptest.NewRecorder()
	h.handleTrafficHistory(rec, httptest.NewRequest(http.MethodGet, "/api/metrics/traffic/history?period=5m", nil))
	var points []trafficSample
	if err := json.Unmarshal(rec.Body.Bytes(), &points); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || len(points) != 1 || points[0].Publishers != 1 || points[0].InKbps != 1234 {
		t.Fatalf("history response: status=%d points=%+v", rec.Code, points)
	}
}
