package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestIssue259MergeReceipts(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "resume.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Init(ctx))
	start := time.Now().UTC().Truncate(time.Hour)
	rec := func(id string, from, to int) *model.Recording {
		return &model.Recording{ID: id, CameraID: "cam", StreamID: "main", Format: model.FormatH264, FilePath: id + ".mp4",
			StartedAt: start.Add(time.Duration(from) * time.Minute), EndedAt: start.Add(time.Duration(to) * time.Minute),
			Duration: float64(to-from) * 60, Source: &model.RecordingSource{SessionID: "source", BindingRevision: "v1"}}
	}
	for i, id := range []string{"a", "b", "c", "d"} {
		require.NoError(t, db.InsertRecording(ctx, rec(id, i, i+1)))
	}
	check := func(old, cam, stream string, archive bool, sec int, want string) {
		t.Helper()
		got, err := db.ResolveMergeResume(ctx, cam, stream, archive, old, start.Add(time.Duration(sec)*time.Second))
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	require.NoError(t, db.SetRecordingLocked(ctx, "b", true))
	require.Error(t, db.MergeAndReplaceRecordings(ctx, rec("ab", 0, 2), []string{"a", "b"}))
	var n int
	require.NoError(t, db.DB().QueryRow("SELECT COUNT(*) FROM recording_merge_receipts").Scan(&n))
	require.Zero(t, n)
	require.NoError(t, db.SetRecordingLocked(ctx, "b", false))
	require.NoError(t, db.MergeAndReplaceRecordings(ctx, rec("ab", 0, 2), []string{"a", "b"}))
	check("a", "cam", "", false, 12, "ab")
	check("a", "other", "", false, 12, "")
	check("a", "cam", "sub", false, 12, "")
	check("a", "cam", "", true, 12, "")
	check("a", "cam", "", false, 60, "")
	check("b", "cam", "main", false, 60, "ab")
	require.NoError(t, db.GrowMergedRecording(ctx, rec("ab", 0, 3), []string{"c"}))
	check("c", "cam", "", false, 125, "ab")
	require.NoError(t, db.MergeAndReplaceRecordings(ctx, rec("final", 0, 4), []string{"ab", "d"}))
	check("a", "cam", "", false, 12, "final")
	check("c", "cam", "", false, 125, "final")
	_, err = db.DB().Exec("UPDATE recordings SET stream_id='sub' WHERE id='final'")
	require.NoError(t, err)
	check("a", "cam", "", false, 12, "")
	_, err = db.DB().Exec("UPDATE recordings SET stream_id='main', source_snapshot='{}' WHERE id='final'")
	require.NoError(t, err)
	check("a", "cam", "", false, 12, "")
	require.NoError(t, db.DeleteRecording(ctx, "final"))
	require.NoError(t, db.DB().QueryRow("SELECT COUNT(*) FROM recording_merge_receipts").Scan(&n))
	require.Zero(t, n)
}
