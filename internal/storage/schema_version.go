package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// Previous releases used 34 as an intermediate value and finished at 33.
// Use a new marker and publish it only after initialization succeeds.
const CurrentSchemaVersion = 35

func (d *DB) SchemaVersion(ctx context.Context) (int, error) {
	d.dbMu.RLock()
	defer d.dbMu.RUnlock()
	if d.driver != DriverSQLite {
		return 0, errors.New("schema version is only available for local SQLite")
	}
	var value string
	if err := d.db.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key='schema_version'").Scan(&value); err != nil {
		return 0, err
	}
	version, err := strconv.Atoi(value)
	if err != nil || version < 1 || strconv.Itoa(version) != value {
		return 0, fmt.Errorf("invalid database schema version %q", value)
	}
	return version, nil
}

// UpdateSchemaVersion confirms the recording tables used during OTA alongside
// the version marker, which alone cannot attest an older migration completed.
func (d *DB) UpdateSchemaVersion(ctx context.Context) (int, error) {
	version, err := d.SchemaVersion(ctx)
	if err != nil {
		return 0, err
	}
	var complete bool
	if err := d.queryRowContext(ctx, recordingBackfillIsComplete, recordingBackfillMarker).Scan(&complete); err != nil {
		return 0, err
	}
	if !complete {
		return 0, errors.New("legacy recording backfills have not completed")
	}
	if err := d.checkUpdateSchemaTables(ctx); err != nil {
		return 0, err
	}
	return version, nil
}

func (d *DB) checkUpdateSchemaTables(ctx context.Context) error {
	for _, table := range []struct{ name, columns string }{
		{"recordings", recordingSelectCols + ", created_at"},
		{"recording_plans", "id, stream_id, name, enabled, mode, created_at, updated_at"},
		{"recording_plan_windows", "plan_id, day_of_week, start_time, end_time"},
		{"cameras", "id, protocol, encoding, rtsp_transport, archived, activation_state, extras_json"},
		{"created_streams", "stream_id, app_name, input_mode, source_url"},
	} {
		rows, err := d.queryContext(ctx, "SELECT "+table.columns+" FROM "+table.name+" LIMIT 0")
		if err != nil {
			return fmt.Errorf("verify update schema table %s: %w", table.name, err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("verify update schema table %s: %w", table.name, err)
		}
	}
	return nil
}

// checkSQLiteSchema runs before Init issues any schema or data changes.
// Databases without a version table continue through legacy initialization.
func (d *DB) checkSQLiteSchema(ctx context.Context) error {
	if d.driver != DriverSQLite {
		return nil
	}
	var exists bool
	if err := d.queryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='schema_meta')").Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	version, err := d.SchemaVersion(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if version > CurrentSchemaVersion {
		return fmt.Errorf("database schema %d is newer than supported schema %d", version, CurrentSchemaVersion)
	}
	return nil
}
