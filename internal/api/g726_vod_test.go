package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestG726ContinuousVOD(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprint(v2), func(t *testing.T) { checkVOD(t, v2) })
	}
}
func checkVOD(t *testing.T, v2 bool) {
	t.Helper()
	var cursor g726.Cursor
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	h, db := um74NewHandler(t)
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	audio, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=700:sample_rate=8000", "-t", "2", "-c:a", "g726le", "-b:a", "40000", "-f", "g726le", "-").Output()
	require.NoError(t, err)
	require.Len(t, audio, 10000)
	paths := []string{filepath.Join(h.store.RootDir(), "a.mp4"), filepath.Join(h.store.RootDir(), "b.mp4")}
	for i, path := range paths {
		require.NoError(t, exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-t", "1", "-c:v", "libx264", "-threads", "1", path).Run())
		a := g726.Archive{Header: g726.Header{Version: 1, Bits: 5, SampleRate: 8000, Channels: 1, Segment: uint32(i), VideoDTSNS: int64(i) * 1e9}}
		require.NoError(t, a.Add(g726.Packet{Sequence: uint16(i), PTS: int64(i * 8000)}, audio[i*5000:(i+1)*5000]))
		if v2 {
			require.NoError(t, cursor.Checkpoint(&a))
		}
		require.NoError(t, a.Append(path))
		um74SeedRecording(t, db, fmt.Sprintf("rec%d", i), "cam", path, model.FormatH264, start.Add(time.Duration(i)*time.Second), time.Second)
	}
	routes := h.Routes()
	get := func(url string, status int) []byte {
		t.Helper()
		rr := doRequest(t, routes, "GET", url, nil, "", "")
		require.Equal(t, status, rr.Code, rr.Body.String())
		return rr.Body.Bytes()
	}
	base := "/api/cameras/cam/playback/"
	for _, list := range []string{"playlist.m3u8", "export.m3u8"} {
		get(base+list+um74VODQuery(start, start.Add(2*time.Second)), 200)
	}
	for i := range paths {
		prefix := base + fmt.Sprintf("rec%d/", i)
		file := append(get(prefix+"init.mp4", 200), get(prefix+"f0-24.m4s", 200)...)
		cmd := exec.Command(ff, "-v", "error", "-xerror", "-i", "-", "-map", "0:v", "-map", "0:a", "-f", "null", "-")
		cmd.Stdin = bytes.NewReader(file)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	require.NoError(t, os.Remove(paths[0]))
	if v2 {
		get(base+"rec1/init.mp4", 200)
		part := get(base+"rec1/f0-24.m4s", 200)
		if chrome := os.Getenv("V4_CHROME"); chrome != "" {
			checkBrowserAudio(t, chrome, append(get(base+"rec1/init.mp4", 200), part...))
		}
	} else {
		get(base+"rec1/init.mp4", 422)
	}
	raw, err := os.ReadFile(paths[1])
	require.NoError(t, err)
	require.Equal(t, raw, get("/api/recordings/rec1/download", 200))
}

// Exercise the actual response bytes after the predecessor has been removed.
func checkBrowserAudio(t *testing.T, chrome string, mp4 []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<video autoplay src="/video.mp4"></video><script>
const v=document.querySelector("video");
v.onended=()=>fetch("/result?status="+(v.webkitAudioDecodedByteCount>0 && v.getVideoPlaybackQuality().totalVideoFrames>=24?"ok":"missing")+"-"+v.webkitAudioDecodedByteCount+"-"+v.getVideoPlaybackQuality().totalVideoFrames);
v.onerror=()=>fetch("/result?status=error"+v.error.code);
</script>`)
		case "/video.mp4":
			http.ServeContent(w, r, "video.mp4", time.Time{}, bytes.NewReader(mp4))
		case "/result":
			select {
			case result <- r.URL.Query().Get("status"):
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--disable-background-networking", "--disable-sync", "--no-first-run", "--mute-audio", "--autoplay-policy=no-user-gesture-required", "--user-data-dir="+t.TempDir(), srv.URL)
	require.NoError(t, cmd.Start())
	defer func() { cancel(); _ = cmd.Wait() }()
	select {
	case got := <-result:
		t.Log(got)
		require.Contains(t, got, "ok-")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
