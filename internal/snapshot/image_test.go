package snapshot

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func checkJPEG(t *testing.T, data []byte, err error, width, height int) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	pic, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if pic.Bounds() != image.Rect(0, 0, width, height) {
		t.Fatalf("got %v, want %dx%d", pic.Bounds(), width, height)
	}
}

func TestFromImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, nil); err != nil {
		t.Fatal(err)
	}
	out, err := FromImage(raw.Bytes(), Size{240, 160})
	checkJPEG(t, out, err, 120, 80)
	if !bytes.Equal(out, raw.Bytes()) {
		t.Fatal("unnecessary JPEG re-encoding")
	}
	out, err = FromImage(raw.Bytes(), Size{Width: 60})
	checkJPEG(t, out, err, 60, 40)
	raw.Reset()
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	out, err = FromImage(raw.Bytes(), Size{Width: 100, Height: 20})
	checkJPEG(t, out, err, 30, 20)
	if _, err := FromImage([]byte("<html>login</html>"), Size{}); err == nil {
		t.Fatal("accepted non-image")
	}
	if _, err := FromImage(raw.Bytes(), Size{Width: -1}); err == nil {
		t.Fatal("accepted negative width")
	}
}

func TestFFmpegCapture(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	for _, tc := range []struct{ codec, encoder, format string }{{"h264", "libx264", "h264"}, {"h265", "libx265", "hevc"}, {"stream", "flv", "flv"}} {
		t.Run(tc.codec, func(t *testing.T) {
			cmd := exec.CommandContext(ctx, bin, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=1", "-frames:v", "1", "-c:v", tc.encoder, "-threads", "1", "-f", tc.format, "pipe:1")
			raw, err := cmd.Output()
			if err != nil {
				if e, ok := err.(*exec.ExitError); ok && strings.Contains(string(e.Stderr), "Unknown encoder") {
					t.Skipf("no %s", tc.encoder)
				}
				t.Fatal(err)
			}
			if tc.codec == "stream" {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(raw) }))
				defer server.Close()
				out, err := FromStream(ctx, bin, server.URL+"/camera.flv", Size{Height: 90})
				checkJPEG(t, out, err, 160, 90)
				return
			}
			out, err := FromKeyframe(ctx, bin, tc.codec, raw, Size{Width: 160, Height: 160})
			checkJPEG(t, out, err, 160, 90)
			out, err = FromKeyframe(ctx, bin, tc.codec, raw, Size{Width: 640})
			checkJPEG(t, out, err, 320, 180)
		})
	}
}

func TestRejectInvalidInputs(t *testing.T) {
	if _, err := FromKeyframe(t.Context(), "ffmpeg", "file", []byte("invalid"), Size{}); err == nil {
		t.Fatal("accepted invalid codec")
	}
	if _, err := FromStream(t.Context(), "ffmpeg", "file:///secret", Size{}); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("invalid stream URL handling")
	}
}
