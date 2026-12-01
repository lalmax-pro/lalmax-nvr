package storage

import (
	"context"
	"database/sql/driver"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
)

func TestInitRefusesFutureSQLiteSchemaBeforeDDL(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "future.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	_, err = db.execContext(ctx, "CREATE TABLE schema_meta (key TEXT PRIMARY KEY, value TEXT)")
	require.NoError(t, err)
	_, err = db.execContext(ctx, "INSERT INTO schema_meta VALUES ('schema_version', ?)", strconv.Itoa(CurrentSchemaVersion+1))
	require.NoError(t, err)
	require.ErrorContains(t, db.Init(ctx), "newer than supported")
	var ownTables int
	require.NoError(t, db.queryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name='cameras'").Scan(&ownTables))
	require.Zero(t, ownTables)
}

func TestInitRetriesLegacyPinnedMigrationWithoutLosingFlag(t *testing.T) {
	ctx := context.Background()
	path := covLegacyDB(t, t.TempDir(), "partial.db", "2", true)
	db, err := New(path)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	_, err = db.execContext(ctx, "CREATE INDEX legacy_custom_pinned ON recordings(pinned)")
	require.NoError(t, err)
	require.ErrorContains(t, db.Init(ctx), "migrate pinned recordings")
	version, err := db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, version)
	var pinned int
	require.NoError(t, db.queryRowContext(ctx, "SELECT pinned FROM recordings WHERE id='rec-legacy'").Scan(&pinned))
	require.Equal(t, 1, pinned)
	_, err = db.execContext(ctx, "DROP INDEX legacy_custom_pinned")
	require.NoError(t, err)
	require.NoError(t, db.Init(ctx))
	version, err = db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, version)
	var merged int
	var mergeStatus string
	require.NoError(t, db.queryRowContext(ctx, "SELECT merged, merge_status FROM recordings WHERE id='rec-legacy'").Scan(&merged, &mergeStatus))
	require.Equal(t, 1, merged)
	require.Equal(t, "merged", mergeStatus)
}

func TestInitRetriesInterruptedRecordingStreamIDBackfill(t *testing.T) {
	ctx := context.Background()
	path := covLegacyDB(t, t.TempDir(), "partial-stream-id.db", "33", false)
	db, err := New(path)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	_, err = db.execContext(ctx, `CREATE TRIGGER stop_stream_backfill BEFORE UPDATE ON recordings
		BEGIN SELECT RAISE(ABORT, 'injected recording update failure'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, db.Init(ctx), "backfill column recordings.stream_id")
	version, err := db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 33, version)
	var exists bool
	require.NoError(t, db.queryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('recordings') WHERE name='stream_id')").Scan(&exists))
	require.False(t, exists)

	_, err = db.execContext(ctx, "DROP TRIGGER stop_stream_backfill")
	require.NoError(t, err)
	require.NoError(t, db.Init(ctx))
	version, err = db.UpdateSchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, version)
	var streamID string
	require.NoError(t, db.queryRowContext(ctx, "SELECT stream_id FROM recordings WHERE id='rec-legacy'").Scan(&streamID))
	require.Equal(t, "cam1", streamID)
}

func TestInitRecoversAfterProcessExitDuringRecordingBackfill(t *testing.T) {
	const workerDB = "NVR_TEST_LEGACY_BACKFILL_DB"
	const interrupted = 81
	if path := os.Getenv(workerDB); path != "" {
		require.NoError(t, sqlite.RegisterScalarFunction("exit_during_recording_backfill", 1,
			func(_ *sqlite.FunctionContext, values []driver.Value) (driver.Value, error) {
				if values[0] != "cam1" {
					return nil, fmt.Errorf("unexpected backfilled stream ID: %v", values[0])
				}
				// The trigger runs after updating the row, before the
				// migration can commit. Exit without running Go defers.
				os.Exit(interrupted)
				return nil, nil
			}))
		db, err := New(path)
		require.NoError(t, err)
		defer db.Close()
		require.NoError(t, db.Init(t.Context()))
		t.Fatal("the migration returned before the exit checkpoint")
	}

	ctx := t.Context()
	path := covLegacyDB(t, t.TempDir(), "interrupted-backfill.db", "33", false)
	legacy, err := New(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = legacy.Close() })
	_, err = legacy.execContext(ctx, `CREATE TRIGGER interrupt_stream_backfill AFTER UPDATE OF stream_id ON recordings
		BEGIN SELECT exit_during_recording_backfill(NEW.stream_id); END`)
	require.NoError(t, err)
	require.NoError(t, legacy.Close())

	executable, err := os.Executable()
	require.NoError(t, err)
	workerCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	worker := exec.CommandContext(workerCtx, executable, "-test.run=^TestInitRecoversAfterProcessExitDuringRecordingBackfill$")
	worker.Env = append(os.Environ(), workerDB+"="+path)
	output, err := worker.CombinedOutput()
	var exited *exec.ExitError
	require.ErrorAs(t, err, &exited, "%s", output)
	require.Equal(t, interrupted, exited.ExitCode(), "%s", output)

	db, err := New(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var integrity, cameraID, filePath, startedAt string
	require.NoError(t, db.queryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity))
	require.Equal(t, "ok", integrity)
	version, err := db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 33, version)
	var migratedColumns int
	require.NoError(t, db.queryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('recordings')
		WHERE name IN ('stream_id', 'merge_status')`).Scan(&migratedColumns))
	require.Zero(t, migratedColumns)
	require.NoError(t, db.queryRowContext(ctx, `SELECT camera_id, file_path, CAST(started_at AS TEXT)
		FROM recordings WHERE id='rec-legacy'`).Scan(&cameraID, &filePath, &startedAt))
	require.Equal(t, "cam1", cameraID)
	require.Equal(t, "/r.mp4", filePath)
	require.Equal(t, "2024-01-01 00:00:00", startedAt)

	_, err = db.execContext(ctx, "DROP TRIGGER interrupt_stream_backfill")
	require.NoError(t, err)
	require.NoError(t, db.Init(ctx))
	version, err = db.UpdateSchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, version)
	var streamID string
	require.NoError(t, db.queryRowContext(ctx, "SELECT stream_id FROM recordings WHERE id='rec-legacy'").Scan(&streamID))
	require.Equal(t, "cam1", streamID)
}

