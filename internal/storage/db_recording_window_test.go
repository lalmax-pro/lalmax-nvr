package storage

import (
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestIssue259WindowOverlap(t *testing.T) {
	db := newTestDB(t)
	ctx := t.Context()
	start := time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)
	for _, item := range []struct {
		id       string
		from, to time.Duration
	}{
		{"prior", -3 * time.Hour, -2 * time.Hour},
		{"long", -2 * time.Hour, time.Second},
		{"inside", time.Second, 2 * time.Second},
		{"after", 2 * time.Second, 3 * time.Second},
	} {
		require.NoError(t, db.InsertRecording(ctx, &model.Recording{ID: item.id, CameraID: "C", StreamID: "A", FilePath: "/" + item.id + ".mp4", Format: model.FormatH264, StartedAt: start.Add(item.from), EndedAt: start.Add(item.to), Duration: (item.to - item.from).Seconds(), FileSize: 1}))
	}
	f := model.RecordingFilter{CameraID: "C", StreamID: "A", StartTime: start, EndTime: start.Add(2 * time.Second), SortBy: "started_at", SortOrder: "asc"}
	for _, overlap := range []bool{false, true, false} {
		f.Overlap = overlap
		rows, e := db.ListRecordings(ctx, f)
		require.NoError(t, e)
		count, e := db.CountRecordingsWithFilter(ctx, f)
		require.NoError(t, e)
		require.Len(t, rows, count)
		if overlap {
			require.Len(t, rows, 2)
			require.Equal(t, "long", rows[0].ID)
			require.Equal(t, "inside", rows[1].ID)
		} else {
			require.Len(t, rows, 2)
			require.Equal(t, "inside", rows[0].ID)
			require.Equal(t, "after", rows[1].ID)
		}
	}
}
