package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLoadValidConfig(t *testing.T) {
	path := filepath.Join("..", "..", "config", "config.example.yaml")
	cfg, err := Load(path)
	// it's okay if example has minimal; just ensure no error
	require.NoError(t, err)
	require.NotNil(t, cfg)
}

func TestValidateMissingCameraID(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "", URL: "rtsp://x"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
}

func TestValidateInvalidProtocol(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", URL: "rtsp://a", Protocol: "invalid"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
}

func TestValidateRTSPTransport(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", URL: "rtsp://a", Protocol: "rtsp", Encoding: "h264", RTSPTransport: "udp"}}}
	cfg.ApplyDefaults()
	require.NoError(t, Validate(cfg))

	cfg.Cameras[0].RTSPTransport = "sctp"
	require.Error(t, Validate(cfg))
}

func TestPortRangeValidation(t *testing.T) {
	cfg := &Config{FTP: FTPConfig{Port: 70000}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
}

func TestDefaultsApplied(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, ":9090", cfg.Server.Listen)
	require.Equal(t, "/var/lib/lalmax-nvr", cfg.Storage.RootDir)
	require.Equal(t, "30s", cfg.Storage.SegmentDuration)
	require.Equal(t, 30, cfg.Cleanup.RetentionDays)
	require.Equal(t, "1h", cfg.Cleanup.CheckInterval)
	require.Equal(t, 95, cfg.Cleanup.DiskThresholdPercent)
	require.Equal(t, 2121, cfg.FTP.Port)
	require.Equal(t, true, *cfg.FTP.Enabled)
	require.Equal(t, true, *cfg.WebDAV.Enabled)
	require.Equal(t, "/dav", cfg.WebDAV.PathPrefix)
}

func TestMediaHTTPPlaybackAuthDefaultAndExplicitOptOut(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.Media.HTTPPlayAuthEnabled)
	require.True(t, *cfg.Media.HTTPPlayAuthEnabled)

	off := false
	cfg = &Config{Media: MediaConfig{HTTPPlayAuthEnabled: &off}}
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.Media.HTTPPlayAuthEnabled)
	require.False(t, *cfg.Media.HTTPPlayAuthEnabled)
	require.NoError(t, Validate(cfg))

	on := true
	cfg = &Config{Media: MediaConfig{HTTPPlayAuthEnabled: &on}}
	cfg.ApplyDefaults()
	require.True(t, *cfg.Media.HTTPPlayAuthEnabled)
}

func TestRTMPPublishAuthDefaultAndExplicitOptOut(t *testing.T) {
	cfg := &Config{}
	if !cfg.RTMP.RTMPPublishAuthEnabled() {
		t.Fatal("RTMP publisher auth must default to enabled before ApplyDefaults")
	}
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.RTMP.PublishAuthEnabled)
	require.True(t, *cfg.RTMP.PublishAuthEnabled)

	off := false
	cfg = &Config{RTMP: RTMPConfig{PublishAuthEnabled: &off}}
	cfg.ApplyDefaults()
	require.False(t, cfg.RTMP.RTMPPublishAuthEnabled())
	require.NotNil(t, cfg.RTMP.PublishAuthEnabled)
	require.False(t, *cfg.RTMP.PublishAuthEnabled)
	require.NoError(t, Validate(cfg))

	on := true
	cfg = &Config{RTMP: RTMPConfig{PublishAuthEnabled: &on}}
	cfg.ApplyDefaults()
	require.True(t, cfg.RTMP.RTMPPublishAuthEnabled())
}

func TestRTSPPublishAuthDefaultAndExplicitOptOut(t *testing.T) {
	cfg := &Config{}
	require.True(t, cfg.Media.RTSPPublishTokenAuthEnabled())
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.Media.RTSPPublishAuthEnabled)
	require.True(t, *cfg.Media.RTSPPublishAuthEnabled)
	require.False(t, cfg.Media.RTSPAuthEnable, "native RTSP Basic/Digest auth is separately disabled by default")

	off := false
	cfg = &Config{Media: MediaConfig{RTSPPublishAuthEnabled: &off, RTSPAuthEnable: false}}
	cfg.ApplyDefaults()
	require.False(t, cfg.Media.RTSPPublishTokenAuthEnabled())
	require.NoError(t, Validate(cfg))

	on := true
	cfg = &Config{Media: MediaConfig{RTSPPublishAuthEnabled: &on}}
	cfg.ApplyDefaults()
	require.True(t, cfg.Media.RTSPPublishTokenAuthEnabled())
}

func TestRTSPPublishAuthConfigLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lalmax-nvr.yaml")
	content := "media:\n  mode: embedded\n  rtsp_auth_enable: false\n  rtsp_publish_auth_enabled: false\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	cfg, err := Load(path)
	require.NoError(t, err)
	require.False(t, cfg.Media.RTSPPublishTokenAuthEnabled())
	require.False(t, cfg.Media.RTSPAuthEnable)
}

func TestRTMPPublishAuthConfigLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lalmax-nvr.yaml")
	content := "rtmp:\n  enabled: true\n  port: 11935\n  publish_auth_enabled: false\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	cfg, err := Load(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.RTMP.PublishAuthEnabled)
	require.False(t, cfg.RTMP.RTMPPublishAuthEnabled())
}

func TestFrameWatchdogTimeoutDefaultEmpty(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "cam1", URL: "rtsp://localhost/stream"}}}
	cfg.ApplyDefaults()
	require.Equal(t, "", cfg.Cameras[0].FrameWatchdogTimeout)
}

func TestFrameWatchdogTimeoutCustomValue(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{
		ID:                   "cam1",
		URL:                  "rtsp://localhost/stream",
		FrameWatchdogTimeout: "15s",
	}}}
	cfg.ApplyDefaults()
	require.Equal(t, "15s", cfg.Cameras[0].FrameWatchdogTimeout)
}

func TestLoadNonExistentFile(t *testing.T) {
	_, err := Load("no_such_file.yaml")
	require.Error(t, err)
}

func TestFTPExplicitlyDisabled(t *testing.T) {
	cfg := &Config{FTP: FTPConfig{Enabled: new(bool)}}
	*cfg.FTP.Enabled = false // explicitly set to false
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.FTP.Enabled)
	require.Equal(t, false, *cfg.FTP.Enabled) // should remain false
}

func TestWebDAVExplicitlyDisabled(t *testing.T) {
	cfg := &Config{WebDAV: WebDAVConfig{Enabled: new(bool)}}
	*cfg.WebDAV.Enabled = false // explicitly set to false
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.WebDAV.Enabled)
	require.Equal(t, false, *cfg.WebDAV.Enabled) // should remain false
}

func TestFTPNotConfigured(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.FTP.Enabled)
	require.Equal(t, true, *cfg.FTP.Enabled) // should default to true
}

func TestWebDAVNotConfigured(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.NotNil(t, cfg.WebDAV.Enabled)
	require.Equal(t, true, *cfg.WebDAV.Enabled) // should default to true
}

func TestSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax-nvr.yaml")

	ftpEnabled := true
	webdavEnabled := false
	original := &Config{
		Server:  ServerConfig{Listen: ":8080"},
		Storage: StorageConfig{RootDir: "/data/rec", SegmentDuration: "5m"},
		Cameras: []CameraConfig{{
			ID: "cam1", Name: "Front", Protocol: "rtsp", Encoding: "h264",
			URL: "rtsp://192.168.1.10/stream", Username: "admin", Password: "secret", Enabled: true,
		}},
		Cleanup: CleanupConfig{RetentionDays: 7, CheckInterval: "30m", DiskThresholdPercent: 80},
		Auth:    AuthConfig{Username: "admin", PasswordHash: "$2a$10$xxx"},
		FTP:     FTPConfig{Enabled: &ftpEnabled, Port: 2121, PassivePortRange: "3000-3010"},
		MQTT:    MQTTConfig{Enabled: true, Broker: "tcp://mqtt.local:1883", Topic: "nvr/trigger", ClientID: "lalmax-nvr", Username: "mqttuser", Password: "mqttpass"},
		WebDAV:  WebDAVConfig{Enabled: &webdavEnabled, PathPrefix: "/files"},
	}
	original.ApplyDefaults()

	err := Save(path, original)
	require.NoError(t, err)

	loaded, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, ":8080", loaded.Server.Listen)
	require.Equal(t, "/data/rec", loaded.Storage.RootDir)
	require.Equal(t, "5m", loaded.Storage.SegmentDuration)
	require.Empty(t, loaded.Cameras, "cameras must not be persisted in YAML")
	require.Len(t, original.Cameras, 1, "in-memory config should retain cameras until reloaded from DB")
	require.Equal(t, 7, loaded.Cleanup.RetentionDays)
	require.Equal(t, "30m", loaded.Cleanup.CheckInterval)
	require.Equal(t, 80, loaded.Cleanup.DiskThresholdPercent)
	require.Equal(t, "admin", loaded.Auth.Username)
	require.Equal(t, "$2a$10$xxx", loaded.Auth.PasswordHash)
	require.Equal(t, 2121, loaded.FTP.Port)
	require.Equal(t, "3000-3010", loaded.FTP.PassivePortRange)
	require.True(t, *loaded.FTP.Enabled)
	require.True(t, loaded.MQTT.Enabled)
	require.Equal(t, "tcp://mqtt.local:1883", loaded.MQTT.Broker)
	require.Equal(t, "nvr/trigger", loaded.MQTT.Topic)
	require.Equal(t, "lalmax-nvr", loaded.MQTT.ClientID)
	require.Equal(t, "mqttuser", loaded.MQTT.Username)
	require.Equal(t, "mqttpass", loaded.MQTT.Password)
	require.NotNil(t, loaded.WebDAV.Enabled)
	require.False(t, *loaded.WebDAV.Enabled)
	require.Equal(t, "/files", loaded.WebDAV.PathPrefix)
}

func TestSaveAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "subdir", "lalmax-nvr.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))

	cfg := &Config{Server: ServerConfig{Listen: ":9090"}}
	cfg.ApplyDefaults()

	err := Save(path, cfg)
	require.NoError(t, err)

	// A non-empty directory at the destination deterministically rejects
	// a file rename on Windows and Unix. chmod(0555) is not a portable
	// way to make os.CreateTemp fail (notably on Windows or as root).
	original, err := os.ReadFile(path)
	require.NoError(t, err)

	blockedPath := filepath.Join(filepath.Dir(path), "blocked.yaml")
	require.NoError(t, os.Mkdir(blockedPath, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(blockedPath, "keep"), []byte("keep"), 0o644))

	err = Save(blockedPath, &Config{Server: ServerConfig{Listen: ":0000"}})
	require.Error(t, err)

	// The failed rename must not affect the previously saved config,
	// overwrite the destination directory, or leak a temporary file.
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, after)
	keep, err := os.ReadFile(filepath.Join(blockedPath, "keep"))
	require.NoError(t, err)
	require.Equal(t, "keep", string(keep))
	tmpFiles, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".lalmax-nvr.yaml.tmp*"))
	require.NoError(t, err)
	require.Empty(t, tmpFiles)

	// Creating the temporary file must also fail when the parent is absent.
	missingParent := filepath.Join(dir, "missing", "lalmax-nvr.yaml")
	require.Error(t, Save(missingParent, cfg))
	after, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, after)
}

func TestSaveOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax-nvr.yaml")

	first := &Config{Server: ServerConfig{Listen: ":7070"}, Storage: StorageConfig{RootDir: "/old"}}
	first.ApplyDefaults()
	require.NoError(t, Save(path, first))

	second := &Config{Server: ServerConfig{Listen: ":3333"}, Storage: StorageConfig{RootDir: "/new"}}
	second.ApplyDefaults()
	require.NoError(t, Save(path, second))

	loaded, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, ":3333", loaded.Server.Listen)
	require.Equal(t, "/new", loaded.Storage.RootDir)
}
func TestValidateOnvifProtocol(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", ONVIFEndpoint: "http://192.168.1.100/onvif/device_service", Protocol: "onvif"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestValidateGB28181Protocol(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{
		ID:       "34020000001320000001:34020000001320000001",
		Name:     "GB28181 IPC",
		Protocol: "gb28181",
		Encoding: "h264",
		URL:      "rtsp://127.0.0.1:5544/live/34020000001320000001:34020000001320000001",
	}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestIngestStreamID(t *testing.T) {
	require.Equal(t, "cam-1", IngestStreamID(CameraConfig{ID: "cam-1"}))
	require.Equal(t, "obs-stream", IngestStreamID(CameraConfig{ID: "cam-1", StreamID: "obs-stream"}))
}

func TestWindowSizeDuration(t *testing.T) {
	require.Equal(t, time.Hour, MergeConfig{}.WindowSizeDuration())
	require.Equal(t, time.Hour, MergeConfig{WindowSize: "bad"}.WindowSizeDuration())
	require.Equal(t, 30*time.Minute, MergeConfig{WindowSize: "30m"}.WindowSizeDuration())
	require.Equal(t, 2*time.Hour, MergeConfig{WindowSize: "2h"}.WindowSizeDuration())
	require.Equal(t, time.Minute, MergeConfig{WindowSize: "10s"}.WindowSizeDuration())
}

func TestResolveMergeConfig_NilReturnsGlobal(t *testing.T) {
	global := MergeConfig{
		Enabled:            true,
		CheckInterval:      "1h",
		WindowSize:         "1h",
		BatchLimit:         200,
		MinSegmentAge:      "10m",
		MinSegmentsToMerge: 3,
	}
	result := ResolveMergeConfig(global, nil)
	require.Equal(t, global, result)
}

