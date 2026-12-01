package storage

import (
	"context"
	"fmt"
)

type columnMigration struct {
	name       string
	definition string
	backfill   string
}

const (
	recordingBackfillMarker      = "recording_backfills_v1"
	recordingBackfillIsComplete  = "SELECT EXISTS(SELECT 1 FROM schema_meta WHERE key = ? AND value = '1')"
	backfillRecordingMergeStatus = `UPDATE recordings SET merge_status = 'merged'
		WHERE merged = 1 AND (merge_status IS NULL OR merge_status IN ('', 'pending'))`
	backfillRecordingStreamID = `UPDATE recordings SET stream_id = camera_id
		WHERE (stream_id = '' OR stream_id IS NULL) AND camera_id <> ''`
)

// SQLite must roll back ADD COLUMN if the corresponding data conversion fails.
// A failed conversion must remain eligible for retry at the next startup.
func (d *DB) migrateColumns(ctx context.Context, table string, columns ...columnMigration) error {
	lookup, execute := d.queryRowContext, d.execContext
	query := `SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`
	commit := func() error { return nil }
	if d.driver == DriverSQLite {
		tx, err := d.beginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		lookup, execute, commit = tx.QueryRowContext, tx.ExecContext, tx.Commit
	} else {
		schema := "current_schema()"
		if d.driver == DriverMySQL {
			schema = "DATABASE()"
		}
		query = "SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema = " + schema +
			" AND table_name = ? AND column_name = ?)"
	}
	for _, column := range columns {
		var exists bool
		if err := lookup(ctx, query, table, column.name).Scan(&exists); err != nil {
			return fmt.Errorf("inspect column %s.%s: %w", table, column.name, err)
		}
		if exists {
			continue
		}
		if _, err := execute(ctx, "ALTER TABLE "+table+" ADD COLUMN "+column.name+" "+column.definition); err != nil {
			return fmt.Errorf("add column %s.%s: %w", table, column.name, err)
		}
		if column.backfill != "" {
			if _, err := execute(ctx, column.backfill); err != nil {
				return fmt.Errorf("backfill column %s.%s: %w", table, column.name, err)
			}
		}
	}
	return commit()
}

// Earlier builds could leave the new columns in place when a backfill failed.
// Repair those defaults once without replacing explicit stream IDs or statuses.
func (d *DB) repairLegacyRecordingBackfills(ctx context.Context) error {
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var complete bool
	if err := tx.QueryRowContext(ctx, recordingBackfillIsComplete, recordingBackfillMarker).Scan(&complete); err != nil {
		return err
	}
	if !complete {
		for _, statement := range []string{backfillRecordingMergeStatus, backfillRecordingStreamID} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("repair legacy recording backfills: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO schema_meta (key, value) VALUES (?, '1')", recordingBackfillMarker); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) migrateLegacyRecordingSchema(ctx context.Context, version string) error {
	if d.driver != DriverSQLite {
		if version == "2" {
			schema := "current_schema()"
			if d.driver == DriverMySQL {
				schema = "DATABASE()"
			}
			var count int
			if err := d.queryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = "+schema+
				" AND table_name = 'cameras' AND column_name = 'retention_days'").Scan(&count); err != nil {
				return err
			}
			if count == 0 {
				_, err := d.execContext(ctx, "ALTER TABLE cameras ADD COLUMN retention_days INTEGER DEFAULT 0")
				return err
			}
		}
		return nil
	}
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	columns := []struct{ table, name, definition string }{
		{"cameras", "description", "TEXT DEFAULT ''"},
		{"cameras", "location", "TEXT DEFAULT ''"},
		{"cameras", "brand", "TEXT DEFAULT ''"},
		{"cameras", "model", "TEXT DEFAULT ''"},
		{"cameras", "serial_number", "TEXT DEFAULT ''"},
		{"cameras", "retention_days", "INTEGER DEFAULT 0"},
		{"recordings", "merged", "INTEGER DEFAULT 0"},
	}
	for _, col := range columns {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)",
			col.table, col.name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			statement := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", col.table, col.name, col.definition)
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("add legacy column %s.%s: %w", col.table, col.name, err)
			}
		}
	}

	var pinned bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('recordings') WHERE name='pinned')").Scan(&pinned); err != nil {
		return err
	}
	if pinned {
		for _, statement := range []string{
			"UPDATE recordings SET merged = pinned",
			"DROP INDEX IF EXISTS idx_recordings_pinned",
			"ALTER TABLE recordings DROP COLUMN pinned",
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migrate pinned recordings: %w", err)
			}
		}
	}
	return tx.Commit()
}
