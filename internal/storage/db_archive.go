package storage

import (
	"context"
	"database/sql"
)

// lockCameraArchiveState serializes index publication with archive and restore.
// A missing camera is valid for unmanaged stream recordings.
func lockCameraArchiveState(ctx context.Context, tx *dialectTx, cameraID string) (archived, exists bool, err error) {
	query := "SELECT archived FROM cameras WHERE id=?"
	if tx.db.driver == DriverSQLite {
		if _, err := tx.ExecContext(ctx, "UPDATE cameras SET archived=archived WHERE id=?", cameraID); err != nil {
			return false, false, err
		}
	} else {
		query += " FOR UPDATE"
	}
	var state sql.NullBool
	err = tx.QueryRowContext(ctx, query, cameraID).Scan(&state)
	if err == sql.ErrNoRows {
		return false, false, nil
	}
	return state.Bool, err == nil, err
}

// ArchiveCameraRuntime commits camera and recording visibility together.
func (d *DB) ArchiveCameraRuntime(ctx context.Context, cameraID string) (int64, error) {
	return d.archiveCameraRuntime(ctx, cameraID, false)
}

// ArchiveOfflineCamera releases only the camera's own default binding, in the
// same transaction as visibility. A moved camera is not an offline default.
func (d *DB) ArchiveOfflineCamera(ctx context.Context, cameraID string) (int64, error) {
	return d.archiveCameraRuntime(ctx, cameraID, true)
}
func (d *DB) archiveCameraRuntime(ctx context.Context, cameraID string, release bool) (int64, error) {
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	archived, exists, err := lockCameraArchiveState(ctx, tx, cameraID)
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, sql.ErrNoRows
	}
	if release {
		if archived {
			return 0, ErrCameraStreamBindingChanged
		}
		var raw sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT extras_json FROM cameras WHERE id=?", cameraID).Scan(&raw); err != nil {
			return 0, err
		}
		extras, err := unmarshalCameraExtras(raw.String)
		if err != nil {
			return 0, err
		}
		if extras.StreamID != "" && extras.StreamID != cameraID {
			return 0, ErrCameraStreamBindingChanged
		}
		if _, err := claimRuntimeStream(ctx, tx, cameraID, cameraID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM stream_bindings WHERE stream_id=? AND camera_id=?", cameraID, cameraID); err != nil {
			return 0, err
		}
	}
	if !archived {
		if _, err := tx.ExecContext(ctx, "UPDATE cameras SET archived=1, archived_at=datetime('now') WHERE id=?", cameraID); err != nil {
			return 0, err
		}
	}
	result, err := tx.ExecContext(ctx, "UPDATE recordings SET archived=1 WHERE camera_id=? AND COALESCE(archived,0)=0", cameraID)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	d.invalidateRecordingsCache()
	return count, nil
}

// ArchiveCameraDB marks a camera as archived in the database.
func (d *DB) ArchiveCameraDB(ctx context.Context, cameraID string) error {
	_, err := d.execContext(ctx,
		"UPDATE cameras SET archived=1, archived_at=datetime('now') WHERE id=?",
		cameraID)
	return err
}

// UnarchiveCameraDB marks a camera as active in the database again.
func (d *DB) UnarchiveCameraDB(ctx context.Context, cameraID string) error {
	result, err := d.execContext(ctx,
		"UPDATE cameras SET archived=0, archived_at=NULL WHERE id=? AND archived=1",
		cameraID)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ArchiveAllRecordings marks all non-archived recordings for a camera as archived.
// Returns the number of rows affected.
func (d *DB) ArchiveAllRecordings(ctx context.Context, cameraID string) (int64, error) {
	result, err := d.execContext(ctx,
		"UPDATE recordings SET archived=1 WHERE camera_id=? AND archived=0",
		cameraID)
	if err != nil {
		return 0, err
	}
	d.invalidateRecordingsCache()
	return result.RowsAffected()
}

// UnarchiveAllRecordings marks all archived recordings for a camera as active again.
func (d *DB) UnarchiveAllRecordings(ctx context.Context, cameraID string) (int64, error) {
	result, err := d.execContext(ctx,
		"UPDATE recordings SET archived=0 WHERE camera_id=? AND archived=1",
		cameraID)
	if err != nil {
		return 0, err
	}
	d.invalidateRecordingsCache()
	return result.RowsAffected()
}

// GetArchiveGroupStats returns recording count and total file size for an archived camera.
func (d *DB) GetArchiveGroupStats(ctx context.Context, cameraID string) (count int, totalSize int64, err error) {
	err = d.queryRowContext(ctx,
		"SELECT COUNT(*), COALESCE(SUM(file_size),0) FROM recordings WHERE camera_id=? AND archived=1",
		cameraID).Scan(&count, &totalSize)
	return
}

// GetCameraRecordingStats returns recording count and total file size for a non-archived camera.
func (d *DB) GetCameraRecordingStats(ctx context.Context, cameraID string) (count int, totalSize int64, err error) {
	err = d.queryRowContext(ctx,
		"SELECT COUNT(*), COALESCE(SUM(file_size),0) FROM recordings WHERE camera_id=? AND archived=0",
		cameraID).Scan(&count, &totalSize)
	return
}

// SetArchiveRetention updates the archive_retention_days for an archived camera.
func (d *DB) SetArchiveRetention(ctx context.Context, cameraID string, retentionDays int) error {
	result, err := d.execContext(ctx,
		"UPDATE cameras SET archive_retention_days=? WHERE id=? AND archived=1",
		retentionDays, cameraID)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}