func TestResolveMergeConfig_OverridesNonZeroFields(t *testing.T) {
	global := MergeConfig{
		Enabled:            true,
		CheckInterval:      "1h",
		WindowSize:         "1h",
		BatchLimit:         200,
		MinSegmentAge:      "10m",
		MinSegmentsToMerge: 3,
	}
	perCamera := &MergeConfig{
		CheckInterval: "30m",
		BatchLimit:    50,
	}
	result := ResolveMergeConfig(global, perCamera)
	// Enabled stays true (global)
	require.True(t, result.Enabled)
	// Overridden fields
	require.Equal(t, "30m", result.CheckInterval)
	require.Equal(t, 50, result.BatchLimit)
	// Non-overridden fields stay global
	require.Equal(t, "1h", result.WindowSize)
	require.Equal(t, "10m", result.MinSegmentAge)
	require.Equal(t, 3, result.MinSegmentsToMerge)
}

func TestResolveMergeConfig_AllFieldsOverridden(t *testing.T) {
	global := MergeConfig{
		Enabled:            true,
		CheckInterval:      "1h",
		WindowSize:         "1h",
		BatchLimit:         200,
		MinSegmentAge:      "10m",
		MinSegmentsToMerge: 3,
	}
	perCamera := &MergeConfig{
		Enabled:            false,
		CheckInterval:      "5m",
		WindowSize:         "30m",
		BatchLimit:         10,
		MinSegmentAge:      "2m",
		MinSegmentsToMerge: 2,
	}
	result := ResolveMergeConfig(global, perCamera)
	require.True(t, result.Enabled) // perCamera.Enabled=false is not >0/!="", so global stays
	require.Equal(t, "5m", result.CheckInterval)
	require.Equal(t, "30m", result.WindowSize)
	require.Equal(t, 10, result.BatchLimit)
	require.Equal(t, "2m", result.MinSegmentAge)
	require.Equal(t, 2, result.MinSegmentsToMerge)
}

func TestHLSSegmentCountDefault(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, 7, cfg.HLS.SegmentCount)
	require.Equal(t, 100, cfg.HLS.WriteBufferSize)
}

func TestHLSSegmentCountValidation_Valid(t *testing.T) {
	for _, sc := range []int{3, 5, 7, 10} {
		cfg := &Config{HLS: HLSConfig{SegmentCount: sc}}
		cfg.ApplyDefaults()
		err := Validate(cfg)
		require.NoError(t, err, "segment_count=%d should be valid", sc)
	}
}

func TestHLSSegmentCountValidation_TooLow(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 2}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.segment_count")
}

func TestHLSSegmentCountValidation_TooHigh(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 11}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.segment_count")
}

func TestXiaomiConfigDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, "cn", cfg.Xiaomi.Region)
}

func TestXiaomiConfigValidationRequiresToken(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "xiaomi", Encoding: "h264", URL: "xiaomi://device"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "xiaomi.token")
}

func TestXiaomiConfigValidationWithToken(t *testing.T) {
	cfg := &Config{
		Cameras: []CameraConfig{{ID: "c1", Protocol: "xiaomi", Encoding: "h264", URL: "xiaomi://device"}},
		Xiaomi:  XiaomiConfig{Token: "test-token", Region: "cn"},
	}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestCameraConfigXiaomiFields(t *testing.T) {
	cfg := &Config{
		Cameras: []CameraConfig{{
			ID:       "c1",
			Protocol: "xiaomi",
			Encoding: "h264",
			URL:      "xiaomi://device",
			DID:      "12345678",
			Vendor:   "cs2",
		}},
		Xiaomi: XiaomiConfig{Token: "test-token", Region: "cn"},
	}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
	require.Equal(t, "12345678", cfg.Cameras[0].DID)
	require.Equal(t, "cs2", cfg.Cameras[0].Vendor)
}

func writeTempYAML(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lalmax-nvr.yaml")
	err := os.WriteFile(path, []byte(content), 0o644)
	require.NoError(t, err)
	return path
}

func TestDuplicateCameraID(t *testing.T) {
	cfg := &Config{
		Cameras: []CameraConfig{
			{ID: "cam1", Protocol: "rtsp", URL: "rtsp://192.168.1.10/stream"},
			{ID: "cam1", Protocol: "rtsp", URL: "rtsp://192.168.1.11/stream"},
		},
	}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "duplicate id")
}

func TestUniqueCameraIDPasses(t *testing.T) {
	cfg := &Config{
		Cameras: []CameraConfig{
			{ID: "cam1", Protocol: "rtsp", URL: "rtsp://192.168.1.10/stream"},
			{ID: "cam2", Protocol: "rtsp", URL: "rtsp://192.168.1.11/stream"},
		},
	}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestCameraURLInvalidFormat(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{"missing scheme", "192.168.1.10:554/stream"},
		{"missing host", "rtsp://"},
		{"garbage", ":///"},
		{"no path", "rtsp://"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "rtsp", URL: tt.url}}}
			cfg.ApplyDefaults()
			err := Validate(cfg)
			require.Error(t, err)
			require.Contains(t, err.Error(), "url has invalid format")
		})
	}
}

func TestCameraURLValidFormat(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		protocol string
	}{
		{"rtsp", "rtsp://192.168.1.10:554/stream", "rtsp"},
		{"http", "http://192.168.1.101/capture", "http"},
		{"https", "https://camera.example.com/stream", "rtsp"},
		{"xiaomi", "xiaomi://device123", "xiaomi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.protocol == "xiaomi" {
				cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "xiaomi", Encoding: "h264", URL: tt.url}}, Xiaomi: XiaomiConfig{Token: "test", Region: "cn"}}
				cfg.ApplyDefaults()
				require.NoError(t, Validate(cfg))
			} else {
				cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: tt.protocol, URL: tt.url}}}
				cfg.ApplyDefaults()
				require.NoError(t, Validate(cfg))
			}
		})
	}
}

func TestONVIFEndpointInvalidFormat(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "onvif", ONVIFEndpoint: "no-scheme"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "onvif_endpoint has invalid format")
}

func TestFTPPortZeroRejected(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	cfg.FTP.Port = 0 // override default to test validation
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ftp port out of range")
}

