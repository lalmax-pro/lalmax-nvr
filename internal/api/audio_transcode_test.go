package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/stretchr/testify/require"
)

func TestSettingsAudioTranscode(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	db, store := setupTestDB(t)
	defer db.Close()
	cfg := &config.Config{}
	h := newHandlerWithConfig(db, store, cfg)
	h.configPath = filepath.Join(t.TempDir(), "config.yaml")
	routes := h.Routes()
	get := func() bool {
		rr := doRequest(t, routes, "GET", "/api/settings", nil, "", "")
		require.Equal(t, 200, rr.Code)
		var result struct{ Media map[string]bool }
		parseJSON(t, rr, &result)
		require.Contains(t, result.Media, "audio_transcode")
		return result.Media["audio_transcode"]
	}
	put := func(body string) int {
		return doRequest(t, routes, "PUT", "/api/settings", strings.NewReader(body), "", "").Code
	}
	require.False(t, get())
	require.Equal(t, 200, put(`{"media":{"audio_transcode":true}}`))
	require.True(t, get())
	require.True(t, audiopipe.Enabled())
	data, err := os.ReadFile(h.configPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "audio_transcode: true")
	require.Equal(t, 200, put("{}"))
	require.True(t, get())
	require.Equal(t, 400, put(`{"media":{"audio_transcode":false},"cleanup":{"retention_days":0}}`))
	require.True(t, get())
	savedPath := h.configPath
	h.configPath = ""
	require.Equal(t, 500, put(`{"media":{"audio_transcode":false}}`))
	require.True(t, get())
	require.True(t, audiopipe.Enabled())
	h.configPath = savedPath
	require.Equal(t, 200, put(`{"media":{"audio_transcode":false}}`))
	require.False(t, get())
	require.False(t, audiopipe.Enabled())
}
