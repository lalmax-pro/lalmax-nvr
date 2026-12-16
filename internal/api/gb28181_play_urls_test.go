package api

import (
	"net/url"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/stretchr/testify/require"
)

func TestGB28181PlaybackURLsUseCustomPublisherApp(t *testing.T) {
	engine, err := media.NewLalmaxHTTP(media.LalmaxHTTPConfig{BaseURL: "http://127.0.0.1:8080"})
	require.NoError(t, err)
	h := &Handler{mediaEngine: engine}
	urls := make(map[string]*url.URL)
	for _, entry := range h.buildGB28181PlayURLs(t.Context(), "gb-playback") {
		u, err := url.Parse(entry["url"])
		require.NoError(t, err)
		urls[entry["protocol"]] = u
	}
	for _, protocol := range []string{"fmp4", "ll-hls", "webrtc"} {
		require.Contains(t, urls, protocol)
		require.Equal(t, "live", urls[protocol].Query().Get("app_name"), protocol)
	}
	for _, protocol := range []string{"rtmp", "rtsp", "flv", "ws-flv"} {
		require.Contains(t, urls, protocol)
		require.Equal(t, "/live/gb-playback", strings.TrimSuffix(urls[protocol].Path, ".flv"), protocol)
	}
}