func TestSegmentDurationRange(t *testing.T) {
	for _, tc := range []struct {
		duration string
		valid    bool
	}{
		{"1s", true},
		{"30s", true},
		{"1m", true},
		{"5m", true},
		{"10m", true},
		{"30m", true},
		{"500ms", false},
		{"0s", false},
		{"30m1s", false},
		{"not-a-duration", false},
	} {
		t.Run(tc.duration, func(t *testing.T) {
			cfg := &Config{}
			cfg.ApplyDefaults()
			cfg.Storage.SegmentDuration = tc.duration
			err := Validate(cfg)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestHLSSegmentDurationDefault30sPasses(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, "30s", cfg.Storage.SegmentDuration)
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestHLSMaxStreamsDefault(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, 4, cfg.HLS.MaxStreams)
}

func TestHLSMaxStreamsValidation_Valid(t *testing.T) {
	for _, ms := range []int{1, 4, 10, 20} {
		cfg := &Config{HLS: HLSConfig{MaxStreams: ms, SegmentCount: 7}}
		cfg.ApplyDefaults()
		err := Validate(cfg)
		require.NoError(t, err, "max_streams=%d should be valid", ms)
	}
}

func TestHLSMaxStreamsValidation_TooLow(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{MaxStreams: 0, SegmentCount: 7}}
	cfg.ApplyDefaults()
	cfg.HLS.MaxStreams = 0 // override default to test validation
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.max_streams")
}
func TestHLSMaxStreamsValidation_TooHigh(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{MaxStreams: 21, SegmentCount: 7}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.max_streams")
}

func TestValidateNilConfig(t *testing.T) {
	err := Validate(nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "config is nil")
}

func TestValidateRetentionDaysTooLow(t *testing.T) {
	cfg := &Config{Cleanup: CleanupConfig{RetentionDays: 0}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	// Default applies 30, so this should pass
	require.NoError(t, err)
}

func TestValidateRetentionDaysTooHigh(t *testing.T) {
	cfg := &Config{Cleanup: CleanupConfig{RetentionDays: 4000}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "retention_days")
}

func TestValidateRecordingQuota(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Zero(t, cfg.Cleanup.MaxRecordingGB)
	for _, n := range []int64{-1, MaxRecordingGB + 1} {
		cfg.Cleanup.MaxRecordingGB = n
		require.ErrorContains(t, Validate(cfg), "max_recording_gb")
	}
	cfg.Cleanup.MaxRecordingGB = 100
	path := filepath.Join(t.TempDir(), "quota.yaml")
	require.NoError(t, Save(path, cfg))
	got, err := Load(path)
	require.NoError(t, err)
	require.EqualValues(t, 100, got.Cleanup.MaxRecordingGB)
}

func TestValidateDiskThresholdTooLow(t *testing.T) {
	cfg := &Config{Cleanup: CleanupConfig{DiskThresholdPercent: 40}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "disk_threshold_percent")
}

func TestValidateDiskThresholdTooHigh(t *testing.T) {
	cfg := &Config{Cleanup: CleanupConfig{DiskThresholdPercent: 100}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "disk_threshold_percent")
}

func TestValidateLogLevelInvalid(t *testing.T) {
	cfg := &Config{Observability: ObservabilityConfig{LogLevel: "verbose"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "log_level")
}

func TestValidateLogFormatInvalid(t *testing.T) {
	cfg := &Config{Observability: ObservabilityConfig{LogFormat: "xml"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "log_format")
}

func TestValidateLogLevelValid(t *testing.T) {
	for _, level := range []string{"debug", "info", "warn", "error"} {
		cfg := &Config{Observability: ObservabilityConfig{LogLevel: level, LogFormat: "json"}}
		cfg.ApplyDefaults()
		require.NoError(t, Validate(cfg), "log_level=%s should be valid", level)
	}
}

func TestValidateLogFormatValid(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		cfg := &Config{Observability: ObservabilityConfig{LogFormat: format}}
		cfg.ApplyDefaults()
		require.NoError(t, Validate(cfg), "log_format=%s should be valid", format)
	}
}

func TestValidateOTLPConfig(t *testing.T) {
	cfg := &Config{Observability: ObservabilityConfig{OTLP: OTLPConfig{
		Enabled:  true,
		Endpoint: "https://otel.example.com/collector",
		Headers:  map[string]string{"Authorization": "Bearer secret"},
	}}}
	cfg.ApplyDefaults()
	require.NoError(t, Validate(cfg))

	cfg.Observability.OTLP.Endpoint = "collector:4318"
	require.ErrorContains(t, Validate(cfg), "otlp.endpoint")

	cfg.Observability.OTLP.Endpoint = "https://otel.example.com"
	*cfg.Observability.OTLP.TracesEnabled = false
	*cfg.Observability.OTLP.MetricsEnabled = false
	*cfg.Observability.OTLP.LogsEnabled = false
	require.ErrorContains(t, Validate(cfg), "traces_enabled, metrics_enabled, or logs_enabled")
	*cfg.Observability.OTLP.LogsEnabled = true
	require.NoError(t, Validate(cfg), "logs-only export should be valid")
}

func TestValidateOTLPDurationsAndHeaders(t *testing.T) {
	cfg := &Config{Observability: ObservabilityConfig{OTLP: OTLPConfig{Enabled: true}}}
	cfg.ApplyDefaults()

	cfg.Observability.OTLP.Timeout = "0s"
	require.ErrorContains(t, Validate(cfg), "otlp.timeout")
	cfg.Observability.OTLP.Timeout = "10s"
	cfg.Observability.OTLP.MetricsExportInterval = "invalid"
	require.ErrorContains(t, Validate(cfg), "metrics_export_interval")
	cfg.Observability.OTLP.MetricsExportInterval = "30s"
	cfg.Observability.OTLP.LogsExportInterval = "invalid"
	require.ErrorContains(t, Validate(cfg), "logs_export_interval")
	cfg.Observability.OTLP.LogsExportInterval = "1s"
	cfg.Observability.OTLP.Headers = map[string]string{"Authorization": "secret\r\nInjected: true"}
	require.ErrorContains(t, Validate(cfg), "invalid header")
}

func TestValidateMergeEnabledInvalidInterval(t *testing.T) {
	cfg := &Config{Merge: MergeConfig{Enabled: true, CheckInterval: "not-a-duration", WindowSize: "1h", BatchLimit: 10, MinSegmentAge: "5m", MinSegmentsToMerge: 3}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "merge check_interval")
}

func TestValidateMergeEnabledInvalidWindowSize(t *testing.T) {
	cfg := &Config{Merge: MergeConfig{Enabled: true, CheckInterval: "1h", WindowSize: "bad", BatchLimit: 10, MinSegmentAge: "5m", MinSegmentsToMerge: 3}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "merge window_size")
}

func TestValidateMergeEnabledZeroBatchLimit(t *testing.T) {
	cfg := &Config{Merge: MergeConfig{Enabled: true, CheckInterval: "1h", WindowSize: "1h", BatchLimit: 0, MinSegmentAge: "5m", MinSegmentsToMerge: 3}}
	cfg.ApplyDefaults()
	cfg.Merge.BatchLimit = 0 // override default
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "batch_limit")
}

func TestValidateMergeEnabledInvalidMinSegmentAge(t *testing.T) {
	cfg := &Config{Merge: MergeConfig{Enabled: true, CheckInterval: "1h", WindowSize: "1h", BatchLimit: 10, MinSegmentAge: "bad", MinSegmentsToMerge: 3}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "min_segment_age")
}

func TestValidateMergeEnabledTooFewSegments(t *testing.T) {
	cfg := &Config{Merge: MergeConfig{Enabled: true, CheckInterval: "1h", WindowSize: "1h", BatchLimit: 10, MinSegmentAge: "5m", MinSegmentsToMerge: 1}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "min_segments_to_merge")
}

func TestValidateMergeDisabledSkipsValidation(t *testing.T) {
	cfg := &Config{Merge: MergeConfig{Enabled: false, CheckInterval: "bad"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err) // merge disabled, so invalid fields ignored
}

func TestValidateSegmentDurationInvalid(t *testing.T) {
	cfg := &Config{Storage: StorageConfig{SegmentDuration: "not-a-duration"}}
	cfg.ApplyDefaults()
	cfg.Storage.SegmentDuration = "not-a-duration" // override default
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "segment_duration")
}

func TestValidateFTPPortNegative(t *testing.T) {
	cfg := &Config{FTP: FTPConfig{Port: -1}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
}

func TestCameraWhitespaceID(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "   ", Protocol: "rtsp", URL: "rtsp://192.168.1.10/stream"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
}

func TestCameraMissingURLXiaomiExempt(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "xiaomi", Encoding: "h264", URL: "xiaomi://device"}}, Xiaomi: XiaomiConfig{Token: "test", Region: "cn"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestSaveNilConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.yaml")
	err := Save(path, nil)
	require.Error(t, err)
}

func TestSaveEmptyPath(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	err := Save("", cfg)
	require.Error(t, err)
}

func TestLoadEmptyPath(t *testing.T) {
	_, err := Load("")
	require.Error(t, err)
}

func TestApplyDefaultsMergeFields(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, 200, cfg.Merge.BatchLimit)
	require.Equal(t, "1h", cfg.Merge.CheckInterval)
	require.Equal(t, "1h", cfg.Merge.WindowSize)
	require.Equal(t, "10m", cfg.Merge.MinSegmentAge)
	require.Equal(t, 3, cfg.Merge.MinSegmentsToMerge)
	require.Equal(t, "5s", cfg.Merge.RollingDebounce)
}

func TestIsRollingEnabled(t *testing.T) {
	require.False(t, MergeConfig{Enabled: false}.IsRollingEnabled())
	require.True(t, MergeConfig{Enabled: true}.IsRollingEnabled())
	off := false
	require.False(t, MergeConfig{Enabled: true, RollingEnabled: &off}.IsRollingEnabled())
	on := true
	require.True(t, MergeConfig{Enabled: true, RollingEnabled: &on}.IsRollingEnabled())
	require.Equal(t, 5*time.Second, MergeConfig{}.RollingDebounceDuration())
	require.Equal(t, 15*time.Second, MergeConfig{RollingDebounce: "15s"}.RollingDebounceDuration())
}

func TestApplyDefaultsObservability(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, "info", cfg.Observability.LogLevel)
	require.Equal(t, "text", cfg.Observability.LogFormat)
	require.Equal(t, false, cfg.Observability.EnablePprof)
	require.Equal(t, "24h", cfg.Observability.TraceRetention)
	require.Equal(t, 10000, cfg.Observability.MaxLocalTraces)
	require.Empty(t, cfg.Observability.TraceUIURLTemplate)
	require.False(t, cfg.Observability.OTLP.Enabled)
	require.Equal(t, "http://127.0.0.1:4318", cfg.Observability.OTLP.Endpoint)
	require.Equal(t, "lalmax-nvr", cfg.Observability.OTLP.ServiceName)
	require.True(t, cfg.Observability.OTLP.ExportTraces())
	require.True(t, cfg.Observability.OTLP.ExportMetrics())
	require.True(t, cfg.Observability.OTLP.ExportLogs())
	require.Equal(t, "10s", cfg.Observability.OTLP.Timeout)
	require.Equal(t, "30s", cfg.Observability.OTLP.MetricsExportInterval)
	require.Equal(t, "1s", cfg.Observability.OTLP.LogsExportInterval)
}

func TestApplyDefaultsVersion(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, "1.0", cfg.Version)
}

