package storage

import (
	"context"
	"database/sql"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestAIAlarmInsertConcurrentReplay(t *testing.T) {
	db, ctx := setupEventsTest(t)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Init(ctx))

	var notifications atomic.Int32
	db.SetEventNotifier(func(event model.Event) {
		if event.HasSnapshot {
			notifications.Add(1)
		}
	})
	alarm := model.Event{
		CameraID: "front-door", Type: "ai_intrusion", Message: "Intrusion detected: person",
		Metadata: `{"rule_id":"person-near-entrance","label":"person"}`, StartedAt: time.Now().UTC(),
	}
	image := []byte{1, 2, 3}
	type result struct {
		id      int64
		created bool
		err     error
	}
	const workers = 10
	results := make(chan result, workers)
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			id, created, err := db.InsertAIAlarm(ctx, "same-event", alarm, image)
			results <- result{id, created, err}
		})
	}
	group.Wait()
	close(results)

	events, total, err := db.ListEvents(ctx, EventsFilter{CameraID: alarm.CameraID})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Len(t, events, 1)
	require.True(t, events[0].HasSnapshot)
	require.Equal(t, alarm.Metadata, events[0].Metadata)
	created := 0
	for attempt := range results {
		require.NoError(t, attempt.err)
		require.Equal(t, events[0].ID, attempt.id)
		if attempt.created {
			created++
		}
	}
	require.Equal(t, 1, created)
	require.EqualValues(t, 1, notifications.Load())

	snapshot, err := db.GetEventSnapshot(ctx, events[0].ID)
	require.NoError(t, err)
	require.Equal(t, image, snapshot)
	require.NoError(t, db.DeleteEvent(ctx, events[0].ID))
	snapshot, err = db.GetEventSnapshot(ctx, events[0].ID)
	require.NoError(t, err)
	require.Empty(t, snapshot)
}

func TestCopyAIAlarmSnapshotBatch(t *testing.T) {
	source, ctx := setupEventsTest(t)
	t.Cleanup(func() { _ = source.Close() })
	dest, _ := setupEventsTest(t)
	t.Cleanup(func() { _ = dest.Close() })

	image := make([]byte, 2<<20)
	var lastID int64
	for i := range 9 {
		alarm := model.Event{CameraID: "camera", Type: "ai_intrusion", StartedAt: time.Now().UTC()}
		var err error
		lastID, _, err = source.InsertAIAlarm(ctx, strconv.Itoa(i), alarm, image)
		require.NoError(t, err)
	}
	executor := &countingAlarmCopy{migrationExecutor: dest.DB()}
	copied, err := copyTable(ctx, source, DriverSQLite, executor, "events")
	require.NoError(t, err)
	require.EqualValues(t, 9, copied)
	require.Equal(t, 2, executor.inserts)
	snapshot, err := dest.GetEventSnapshot(ctx, lastID)
	require.NoError(t, err)
	require.Equal(t, image, snapshot)
}

type countingAlarmCopy struct {
	migrationExecutor
	inserts int
}

func (c *countingAlarmCopy) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	c.inserts++
	return c.migrationExecutor.ExecContext(ctx, query, args...)
}
