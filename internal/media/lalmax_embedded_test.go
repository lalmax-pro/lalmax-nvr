package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
)

func TestPatchLalmaxHLSConfig_PreservesUnrelatedFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	initial := `{
  "lal": {
    "rtmp": {"enable": true, "addr": ":1935"},
    "hls": {"enable": true, "url_pattern": "/hls/", "fragment_duration_ms": 3000, "fragment_num": 6}
  },
  "lalmax": {
    "fmp4_config": {
      "http": {"enable": true},
      "hls": {"enable": true, "segment_count": 7, "segment_duration": 1, "part_duration": 200, "low_latency": true}
    }
  }
}`
	require.NoError(t, os.WriteFile(path, []byte(initial), 0o644))

	cfg := EmbeddedLalmaxConfig{
		HLSEnabled:            false,
		LalFragmentDurationMs: 4000,
		LalFragmentNum:        8,
		LalCleanupMode:        2,
		LalUseMemory:          true,
		LalmaxSegmentCount:    9,
		LalmaxSegmentDuration: 2,
		LalmaxPartDuration:    300,
	}
	require.NoError(t, patchLalmaxHLSConfig(path, cfg))

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(data, &parsed))

	lal := parsed["lal"].(map[string]any)
	rtmp := lal["rtmp"].(map[string]any)
	require.True(t, rtmp["enable"].(bool))
	require.Equal(t, ":1935", rtmp["addr"])

	hls := lal["hls"].(map[string]any)
	require.False(t, hls["enable"].(bool))
	require.Equal(t, "/hls/", hls["url_pattern"])
	require.Equal(t, float64(4000), hls["fragment_duration_ms"])
	require.Equal(t, float64(8), hls["fragment_num"])
	require.Equal(t, float64(2), hls["cleanup_mode"])
	require.True(t, hls["use_memory_as_disk_flag"].(bool))

	lalmax := parsed["lalmax"].(map[string]any)
	fmp4 := lalmax["fmp4_config"].(map[string]any)
	llHls := fmp4["hls"].(map[string]any)
	require.False(t, llHls["enable"].(bool))
	require.Equal(t, float64(9), llHls["segment_count"])
	require.Equal(t, float64(2), llHls["segment_duration"])
	require.Equal(t, float64(300), llHls["part_duration"])
	require.True(t, llHls["low_latency"].(bool))
}

func TestLoadEmbeddedLalmaxConfig_SyncsProtocolSettingsForExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")

	raw, err := embeddedConfigJSON(EmbeddedLalmaxConfig{
		RTMPPort:    1935,
		RTMPEnabled: false,
		SRTPort:     9000,
		SRTEnabled:  false,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o644))

	_, err = loadEmbeddedLalmaxConfig(EmbeddedLalmaxConfig{
		ConfigPath:  path,
		RTMPPort:    1936,
		RTMPListenAddr: "127.0.0.1:1936",
		RTMPEnabled: true,
		SRTPort:     9001,
		SRTEnabled:  true,
	})
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(data, &parsed))

	lal := parsed["lal"].(map[string]any)
	rtmp := lal["rtmp"].(map[string]any)
	require.True(t, rtmp["enable"].(bool))
	require.Equal(t, "127.0.0.1:1936", rtmp["addr"])

	lalmax := parsed["lalmax"].(map[string]any)
	srt := lalmax["srt_config"].(map[string]any)
	require.True(t, srt["enable"].(bool))
	require.Equal(t, ":9001", srt["addr"])
}