func TestApplyDefaultsHLS(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, 100, cfg.HLS.WriteBufferSize)
	require.Equal(t, 10, cfg.HLS.SegmentMaxSizeMB)
	require.Equal(t, 7, cfg.HLS.SegmentCount)
	require.Equal(t, 4, cfg.HLS.MaxStreams)
	require.True(t, cfg.HLS.LowLatency)
	require.Equal(t, "200ms", cfg.HLS.PartMinDuration)
	require.Equal(t, "hls-temp", cfg.HLS.LalTempDir)
	require.Equal(t, 2, cfg.HLS.LalCleanupMode)
	require.NotNil(t, cfg.HLS.Enabled)
	require.False(t, *cfg.HLS.Enabled)
	require.NotNil(t, cfg.HLS.OnDemand)
	require.True(t, *cfg.HLS.OnDemand)
	require.Equal(t, "60s", cfg.HLS.IdleTimeout)
	require.True(t, cfg.IsHLSOnDemand())
	require.Equal(t, 60*time.Second, cfg.HLSIdleTimeout())
}

func TestHLSIdleTimeoutValidation_Invalid(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, LalTempDir: "hls-temp", IdleTimeout: "invalid"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.idle_timeout")
}

func TestHLSTempDirValidation_EmptyRejected(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, LalTempDir: ""}}
	cfg.ApplyDefaults()
	cfg.HLS.LalTempDir = "" // override default to test validation directly
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.lal_temp_dir")
}

func TestHLSTempDirValidation_WhitespaceRejected(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, LalTempDir: "   "}}
	cfg.ApplyDefaults()
	cfg.HLS.LalTempDir = "   " // override default to test validation directly
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.lal_temp_dir")
}

func TestHLSPartMinDurationValidation_Invalid(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, PartMinDuration: "invalid"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.part_min_duration")
}

func TestHLSPartMinDurationValidation_TooLow(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, PartMinDuration: "50ms"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.part_min_duration")
}

func TestHLSPartMinDurationValidation_TooHigh(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, PartMinDuration: "2s"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "hls.part_min_duration")
}

func TestHLSLowLatency_SegmentCountTooLow(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 5, LowLatency: true, PartMinDuration: "200ms"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
	require.Equal(t, 7, cfg.HLS.SegmentCount, "should auto-correct to 7")
}

func TestHLSLowLatency_SegmentCount7(t *testing.T) {
	cfg := &Config{HLS: HLSConfig{SegmentCount: 7, LowLatency: true, PartMinDuration: "200ms"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestApplyDefaultsFTP(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, 2121, cfg.FTP.Port)
	require.Equal(t, "2122-2140", cfg.FTP.PassivePortRange)
	require.NotNil(t, cfg.FTP.Enabled)
	require.True(t, *cfg.FTP.Enabled)
}

func TestCameraProtocolNormalization_RtspH264(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "rtsp_h264", URL: "rtsp://192.168.1.10/stream"}}}
	cfg.ApplyDefaults()
	require.Equal(t, "rtsp", cfg.Cameras[0].Protocol)
	require.Equal(t, "h264", cfg.Cameras[0].Encoding)
}

func TestCameraProtocolNormalization_RtspMjpeg(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "rtsp_mjpeg", URL: "rtsp://192.168.1.10/stream"}}}
	cfg.ApplyDefaults()
	require.Equal(t, "rtsp", cfg.Cameras[0].Protocol)
	require.Equal(t, "mjpeg", cfg.Cameras[0].Encoding)
}

