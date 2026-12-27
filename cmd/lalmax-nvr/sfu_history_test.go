package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestSFUMeetHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	open := func() *storage.DB {
		d, err := storage.New(path)
		require.NoError(t, err)
		require.NoError(t, d.Init(context.Background()))
		return d
	}
	h := meetAttendance{db: open()}
	key := sfuinvite.Key{RoomID: "daily", Generation: "one"}
	first := h.join(key, "例会")
	last := h.join(key, "例会")
	h.record("one", "output", "screen")
	first()
	first()
	rows, err := h.db.RecentMeetings(context.Background())
	require.NoError(t, err)
	require.Empty(t, rows)
	last()
	require.NoError(t, h.db.Close())
	d := open()
	defer d.Close()
	rows, err = d.RecentMeetings(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, 2, rows[0].Peak)
	require.Equal(t, "例会", rows[0].Title)
	require.Equal(t, "output", rows[0].Recordings[0].StreamID)
	require.GreaterOrEqual(t, rows[0].EndedAt, rows[0].StartedAt)
}
