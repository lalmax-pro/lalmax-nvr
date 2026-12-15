package recorder

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestIssue259JPEGBurst(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	path, _, err := store.CreateSegment("cam", "mjpeg")
	require.NoError(t, err)
	for i := 0; i < 64; i++ {
		_, err = store.WriteFrame(path, []byte{byte(i)})
		require.NoError(t, err)
	}
	files, err := os.ReadDir(path)
	require.NoError(t, err)
	require.Len(t, files, 64)
	for i, file := range files {
		data, err := os.ReadFile(filepath.Join(path, file.Name()))
		require.NoError(t, err)
		require.Equal(t, []byte{byte(i)}, data)
	}
}

func TestIssue259JPEGReconnect(t *testing.T) {
	frame := generateTestJPEG()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary=fixture")
		hjWriteMultipartFrame(w, "fixture", frame, true)
	}))
	defer srv.Close()
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	db := &hjDB{}
	r := NewHTTPJPEGRecorder(HTTPJPEGConfig{CameraID: "cam", URL: srv.URL, SegmentDur: time.Hour, DB: db}, store)
	for i := 0; i < 2; i++ {
		err, connected := r.connectAndStream(context.Background())
		require.True(t, connected)
		require.Error(t, err)
	}
	r.closeCurrentSegment()
	_, rows := db.snapshot()
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.Equal(t, 1, row.FrameCount)
		require.NotNil(t, row.Source)
	}
	require.NotEqual(t, rows[0].Source.SessionID, rows[1].Source.SessionID)
}

func TestIssue259JPEGNoLength(t *testing.T) {
	frame := generateTestJPEG()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary=fixture")
		for i := 0; i < 4; i++ {
			hjWriteMultipartFrame(w, "fixture", frame, false)
		}
		w.Write([]byte("--fixture--\r\n"))
	}))
	defer srv.Close()
	store := newHJStore(t)
	r := NewHTTPJPEGRecorder(HTTPJPEGConfig{CameraID: "cam", URL: srv.URL, SegmentDur: time.Hour}, store)
	_, connected := r.connectAndStream(context.Background())
	require.True(t, connected)
	frames, _, _ := store.snapshot()
	require.Equal(t, 4, frames)
}

func TestIssue259JPEGHandoff(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	db, err := storage.New(filepath.Join(t.TempDir(), "fixture.db"))
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "cam", "cam", "rtsp", "mjpeg", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "cam", "A"))
	b, err := db.GetStreamBinding(ctx, "A")
	require.NoError(t, err)
	require.NotNil(t, b)
	r := NewMJPEGRecorder(MJPEGConfig{CameraID: "cam", StreamID: "A", DB: db, SegmentDur: time.Hour}, store)
	r.begin(store, "cam", "A", "rtsp-mjpeg")
	defer r.finish(r.closeCurrentSegment)
	start := time.Now().Add(-time.Minute)
	write := func(i int, losses int64) error {
		_, err := r.write(jpegFrame{data: generateTestJPEG(), captured: start.Add(time.Duration(i) * time.Second), losses: losses}, store, db, "cam", "A", time.Hour, r.closeCurrentSegment)
		return err
	}
	require.NoError(t, write(0, 0))
	require.NoError(t, write(1, 0))
	require.NoError(t, write(3, 1))
	next := store.BeginWriter("other", "A", "group")
	defer next.Release()
	require.True(t, next.Admit())
	require.NoError(t, db.SetCameraStream(ctx, "cam", "B"))
	require.NoError(t, write(4, 1))
	require.ErrorIs(t, write(5, 1), storage.ErrCameraStreamBindingChanged)
	rows, err := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "cam", StreamID: "A"})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.NotNil(t, row.Source)
		require.Equal(t, b.Revision, row.Source.BindingRevision)
		require.NotEmpty(t, row.Source.TrackHash)
		if row.GapReason == "" {
			require.Equal(t, 2, row.FrameCount)
			require.InDelta(t, 2, row.Duration, 0.001)
			require.WithinDuration(t, start, row.StartedAt, time.Millisecond)
		} else {
			require.Equal(t, "queue_overflow", row.GapReason)
			require.Equal(t, 1, row.FrameCount)
		}
	}
}

func TestIssue259DefaultCameraMoved(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	db, err := storage.New(filepath.Join(t.TempDir(), "fixture.db"))
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "cam", "cam", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "cam", "B"))
	for _, route := range []string{"rtsp", "rtsp-mjpeg", "http-jpeg", "group"} {
		obs := store.BeginWriter("cam", "cam", route)
		_, err := sourceAtOpen(obs, db, "cam", "cam")
		obs.Release()
		if route == "group" {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, storage.ErrCameraStreamBindingChanged)
		}
	}
}

type stalledJPEGStore struct {
	*hjStore
	entered, release chan struct{}
	once             sync.Once
}

func (s *stalledJPEGStore) WriteFrame(path string, data []byte) (int, error) {
	s.once.Do(func() { close(s.entered); <-s.release })
	return s.hjStore.WriteFrame(path, data)
}

func TestIssue259JPEGLiveWhileBlocked(t *testing.T) {
	frame := generateTestJPEG()
	store := &stalledJPEGStore{hjStore: newHJStore(t), entered: make(chan struct{}), release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary=fixture")
		hjWriteMultipartFrame(w, "fixture", frame, true)
		w.(http.Flusher).Flush()
		select {
		case <-store.entered:
		case <-req.Context().Done():
			return
		}
		hjWriteMultipartFrame(w, "fixture", frame, true)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := NewHTTPJPEGRecorder(HTTPJPEGConfig{CameraID: "cam", URL: srv.URL, SegmentDur: time.Hour}, store)
	r.Hub = model.NewStreamHub()
	live := make(chan struct{}, 2)
	require.NoError(t, r.Hub.Subscribe("watch", func(_ int64, _ [][]byte) { live <- struct{}{} }))
	defer r.Hub.Unsubscribe("watch")
	done := make(chan struct{})
	go func() { defer close(done); r.connectAndStream(ctx) }()
	defer func() { close(store.release); <-done }()
	for i := 0; i < 2; i++ {
		select {
		case <-live:
		case <-ctx.Done():
			t.Fatal("live stalled behind disk")
		}
	}
	frames, _, _ := store.snapshot()
	require.Zero(t, frames)
}