func TestCameraProtocolNormalization_HttpJpeg(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "http_jpeg", URL: "http://192.168.1.10/capture"}}}
	cfg.ApplyDefaults()
	require.Equal(t, "http", cfg.Cameras[0].Protocol)
	require.Equal(t, "jpeg", cfg.Cameras[0].Encoding)
}

func TestCameraEncodingDefault_Rtsp(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "rtsp", URL: "rtsp://192.168.1.10/stream"}}}
	cfg.ApplyDefaults()
	require.Equal(t, "h264", cfg.Cameras[0].Encoding) // default for rtsp
}

func TestCameraEncodingDefault_Http(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "http", URL: "http://192.168.1.10/capture"}}}
	cfg.ApplyDefaults()
	require.Equal(t, "jpeg", cfg.Cameras[0].Encoding) // default for http
}

func TestValidateONVIFEndpointAutoPopulated(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{ID: "c1", Protocol: "onvif", URL: "http://192.168.1.100/onvif/device_service"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestStreamingDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, "webrtc", cfg.Streaming.DefaultProtocol)
	require.NotNil(t, cfg.Streaming.WebRTC.Enabled)
	require.True(t, *cfg.Streaming.WebRTC.Enabled)
	require.Equal(t, 2, cfg.Streaming.WebRTC.MaxViewers)
	require.Equal(t, "60s", cfg.Streaming.WebRTC.IdleTimeout)
	require.NotNil(t, cfg.Streaming.FLV.Enabled)
	require.True(t, *cfg.Streaming.FLV.Enabled)
	require.Equal(t, 10, cfg.Streaming.FLV.MaxViewers)
	require.Equal(t, "60s", cfg.Streaming.FLV.IdleTimeout)
	require.Equal(t, 1, cfg.Streaming.FLV.GOPCacheSize)
}

func TestStreamingDefaultProtocolInvalid(t *testing.T) {
	cfg := &Config{Streaming: StreamingConfig{DefaultProtocol: "rtmp"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "streaming.default_protocol")
}

func TestStreamingDefaultProtocolBrowserPlayers(t *testing.T) {
	for _, protocol := range []string{"ws-flv", "flv", "wasm", "fmp4", "webrtc"} {
		cfg := &Config{Streaming: StreamingConfig{DefaultProtocol: protocol}}
		cfg.ApplyDefaults()
		require.Equal(t, protocol, cfg.Streaming.DefaultProtocol)
		require.NoError(t, Validate(cfg), protocol)
	}
}

func TestWebRTCMaxViewersTooLow(t *testing.T) {
	cfg := &Config{Streaming: StreamingConfig{WebRTC: WebRTCConfig{MaxViewers: 0}}}
	cfg.ApplyDefaults()
	cfg.Streaming.WebRTC.MaxViewers = 0 // override default
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "streaming.webrtc.max_viewers")
}

func TestWebRTCMaxViewersTooHigh(t *testing.T) {
	cfg := &Config{Streaming: StreamingConfig{WebRTC: WebRTCConfig{MaxViewers: 11}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "streaming.webrtc.max_viewers")
}

func TestFLVMaxViewersTooLow(t *testing.T) {
	cfg := &Config{Streaming: StreamingConfig{FLV: FLVConfig{MaxViewers: 0}}}
	cfg.ApplyDefaults()
	cfg.Streaming.FLV.MaxViewers = 0 // override default
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "streaming.flv.max_viewers")
}

func TestFLVMaxViewersTooHigh(t *testing.T) {
	cfg := &Config{Streaming: StreamingConfig{FLV: FLVConfig{MaxViewers: 51}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "streaming.flv.max_viewers")
}

func TestFLVGOPCacheSizeNegative(t *testing.T) {
	cfg := &Config{Streaming: StreamingConfig{FLV: FLVConfig{GOPCacheSize: -1}}}
	cfg.ApplyDefaults()
	cfg.Streaming.FLV.GOPCacheSize = -1 // override default
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "streaming.flv.gop_cache_size")
}

func TestHealthDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, "720h", cfg.Health.EventsRetention, "default events_retention should be 720h (30 days)")
	require.Equal(t, "5m", cfg.Health.Alerts.Cooldown, "default cooldown should be 5m")
	require.False(t, cfg.Health.Alerts.MQTT, "default mqtt alerts should be false")
	require.Equal(t, "30s", cfg.Health.Layer1.OfflineThreshold, "default offline_threshold should be 30s")
	require.Equal(t, 0.5, cfg.Health.Layer2.BitrateChangeThreshold, "default bitrate_change_threshold should be 0.5")
	require.Equal(t, 5, cfg.Health.Layer2.MinFPS, "default min_fps should be 5")
	require.Equal(t, "60s", cfg.Health.Layer2.MaxIDRInterval, "default max_idr_interval should be 60s")
	require.Equal(t, "10s", cfg.Health.Layer2_5.FreezeTimeout, "default freeze_timeout should be 10s")
	require.Equal(t, "10s", cfg.Health.Layer2_5.FreezeTimeout, "default freeze_timeout should be 10s")
	require.False(t, cfg.Health.AutoRemediation.Enabled, "default auto_remediation should be disabled")
	require.Equal(t, 3, cfg.Health.AutoRemediation.MaxRestartsPerHour, "default max_restarts_per_hour should be 3")
	require.Equal(t, 5, cfg.Health.AutoRemediation.CooldownMinutes, "default cooldown_minutes should be 5")
	require.Equal(t, 1, cfg.Health.AutoRemediation.BlacklistHours, "default blacklist_hours should be 1")
	require.Equal(t, 10, cfg.Health.AutoRemediation.GlobalMaxPerMin, "default global_max_per_min should be 10")
}

func TestHealthValidConfig(t *testing.T) {
	cfg := &Config{
		Health: HealthConfig{
			Enabled:         true,
			EventsRetention: "360h",
			Alerts: HealthAlertsConfig{
				Cooldown: "10m",
				MQTT:     true,
			},
			Layer1: HealthLayer1Config{
				OfflineThreshold: "60s",
			},
			Layer2: HealthLayer2Config{
				BitrateChangeThreshold: 0.3,
				MinFPS:                 10,
				MaxIDRInterval:         "15s",
			},
			Layer2_5: HealthLayer2_5Config{
				FreezeTimeout: "20s",
			},
			AutoRemediation: HealthAutoRemediationConfig{
				Enabled:            true,
				MaxRestartsPerHour: 5,
				CooldownMinutes:    10,
				BlacklistHours:     2,
				GlobalMaxPerMin:    20,
			},
		},
	}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err)
}

func TestHealthValidationInvalidEventsRetention(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, EventsRetention: "not-a-duration"}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "health.events_retention")
}

func TestHealthValidationInvalidCooldown(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, Alerts: HealthAlertsConfig{Cooldown: "bad"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "health.alerts.cooldown")
}

