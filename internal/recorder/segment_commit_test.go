package recorder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

// Exercise the live HEVC writer, real storage layout and SQLite replay. A
// temporarily unavailable index must not announce an unqueryable recording,
// lose the final payload, or later recover it as generic H.264.
func TestHEVCWriterRecoversExactIndexAfterFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := storage.NewManager(dir)
	require.NoError(t, err)
	bad := &hjDB{err: errors.New("index unavailable")}
	bus := event.NewEventBus(4)
	seg, reconnect := make(chan event.Event, 4), make(chan event.Event, 4)
	require.NoError(t, bus.Subscribe(event.TopicSegmentCompleted, seg, 4))
	require.NoError(t, bus.Subscribe(event.TopicRecorderReconnected, reconnect, 4))
	writer := NewH265Recorder(H265Config{CameraID: "north_gate", StreamID: "main-stream", DB: bad, EventBus: bus}, store)
	hxFeedH265(writer, testVPS265, testSPS265, testPPS265, hx265CRA)
	require.NotNil(t, writer.muxer)
	path := writer.curFinalPath
	writer.hasPendingReconnect = true
	writer.disconnectedAt = time.Now().Add(-time.Minute)
	writer.reconnectTime = time.Now().Add(-time.Second).UTC()
	writer.gapReason = "test reconnect"
	writer.closeCurrentSegment()
	require.FileExists(t, path)
	require.Empty(t, seg)
	require.Empty(t, reconnect)
	calls, records := bad.snapshot()
	require.Equal(t, 1, calls)
	require.Empty(t, records)
	db, err := storage.Open(ctx, storage.DatabaseOptions{Driver: storage.DriverSQLite, DSN: filepath.Join(dir, "index.db")})
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	reopened, err := storage.NewManager(dir)
	require.NoError(t, err)
	n, err := reopened.RecoverPendingRecordings(ctx, db)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = reopened.RecoverPendingRecordings(ctx, db)
	require.NoError(t, err)
	require.Zero(t, n)
	rows, err := db.ListRecordings(ctx, model.RecordingFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	r := rows[0]
	require.Equal(t, "north_gate", r.CameraID)
	require.Equal(t, "main-stream", r.StreamID)
	require.Equal(t, model.FormatH265, r.Format)
	require.Equal(t, path, r.FilePath)
	require.Positive(t, r.FrameCount)
	require.Positive(t, r.FileSize)
	require.Equal(t, writer.gapReason, r.GapReason)
	require.True(t, writer.reconnectTime.Equal(r.ReconnectedAt))
	require.NotEmpty(t, r.ID)
}

func TestTimelapsePartialOutputNeverBecomesRecording(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	db := &hjDB{}
	writer := NewTimelapseRecorder(TimelapseRecorderConfig{CameraID: "yard", DB: db}, store)
	tmp, final, err := store.CreateSegment("yard", "mjpeg")
	require.NoError(t, err)
	_, err = store.WriteFrame(tmp, generateTestJPEG())
	require.NoError(t, err)
	writer.runFF = func(_ context.Context, _ string, _ []string, output string) error {
		require.NoFileExists(t, final+"_timelapse.mp4")
		require.NoError(t, os.WriteFile(output, []byte("partial"), 0600))
		return errors.New("encoding stopped")
	}
	writer.mergeSegment(tmp, final, time.Now(), 1, "yard")
	require.NoFileExists(t, final+"_timelapse.mp4")
	require.NoFileExists(t, final+"_timelapse.mp4.tmp")
	require.DirExists(t, final+".timelapse-frames")
	calls, _ := db.snapshot()
	require.Zero(t, calls)
}
