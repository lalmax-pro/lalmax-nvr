package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

type commitIndexFunc func(context.Context, *model.Recording) error

func (f commitIndexFunc) InsertRecordingWithRetry(ctx context.Context, r *model.Recording, _ int, _ time.Duration) error {
	return f(ctx, r)
}

func TestRecordingIntentReplaysExactMetadata(t *testing.T) {
	ctx := t.Context()
	for _, format := range []model.Format{model.FormatH265, model.FormatMJPEG, "timelapse", model.FormatAAC} {
		t.Run(string(format), func(t *testing.T) {
			m, err := NewManager(t.TempDir())
			require.NoError(t, err)
			cam := "stream_owner_with_underlines"
			tmp, path, err := m.CreateSegment(cam, string(format))
			require.NoError(t, err)
			blob := []byte("sample media")
			switch format {
			case model.FormatMJPEG:
				require.NoError(t, os.WriteFile(filepath.Join(tmp, "001.jpg"), blob, 0600))
			case "timelapse":
				info, err := os.Stat(tmp)
				require.NoError(t, err)
				require.True(t, info.IsDir())
				require.NoError(t, os.Rename(tmp, path+".timelapse-frames"))
				require.NoError(t, os.WriteFile(filepath.Join(path+".timelapse-frames", "frame.jpg"), blob, 0600))
				path += "_timelapse.mp4"
				tmp = path + ".tmp"
				fallthrough
			default:
				require.NoError(t, os.WriteFile(tmp, blob, 0600))
			}
			start := time.Date(2026, 4, 5, 6, 7, 8, 9, time.UTC)
			rec := model.Recording{ID: "original-segment-id", CameraID: cam, StreamID: "different-publisher", FilePath: path, Format: format, StartedAt: start, EndedAt: start.Add(3 * time.Second), Duration: 3, FrameCount: 21, ReconnectedAt: start, GapReason: "reconnected"}
			offline := errors.New("database unavailable")
			err = m.CommitRecording(ctx, tmp, &rec, commitIndexFunc(func(context.Context, *model.Recording) error { return offline }))
			require.ErrorIs(t, err, offline)
			require.FileExists(t, filepath.Join(m.intentDir(), (recordingIntent{Recording: model.Recording{CameraID: cam, FilePath: filepath.Base(path)}}).name()))
			require.Equal(t, int64(len(blob)), rec.FileSize)
			restarted, err := NewManager(m.rootDir)
			require.NoError(t, err)
			db := newTestDB(t)
			n, err := restarted.ReconcileOrphanedFiles(ctx, db, nil) // recovery does not depend on configured cameras
			require.NoError(t, err)
			require.Equal(t, 1, n)
			if format == "timelapse" {
				require.NoDirExists(t, strings.TrimSuffix(path, "_timelapse.mp4")+".timelapse-frames")
			}
			got, err := db.GetRecording(ctx, rec.ID)
			require.NoError(t, err)
			require.NotNil(t, got)
			require.Equal(t, rec.CameraID, got.CameraID)
			require.Equal(t, rec.FilePath, got.FilePath)
			require.Equal(t, rec.StreamID, got.StreamID)
			require.Equal(t, rec.Format, got.Format)
			require.Equal(t, rec.Duration, got.Duration)
			require.Equal(t, rec.FileSize, got.FileSize)
			require.Equal(t, rec.FrameCount, got.FrameCount)
			require.Equal(t, rec.GapReason, got.GapReason)
			require.True(t, rec.StartedAt.Equal(got.StartedAt))
			require.True(t, rec.EndedAt.Equal(got.EndedAt))
			require.True(t, rec.ReconnectedAt.Equal(got.ReconnectedAt))
			n, err = restarted.RecoverPendingRecordings(ctx, db)
			require.NoError(t, err)
			require.Zero(t, n)
		})
	}
}

func TestRecordingIntentRecoversClosedTempAndCommittedRow(t *testing.T) {
	db := newTestDB(t)
	m, err := NewManager(t.TempDir())
	require.NoError(t, err)
	ctx := t.Context()
	tmp, path, err := m.CreateSegment("cam_1", "h264")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tmp, []byte("media"), 0600))
	start := time.Now().UTC()
	p := recordingIntent{Version: 1, Temp: filepath.Base(tmp), Recording: model.Recording{ID: "index-me", CameraID: "cam_1", StreamID: "sub", FilePath: filepath.Base(path), Format: model.FormatH264, FileSize: 5, FrameCount: 1, StartedAt: start, EndedAt: start.Add(time.Second), Duration: 1}}
	// Crash window: intent synced, file not renamed yet.
	require.NoError(t, m.writeIntent(p))
	n, err := m.RecoverPendingRecordings(ctx, db)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.FileExists(t, path)
	require.NoFileExists(t, tmp)
	// Crash window: DB insert committed but process had not retired the intent.
	require.NoError(t, m.writeIntent(p))
	n, err = m.RecoverPendingRecordings(ctx, db)
	require.NoError(t, err)
	require.Zero(t, n)
	require.NoFileExists(t, filepath.Join(m.intentDir(), p.name()))
}

func TestRecordingIntentRejectsStalePayloadAndConcurrentReplay(t *testing.T) {
	ctx := t.Context()
	db := newTestDB(t)
	m, err := NewManager(t.TempDir())
	require.NoError(t, err)
	tmp, path, err := m.CreateSegment("cam", "h264")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tmp, []byte("media"), 0600))
	rec := model.Recording{ID: "a", CameraID: "cam", FilePath: path, Format: model.FormatH264, StartedAt: time.Now(), EndedAt: time.Now()}
	hold := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- m.CommitRecording(ctx, tmp, &rec, commitIndexFunc(func(ctx context.Context, r *model.Recording) error {
			close(hold)
			<-resume
			return db.InsertRecording(ctx, r)
		}))
	}()
	select {
	case <-hold:
	case err := <-done:
		t.Fatalf("commit failed early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("commit failed to reach indexer")
	}
	n, replayErr := m.RecoverPendingRecordings(ctx, db)
	close(resume)
	require.NoError(t, <-done)
	require.NoError(t, replayErr)
	require.Zero(t, n)
	got, err := db.GetRecording(ctx, "a")
	require.NoError(t, err)
	require.NotNil(t, got)
	// Refuse a missing temp or an already published destination; never call DB.
	called := false
	err = m.CommitRecording(ctx, tmp, &rec, commitIndexFunc(func(context.Context, *model.Recording) error { called = true; return nil }))
	require.Error(t, err)
	require.False(t, called)
}

func TestLegacyReconcileUnderscoredOwner(t *testing.T) {
	ctx := t.Context()
	db := newTestDB(t)
	m, err := NewManager(t.TempDir())
	require.NoError(t, err)
	cam := "north_parking_1"
	tmp, final, err := m.CreateSegment(cam, "h264")
	require.NoError(t, err)
	_, err = m.WriteFrame(tmp, []byte("recording"))
	require.NoError(t, err)
	require.NoError(t, m.CloseSegment(tmp, final))
	count, err := m.ReconcileOrphanedFiles(ctx, db, map[string]bool{cam: true})
	require.NoError(t, err)
	require.Equal(t, 1, count)
}