func TestHealthValidationInvalidOfflineThreshold(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, Layer1: HealthLayer1Config{OfflineThreshold: "bad"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "health.layer1.offline_threshold")
}

func TestHealthValidationInvalidBitrateChangeThreshold(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, Layer2: HealthLayer2Config{BitrateChangeThreshold: 1.5}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bitrate_change_threshold")
}

func TestHealthValidationInvalidMinFPS(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, Layer2: HealthLayer2Config{MinFPS: 0}}}
	cfg.ApplyDefaults()
	cfg.Health.Layer2.MinFPS = 0 // override default
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "min_fps")
}

func TestHealthValidationInvalidMaxIDRInterval(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, Layer2: HealthLayer2Config{MaxIDRInterval: "bad"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "health.layer2.max_idr_interval")
}

func TestHealthValidationInvalidFreezeTimeout(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: true, Layer2_5: HealthLayer2_5Config{FreezeTimeout: "bad"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "health.layer2_5.freeze_timeout")
}

func TestHealthValidationDisabledSkips(t *testing.T) {
	cfg := &Config{Health: HealthConfig{Enabled: false, EventsRetention: "bad", Layer1: HealthLayer1Config{OfflineThreshold: "bad"}}}
	cfg.ApplyDefaults()
	err := Validate(cfg)
	require.NoError(t, err, "validation should be skipped when health is disabled")
}

func TestAutoRemediationDefaults(t *testing.T) {
	// When no auto_remediation section in YAML, defaults should apply
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.False(t, cfg.Health.AutoRemediation.Enabled, "auto_remediation should be disabled by default")
	require.Equal(t, 3, cfg.Health.AutoRemediation.MaxRestartsPerHour)
	require.Equal(t, 5, cfg.Health.AutoRemediation.CooldownMinutes)
	require.Equal(t, 1, cfg.Health.AutoRemediation.BlacklistHours)
	require.Equal(t, 10, cfg.Health.AutoRemediation.GlobalMaxPerMin)
}

func TestAutoRemediationConfig(t *testing.T) {
	// When auto_remediation section has explicit values, they should be preserved
	cfg := &Config{
		Health: HealthConfig{
			AutoRemediation: HealthAutoRemediationConfig{
				Enabled:            true,
				MaxRestartsPerHour: 5,
				CooldownMinutes:    10,
				BlacklistHours:     2,
				GlobalMaxPerMin:    20,
			},
		},
	}
	cfg.ApplyDefaults()
	require.True(t, cfg.Health.AutoRemediation.Enabled)
	require.Equal(t, 5, cfg.Health.AutoRemediation.MaxRestartsPerHour)
	require.Equal(t, 10, cfg.Health.AutoRemediation.CooldownMinutes)
	require.Equal(t, 2, cfg.Health.AutoRemediation.BlacklistHours)
	require.Equal(t, 20, cfg.Health.AutoRemediation.GlobalMaxPerMin)
}

func TestAutoRemediationValidation(t *testing.T) {
	t.Run("max_restarts_per_hour = 0 with enabled", func(t *testing.T) {
		cfg := &Config{
			Health: HealthConfig{
				Enabled: true,
				AutoRemediation: HealthAutoRemediationConfig{
					Enabled:            true,
					MaxRestartsPerHour: 0,
					CooldownMinutes:    5,
					BlacklistHours:     1,
					GlobalMaxPerMin:    10,
				},
			},
		}
		cfg.ApplyDefaults()
		cfg.Health.AutoRemediation.MaxRestartsPerHour = 0 // override default
		err := Validate(cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "max_restarts_per_hour")
	})

	t.Run("cooldown_minutes = 0 with enabled", func(t *testing.T) {
		cfg := &Config{
			Health: HealthConfig{
				Enabled: true,
				AutoRemediation: HealthAutoRemediationConfig{
					Enabled:            true,
					MaxRestartsPerHour: 3,
					CooldownMinutes:    0,
					BlacklistHours:     1,
					GlobalMaxPerMin:    10,
				},
			},
		}
		cfg.ApplyDefaults()
		cfg.Health.AutoRemediation.CooldownMinutes = 0 // override default
		err := Validate(cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "cooldown_minutes")
	})

	t.Run("disabled with zero values passes", func(t *testing.T) {
		cfg := &Config{
			Health: HealthConfig{
				Enabled: true,
				AutoRemediation: HealthAutoRemediationConfig{
					Enabled: false,
				},
			},
		}
		cfg.ApplyDefaults()
		err := Validate(cfg)
		require.NoError(t, err, "validation should pass when auto_remediation is disabled")
	})
}

func TestAudioEnabledDefaultTrueForH264(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{
		ID: "c1", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://192.168.1.10/stream",
	}}}
	cfg.ApplyDefaults()
	require.True(t, cfg.Cameras[0].AudioEnabled, "audio_enabled should default to true for H.264 recorders")
}

func TestAudioEnabledRejectedForMJPEG(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{
		ID: "c1", Protocol: "rtsp", Encoding: "mjpeg", URL: "rtsp://192.168.1.10/stream",
		AudioEnabled: true,
	}}}
	cfg.ApplyDefaults()
	require.False(t, cfg.Cameras[0].AudioEnabled, "MJPEG cameras have no audio source")
}

func TestAudioEnabledRejectedForHTTPJPEG(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{
		ID: "c1", Protocol: "http", Encoding: "jpeg", URL: "http://192.168.1.10/capture",
		AudioEnabled: true,
	}}}
	cfg.ApplyDefaults()
	require.False(t, cfg.Cameras[0].AudioEnabled, "HTTP-JPEG cameras have no audio source")
}

func TestAudioEnabledAllowedForRTSPH264(t *testing.T) {
	cfg := &Config{Cameras: []CameraConfig{{
		ID: "c1", Protocol: "rtsp", Encoding: "h264", URL: "rtsp://192.168.1.10/stream",
		AudioEnabled: true,
	}}}
	cfg.ApplyDefaults()
	require.True(t, cfg.Cameras[0].AudioEnabled, "RTSP H.264 cameras should support audio")
}

func TestAudioEnabledAllowedForONVIF(t *testing.T) {
	cfg := &Config{
		Cameras: []CameraConfig{{
			ID: "c1", Protocol: "onvif", Encoding: "h264", URL: "http://192.168.1.100/onvif/device_service",
			AudioEnabled: true,
		}},
	}
	cfg.ApplyDefaults()
	require.True(t, cfg.Cameras[0].AudioEnabled, "ONVIF H.264 cameras should support audio")
}

func TestAudioEnabledAllowedForXiaomi(t *testing.T) {
	cfg := &Config{
		Cameras: []CameraConfig{{
			ID: "c1", Protocol: "xiaomi", Encoding: "h264", URL: "xiaomi://device",
			AudioEnabled: true,
		}},
		Xiaomi: XiaomiConfig{Token: "test", Region: "cn"},
	}
	cfg.ApplyDefaults()
	require.True(t, cfg.Cameras[0].AudioEnabled, "Xiaomi cameras should support audio")
}