func TestPatchLalmaxConfig_CreatesMissingProtocolSections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"lal":{},"lalmax":{}}`), 0o644))

	require.NoError(t, patchLalmaxConfig(path, true, true, ":1935", ":9000", 4, true))

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(data, &parsed))

	lal := parsed["lal"].(map[string]any)
	rtmp := lal["rtmp"].(map[string]any)
	require.True(t, rtmp["enable"].(bool))
	require.Equal(t, ":1935", rtmp["addr"])
	rtsp := lal["rtsp"].(map[string]any)
	require.Equal(t, false, rtsp["auth_enable"])

	lalmax := parsed["lalmax"].(map[string]any)
	srt := lalmax["srt_config"].(map[string]any)
	require.True(t, srt["enable"].(bool))
	require.Equal(t, ":9000", srt["addr"])

	httpts := lal["httpts"].(map[string]any)
	require.True(t, httpts["enable"].(bool))
	require.Equal(t, "/live/", httpts["url_pattern"])
	require.Equal(t, float64(4), httpts["gop_num"])
}


func TestEmbeddedRTSPAnonymousOptOutOverridesExistingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lalmax.conf.json")
	require.NoError(t, os.WriteFile(path, []byte(`{
		"lal": {"rtsp": {"enable": true, "auth_enable": true, "username": "previous"}},
		"lalmax": {}
	}`), 0o644))
	// Omitted opt-out must not weaken a previously protected LALMax installation.
	require.NoError(t, patchLalmaxConfig(path, true, false, ":11935", ":19000", 1, false))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	rtsp := raw["lal"].(map[string]any)["rtsp"].(map[string]any)
	require.Equal(t, true, rtsp["auth_enable"])

	// Explicit anonymous RTSP mode overrides the prior native auth setting.
	require.NoError(t, patchLalmaxConfig(path, true, false, ":11935", ":19000", 1, true))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &raw))
	rtsp = raw["lal"].(map[string]any)["rtsp"].(map[string]any)
	require.Equal(t, false, rtsp["auth_enable"])
	require.Equal(t, "previous", rtsp["username"], "keep unrelated custom configuration")
}

func TestEmbeddedConfigJSON_DisableDefaultJT1078(t *testing.T) {
	t.Setenv("NVR_JT1078_DEFAULT", "off")
	raw, err := embeddedConfigJSON(EmbeddedLalmaxConfig{})
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(raw, &parsed))
	jt := parsed["lalmax"].(map[string]any)["jt1078_config"]
	require.Equal(t, map[string]any{"enable": false, "udp_enable": false, "addr": ":1078"}, jt)
}

func TestEmbeddedConfigJSON_IncludesJT1078(t *testing.T) {
	raw, err := embeddedConfigJSON(EmbeddedLalmaxConfig{
		RTMPPort:    1935,
		RTMPEnabled: true,
		SRTPort:     9000,
		SRTEnabled:  false,
	})
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(raw, &parsed))
	lalmax := parsed["lalmax"].(map[string]any)
	jt := lalmax["jt1078_config"].(map[string]any)
	require.True(t, jt["enable"].(bool))
	require.Equal(t, ":1078", jt["addr"])
	require.True(t, jt["udp_enable"].(bool))
}

func TestEnsureJT1078Config_AddsWhenMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"lal":{},"lalmax":{"srt_config":{"enable":true,"addr":":9000"}}}`), 0o644))

	require.NoError(t, ensureJT1078Config(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(data, &parsed))
	lalmax := parsed["lalmax"].(map[string]any)
	jt := lalmax["jt1078_config"].(map[string]any)
	require.True(t, jt["enable"].(bool))
	require.Equal(t, ":1078", jt["addr"])
	require.True(t, jt["udp_enable"].(bool))
	srt := lalmax["srt_config"].(map[string]any)
	require.True(t, srt["enable"].(bool))
	require.Equal(t, ":9000", srt["addr"])
}

func TestEnsureJT1078Config_PreservesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	initial := `{"lalmax":{"jt1078_config":{"enable":false,"addr":":2078"}}}`
	require.NoError(t, os.WriteFile(path, []byte(initial), 0o644))

	require.NoError(t, ensureJT1078Config(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.JSONEq(t, initial, string(data))
}

func TestHTTPTSGopNum(t *testing.T) {
	require.Equal(t, 1, httptsGopNum(0))
	require.Equal(t, 1, httptsGopNum(-3))
	require.Equal(t, 1, httptsGopNum(1))
	require.Equal(t, 8, httptsGopNum(8))
	require.Equal(t, 16, httptsGopNum(99))
}

func TestEnsureLalLogConfig_AddsLogWhenMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"lal":{"hls":{"enable":true}},"lalmax":{}}`), 0o644))

	require.NoError(t, ensureLalLogConfig(path, "info"))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(data, &parsed))
	lal := parsed["lal"].(map[string]any)
	logCfg := lal["log"].(map[string]any)
	require.Equal(t, float64(2), logCfg["level"])
	require.Equal(t, false, logCfg["is_to_stdout"])
}

func TestEnsureLalLogConfig_SkipsWhenPresent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	initial := `{"lal":{"log":{"level":1,"is_to_stdout":true}}}`
	require.NoError(t, os.WriteFile(path, []byte(initial), 0o644))

	require.NoError(t, ensureLalLogConfig(path, "info"))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.JSONEq(t, initial, string(data))
}

func TestEmbeddedLalmax_ApplyHLSConfig_PatchesFileWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax.conf.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"lal":{"hls":{"enable":true}},"lalmax":{"fmp4_config":{"hls":{"enable":true}}}}`), 0o644))

	emb := &EmbeddedLalmax{
		cfg: EmbeddedLalmaxConfig{ConfigPath: path, HLSEnabled: true},
	}
	enabled := false
	require.NoError(t, emb.ApplyHLSConfig(config.HLSConfig{Enabled: &enabled}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), `"enable": false`)
	require.False(t, emb.cfg.HLSEnabled)
}

func TestEmbeddedConfigJSON_DefaultLiveGOPCache(t *testing.T) {
	raw, err := embeddedConfigJSON(EmbeddedLalmaxConfig{})
	require.NoError(t, err)
	var cfg struct {
		Lalmax struct {
			Logic struct {
				GOPs int `json:"gop_cache_num"`
			} `json:"logic_config"`
		} `json:"lalmax"`
	}
	require.NoError(t, json.Unmarshal(raw, &cfg))
	require.Equal(t, 1, cfg.Lalmax.Logic.GOPs)
}
