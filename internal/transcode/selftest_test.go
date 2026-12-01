package transcode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeMediaValidation(t *testing.T) {
	p := testProfile(t)
	good := []byte(`{"streams":[{"codec_type":"video","codec_name":"h264","width":320,"height":240},{"codec_type":"audio","codec_name":"aac","sample_rate":"48000","channels":1}]}`)
	if !validProbeMedia(good, p) {
		t.Fatal("valid output rejected")
	}
	for _, bad := range []string{`{}`, `{"streams":[]}`, strings.ReplaceAll(string(good), "h264", "hevc"), strings.ReplaceAll(string(good), "48000", "8000"), strings.ReplaceAll(string(good), "320", "9999")} {
		if validProbeMedia([]byte(bad), p) {
			t.Fatal("invalid output accepted")
		}
	}
	p.Video = VideoSpec{Codec: "copy"}
	p.Audio = AudioSpec{Codec: "copy"}
	if !validProbeMedia(good, p) {
		t.Fatal("valid copy fixture rejected")
	}
	if validProbeMedia([]byte(strings.ReplaceAll(string(good), "48000", "8000")), p) {
		t.Fatal("copy fixture with wrong audio accepted")
	}
	if validProbeMedia([]byte(strings.ReplaceAll(string(good), "h264", "hevc")), p) {
		t.Fatal("copy fixture with wrong video accepted")
	}
}
func TestBoundedProbeOutput(t *testing.T) {
	b := &boundedOutput{limit: 4}
	if n, err := b.Write([]byte("123456")); n != 6 || err != nil {
		t.Fatal("must drain entire write")
	}
	_, _ = b.Write([]byte("789"))
	if string(b.Bytes()) != "1234" {
		t.Fatal("output exceeded bound")
	}
}
func TestFFmpegRealSelfTest(t *testing.T) {
	if os.Getenv("NVR_TRANSCODE_MEDIA_TEST") != "1" {
		t.Skip("set NVR_TRANSCODE_MEDIA_TEST=1 to run installed FFmpeg")
	}
	ffmpeg, err := ResolveTool("", "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	ffprobe, err := ResolveTool("", "ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	for _, audio := range []string{"aac", "none"} {
		t.Run(audio, func(t *testing.T) {
			p := testProfile(t)
			if audio == "none" {
				p.Audio = AudioSpec{Codec: "none"}
			}
			report, err := ProbeFFmpeg(context.Background(), ToolPaths{FFmpeg: ffmpeg, FFprobe: ffprobe}, p, CommandProbeRunner{})
			if err != nil {
				t.Fatal(err)
			}
			if !report.CanEnable {
				t.Fatalf("self-test failed: %+v", report.Checks)
			}
			for _, check := range report.Checks {
				if check.Name == "engine_roundtrip" && check.Status != NotTested {
					t.Fatal("self-test must not claim network validation")
				}
			}
		})
	}
}

func TestFFmpegRealCopySelfTest(t *testing.T) {
	if os.Getenv("NVR_TRANSCODE_MEDIA_TEST") != "1" {
		t.Skip("set NVR_TRANSCODE_MEDIA_TEST=1 to run installed FFmpeg")
	}
	for _, tc := range []struct{ name, video, audio string }{
		{"video_copy_audio_aac", "copy", "aac"},
		{"video_copy_no_audio", "copy", "none"},
		{"video_h264_audio_copy", "h264", "copy"},
		{"video_copy_audio_copy", "copy", "copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultProfile("ffmpeg")
			if tc.video == "copy" {
				p.Video = VideoSpec{Codec: "copy"}
			}
			if tc.audio != "aac" {
				p.Audio = AudioSpec{Codec: tc.audio}
			}
			report, err := ProbeFFmpeg(context.Background(), (Config{}).Tools(), p, CommandProbeRunner{})
			if err != nil {
				t.Fatal(err)
			}
			if !report.CanEnable {
				t.Fatalf("copy probe failed: %+v", report.Checks)
			}
			for _, check := range report.Checks {
				if check.Name == "engine_roundtrip" && check.Status != NotTested {
					t.Fatal("local probe claimed engine roundtrip")
				}
			}
		})
	}
}

func TestFFmpegRealScaleKeepsAspectAndEvenDimensions(t *testing.T) {
	if os.Getenv("NVR_TRANSCODE_MEDIA_TEST") != "1" {
		t.Skip("set NVR_TRANSCODE_MEDIA_TEST=1 to run installed FFmpeg")
	}
	ffmpeg, err := ResolveTool("", "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	ffprobe, err := ResolveTool("", "ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, size    string
		width, height int
	}{
		{"width limited", "320x180", 120, 66},
		{"height limited", "97x161", 42, 72},
		{"odd dimensions within bounds", "97x61", 96, 60},
		{"no upscaling", "72x48", 72, 48},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			v := testProfile(t).Video
			v.MaxWidth, v.MaxHeight = 120, 72
			output := filepath.Join(t.TempDir(), "out.mp4")
			args := []string{"-hide_banner", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=" + tc.size + ":rate=8", "-frames:v", "1"}
			args = append(args, ffmpegVideoArgs(v, "1")...)
			args = append(args, "-an", output)
			runner := CommandProbeRunner{}
			if _, err := runner.Run(ctx, ffmpeg, args...); err != nil {
				t.Fatal(err)
			}
			data, err := runner.Run(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height,sample_aspect_ratio", "-of", "json", output)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Streams []struct {
					Width, Height int
					AspectRatio   string `json:"sample_aspect_ratio"`
				}
			}
			if json.Unmarshal(data, &result) != nil || len(result.Streams) != 1 {
				t.Fatalf("invalid media probe output: %s", data)
			}
			s := result.Streams[0]
			if s.Width != tc.width || s.Height != tc.height || s.AspectRatio != "1:1" {
				t.Fatalf("expected %dx%d square pixels, got %dx%d (%s)", tc.width, tc.height, s.Width, s.Height, s.AspectRatio)
			}
		})
	}
}