func TestMetricsAuthIsConfigured(t *testing.T) {
	t.Helper()
	require.False(t, MetricsAuthConfig{}.IsConfigured(), "empty config should not be configured")
	require.False(t, MetricsAuthConfig{Username: "user"}.IsConfigured(), "username only should not be configured")
	require.False(t, MetricsAuthConfig{Password: "pass"}.IsConfigured(), "password only should not be configured")
	require.True(t, MetricsAuthConfig{Username: "metrics", Password: "secret"}.IsConfigured(), "username+password should be configured")
	require.True(t, MetricsAuthConfig{Username: "metrics", PasswordHash: "$2a$10$xxxx"}.IsConfigured(), "username+hash should be configured")
}

func TestMetricsAuthInConfigYAML(t *testing.T) {
	t.Helper()
	yaml := `
server:
  listen: ":9090"
auth:
  username: admin
  password: admin12345
metrics_auth:
  username: metrics
  password: metpass
`
	tmp := t.TempDir()
	path := filepath.Join(tmp, "test.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0644))
	cfg, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, "metrics", cfg.MetricsAuth.Username)
	require.Equal(t, "metpass", cfg.MetricsAuth.Password)
	require.True(t, cfg.MetricsAuth.IsConfigured())
}

func TestWebSocketConfig(t *testing.T) {
	yaml := `
websocket:
  max_viewers: 5
  write_buf_size: 200
  idle_timeout: 30s
`
	path := writeTempYAML(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, 5, cfg.WebSocket.MaxViewers)
	require.Equal(t, 200, cfg.WebSocket.WriteBufSize)
	require.Equal(t, 30*time.Second, cfg.WebSocket.IdleTimeout)
}

func TestWebSocketConfigDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	require.Equal(t, 10, cfg.WebSocket.MaxViewers)
	require.Equal(t, 100, cfg.WebSocket.WriteBufSize)
	require.Equal(t, 60*time.Second, cfg.WebSocket.IdleTimeout)
}

func TestWebSocketConfigValidation(t *testing.T) {
	t.Run("max_viewers = 0", func(t *testing.T) {
		cfg := &Config{WebSocket: WebSocketConfig{MaxViewers: 0}}
		cfg.ApplyDefaults()
		cfg.WebSocket.MaxViewers = 0 // override default
		err := Validate(cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "websocket.max_viewers")
	})
	t.Run("write_buf_size = 0", func(t *testing.T) {
		cfg := &Config{WebSocket: WebSocketConfig{WriteBufSize: 0}}
		cfg.ApplyDefaults()
		cfg.WebSocket.WriteBufSize = 0 // override default
		err := Validate(cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "websocket.write_buf_size")
	})
	t.Run("idle_timeout = 0", func(t *testing.T) {
		cfg := &Config{WebSocket: WebSocketConfig{IdleTimeout: 0}}
		cfg.ApplyDefaults()
		cfg.WebSocket.IdleTimeout = 0 // override default
		err := Validate(cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "websocket.idle_timeout")
	})
	t.Run("valid config passes", func(t *testing.T) {
		cfg := &Config{WebSocket: WebSocketConfig{MaxViewers: 5, WriteBufSize: 200, IdleTimeout: 30 * time.Second}}
		cfg.ApplyDefaults()
		err := Validate(cfg)
		require.NoError(t, err)
	})
}

func TestAIConfig(t *testing.T) {
	yaml := `
ai:
  inference_timeout_ms: 30000
  frame_skip_rate: 3
  confidence_threshold: 0.5
  model_path: /models/yolo.onnx
`
	path := writeTempYAML(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, 30000, cfg.AI.InferenceTimeoutMs)
	require.Equal(t, 3, cfg.AI.FrameSkipRate)
	require.Equal(t, 0.5, cfg.AI.ConfidenceThreshold)
}

func TestAIConfigDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	// Verify AI defaults are applied
	require.Equal(t, 30000, cfg.AI.InferenceTimeoutMs)
	require.Equal(t, 3, cfg.AI.FrameSkipRate)
	require.Equal(t, 0.3, cfg.AI.ConfidenceThreshold)
	require.Equal(t, "disabled", cfg.AI.Backend)
}

func TestVoIPConfiguration(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	cfg.VoIP.Enable = true
	require.Equal(t, "0.0.0.0:5070", cfg.VoIP.SipListenAddr)
	require.NoError(t, Validate(cfg))
	cfg.Media.Mode = "http"
	require.ErrorContains(t, Validate(cfg), "embedded")
	cfg.Media.Mode = "embedded"
	cfg.VoIP.MediaPortMax = cfg.VoIP.MediaPortMin - 1
	require.ErrorContains(t, Validate(cfg), "port range")
}

func TestConfigExampleDocumentsOptionalConfigFields(t *testing.T) {
	path := filepath.Join("..", "..", "config", "config.example.yaml")
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(b)
	for _, field := range []string{
		"rtsp_auth_method:", "rtsp_username:", "rtsp_password:",
		"media_port:", "whep_on_demand_enabled:",
		"sip_tls_listen_addr:", "sip_wss_listen_addr:",
		"auto_stop_no_view_sec:", "default_protocol:",
		"database_migration_target:", "allowed_cidrs:",
		"websocket:", "remote_log:", "metrics_auth:", "snapshot:", "ai:",
	} {
		require.Contains(t, content, field, "config example missing "+field)
	}
	cfg, err := Load(path)
	require.NoError(t, err)
	require.True(t, cfg.Media.RTSPPublishTokenAuthEnabled())
	require.True(t, cfg.RTMP.RTMPPublishAuthEnabled())
	require.False(t, cfg.GB28181.WHEPOnDemandEnabled)
	require.False(t, cfg.RemoteLog.Enabled)
	require.False(t, cfg.AI.Enabled)
}

func TestRecordingEngineContracts(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	cfg.Media.Mode = "http"
	cfg.Media.RecordingEngine = RecordingLegacy
	cfg.Media.RecordingRoute = "auto"
	require.NoError(t, Validate(cfg))
	require.Equal(t, []string{"rtmp", "flv"}, cfg.Media.RecordingEngine.Routes("auto", ""))
	cfg.Media.RecordingRoute = "fmp4"
	require.ErrorContains(t, Validate(cfg), "recording_route")
	cfg.Media.RecordingRoute = "auto"
	cfg.Media.RecordingProfiles = map[string]RecordingProfile{"live": {Route: "fmp4", Video: "h265", Audio: "aac"}}
	require.ErrorContains(t, Validate(cfg), "profile")
	cfg.Media.RecordingEngine = RecordingV4
	require.NoError(t, Validate(cfg))
	require.Equal(t, []string{"rtmp", "flv", "fmp4"}, cfg.Media.RecordingEngine.Routes("auto", "aac"))
	cfg.Media.RecordingEngine = "unknown"
	require.Error(t, Validate(cfg))
}
