package api

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"github.com/stretchr/testify/require"
)

func sampleSnapshotJPEG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 80, 40)), nil))
	return b.Bytes()
}

func TestSnapshotSourceAndSize(t *testing.T) {
	raw := sampleSnapshotJPEG(t)
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Write(raw)
	}))
	defer srv.Close()
	h := newSnapshotTestHandler(t, srv, "front")
	router := h.Routes()
	get := func(q string) *httptest.ResponseRecorder {
		t.Helper()
		return doRequest(t, router, "GET", "/api/cameras/front/snapshot?"+q, nil, "", "")
	}
	for _, q := range []string{"source=file", "source=http://example.org", "width=0", "width=-5", "height=999999", "width=1.5"} {
		require.Equal(t, 400, get(q).Code, q)
	}
	for _, q := range []string{"source=keyframe", "source=onvif", "source=substream", "source=stream"} {
		require.Equal(t, 503, get(q).Code, q)
	}
	require.Zero(t, count.Load())
	for range 2 {
		rr := get("source=url&width=40&height=40")
		require.Equal(t, 200, rr.Code)
		require.Equal(t, "url", rr.Header().Get("X-Snapshot-Source"))
		img, err := jpeg.Decode(rr.Body)
		require.NoError(t, err)
		require.Equal(t, image.Rect(0, 0, 40, 20), img.Bounds())
	}
	require.EqualValues(t, 1, count.Load())
	rr := get("source=auto")
	require.Equal(t, raw, rr.Body.Bytes())
	require.Equal(t, "url", rr.Header().Get("X-Snapshot-Source"))
}

func TestSnapshotSourceSettings(t *testing.T) {
	db, _, h, _ := api2mNewCamHandler(t, nil)
	router := h.Routes()
	create := func(extra string) *httptest.ResponseRecorder {
		t.Helper()
		return doRequest(t, router, "POST", "/api/cameras", strings.NewReader(`{"name":"front","protocol":"rtsp","url":"rtsp://cam.test/live","enabled":false,`+extra+`}`), "", "")
	}
	for _, bad := range []string{`"snapshot_source":"invalid"`, `"snapshot_url":"file:///tmp/i.jpg"`, `"snapshot_url":"http://other.test/img"`, `"snapshot_url":"http://me:pwd@cam.test/img"`} {
		require.Equal(t, 400, create(bad).Code, bad)
	}
	rr := create(`"snapshot_source":"url","snapshot_url":"http://cam.test/img?secret=foo"`)
	require.Equal(t, 201, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `"snapshot_source":"url"`)
	require.Contains(t, rr.Body.String(), `"snapshot_url_configured":true`)
	require.NotContains(t, rr.Body.String(), "secret")

	cams, err := db.ListCameraConfigs(t.Context())
	require.NoError(t, err)
	require.Len(t, cams, 1)
	require.Equal(t, "url", cams[0].SnapshotSource)
	require.Equal(t, "http://cam.test/img?secret=foo", cams[0].SnapshotURL)
	update := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return doRequest(t, router, "PUT", "/api/cameras/"+cams[0].ID, strings.NewReader(body), "", "")
	}
	require.Equal(t, 400, update(`{"snapshot_source":"unknown"}`).Code)
	require.Equal(t, 400, update(`{"snapshot_url":"https://wrong.test/image"}`).Code)
	rr = update(`{"snapshot_source":"keyframe"}`)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `"snapshot_url_configured":true`)
	require.NotContains(t, rr.Body.String(), "secret")
	rr = update(`{"snapshot_source":"auto","snapshot_url":""}`)
	require.Equal(t, 200, rr.Code)
	cams, err = db.ListCameraConfigs(t.Context())
	require.NoError(t, err)
	require.Empty(t, cams[0].SnapshotURL)
	require.Equal(t, "auto", cams[0].SnapshotSource)
}

type previewTestEngine struct {
	*api3HAEngine
	app, id string
	frame   media.Keyframe
}

func (e *previewTestEngine) SnapshotKeyframe(app, id string, _ time.Duration) (media.Keyframe, error) {
	e.app, e.id = app, id
	if len(e.frame.Data) == 0 {
		return media.Keyframe{}, media.ErrStreamStopped
	}
	return e.frame, nil
}

func TestSnapshotSourceBindingAndPublication(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "snap.jpg"), sampleSnapshotJPEG(t), 0600))
	script := api2mFFmpegStub(t, dir, "encode.sh", `cd "$(dirname "$0")"
 echo run >>calls
 cat >/dev/null
 cat snap.jpg`)
	db, store := setupTestDB(t)
	cfg := &config.Config{Cameras: []config.CameraConfig{{ID: "front", StreamID: "real", SubStreamURL: "rtsp://cam/sub", SnapshotSource: "keyframe"}}, Transcoding: transcode.Config{FFmpegPath: script}}
	h := NewHandler(db, store, noopAuthMW(), cfg, camera.NewCameraManager(cfg, store, db, ""), "", nil, nil)
	engine := &previewTestEngine{api3HAEngine: api3HAEngineFor(), frame: media.Keyframe{Codec: "h264", Data: []byte("test"), ReceivedAt: time.Now(), Generation: "1"}}
	h.SetMediaEngine(engine)
	router := h.Routes()
	pub, err := db.GetHomeAssistantSettings(t.Context())
	require.NoError(t, err)
	pub.Enabled = true
	pub.Streams = []storage.HomeAssistantPublication{{StreamID: "real", AppName: "live"}}
	require.NoError(t, db.SaveHomeAssistantSettings(t.Context(), pub))
	const ha = "/api/integrations/home-assistant/streams/real/snapshot"
	const normal = "/api/cameras/front/snapshot"
	for _, path := range []string{normal, ha} {
		rr := doRequest(t, router, "GET", path, nil, "", "")
		require.Equal(t, 200, rr.Code, rr.Body.String())
		require.Equal(t, "keyframe", rr.Header().Get("X-Snapshot-Source"))
		require.Equal(t, "real", engine.id)
		require.Equal(t, "live", engine.app)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	require.NoError(t, err)
	require.Equal(t, "run\n", string(calls))
	rr := doRequest(t, router, "GET", normal+"?source=substream", nil, "", "")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, media.SubStreamID("real"), engine.id)
	// A change to an unavailable transcoded output must not leak a cached original.
	pub.Streams[0].TranscodeJobID = "missing"
	require.NoError(t, db.SaveHomeAssistantSettings(t.Context(), pub))
	require.Equal(t, 503, doRequest(t, router, "GET", ha, nil, "", "").Code)
	pub.Streams[0].TranscodeJobID = ""
	require.NoError(t, db.SaveHomeAssistantSettings(t.Context(), pub))
	engine.frame.Data = nil
	require.Equal(t, 503, doRequest(t, router, "GET", normal, nil, "", "").Code)
	require.Equal(t, 503, doRequest(t, router, "GET", ha+"?source=keyframe", nil, "", "").Code)
	pub.Enabled = false
	require.NoError(t, db.SaveHomeAssistantSettings(t.Context(), pub))
	require.Equal(t, 404, doRequest(t, router, "GET", ha, nil, "", "").Code)
}