func TestUpdateSchemaVersionRefusesIncompleteStampedDatabase(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "incomplete.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	require.NoError(t, db.Init(ctx))
	_, err = db.execContext(ctx, "ALTER TABLE created_streams DROP COLUMN source_url")
	require.NoError(t, err)
	version, err := db.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, version)
	_, err = db.UpdateSchemaVersion(ctx)
	require.ErrorContains(t, err, "verify update schema table created_streams")

	require.NoError(t, db.Init(ctx))
	version, err = db.UpdateSchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, version)
}

func TestInitRepairsRecordingBackfillsAlreadyStamped(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "unrepaired.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	require.NoError(t, db.Init(ctx))
	_, err = db.execContext(ctx, "DELETE FROM schema_meta WHERE key = ?", recordingBackfillMarker)
	require.NoError(t, err)
	_, err = db.execContext(ctx, `INSERT INTO cameras(id, name, protocol, url) VALUES ('cam1', 'Old', 'rtsp', 'rtsp://camera')`)
	require.NoError(t, err)
	_, err = db.execContext(ctx, `INSERT INTO recordings(id, camera_id, file_path, format, started_at, merged, merge_status, stream_id) VALUES
		('legacy', 'cam1', '/old.mp4', 'h264', '2024-01-01 00:00:00', 1, 'pending', ''),
		('configured', 'cam1', '/new.mp4', 'h264', '2024-01-01 00:01:00', 1, 'failed', 'derived')`)
	require.NoError(t, err)
	_, err = db.execContext(ctx, `CREATE TRIGGER stop_second_repair BEFORE UPDATE OF stream_id ON recordings
		BEGIN SELECT RAISE(ABORT, 'injected recording update failure'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, db.Init(ctx), "repair legacy recording backfills")
	_, err = db.UpdateSchemaVersion(ctx)
	require.ErrorContains(t, err, "backfills have not completed")
	check := func(id, stream, status string) {
		t.Helper()
		var streamID, mergeStatus string
		require.NoError(t, db.queryRowContext(ctx, "SELECT stream_id, merge_status FROM recordings WHERE id = ?", id).Scan(&streamID, &mergeStatus))
		require.Equal(t, stream, streamID)
		require.Equal(t, status, mergeStatus)
	}
	check("legacy", "", "pending")
	_, err = db.execContext(ctx, "DROP TRIGGER stop_second_repair")
	require.NoError(t, err)
	require.NoError(t, db.Init(ctx))
	version, err := db.UpdateSchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, version)
	check("legacy", "cam1", "merged")
	check("configured", "derived", "failed")
}
