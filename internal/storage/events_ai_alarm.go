package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

func (d *DB) initAIAlarmColumns(ctx context.Context) error {
	jpegType := "BLOB"
	switch d.driver {
	case DriverPostgres:
		jpegType = "BYTEA"
	case DriverMySQL:
		jpegType = "MEDIUMBLOB"
	}
	columns := []string{
		"alarm_key VARCHAR(64)",
		// MySQL's legacy events.metadata column may be VARCHAR(191).
		"alarm_metadata TEXT",
		"alarm_snapshot_jpeg " + jpegType,
	}
	for _, column := range columns {
		if _, err := d.execContext(ctx, "ALTER TABLE events ADD COLUMN "+column); err != nil {
			return fmt.Errorf("initialize AI alarm columns: %w", err)
		}
	}
	indexSQL := "CREATE UNIQUE INDEX IF NOT EXISTS idx_events_alarm_key ON events(alarm_key)"
	if d.driver == DriverMySQL {
		indexSQL = "CREATE UNIQUE INDEX idx_events_alarm_key ON events(alarm_key)"
	}
	_, err := d.execContext(ctx, indexSQL)
	var mysqlErr *mysql.MySQLError
	if d.driver == DriverMySQL && errors.As(err, &mysqlErr) && mysqlErr.Number == 1061 {
		return nil // MySQL reports an existing index as a duplicate key name.
	}
	if err != nil {
		return fmt.Errorf("initialize AI alarm index: %w", err)
	}
	return nil
}

// InsertAIAlarm persists the alarm and its evidence in one row. Retries return
// the prior ID without notifying subscribers or dispatching linkage a second time.
func (d *DB) InsertAIAlarm(ctx context.Context, externalID string, event model.Event, snapshotJPEG []byte) (int64, bool, error) {
	if externalID == "" || len(snapshotJPEG) == 0 {
		return 0, false, fmt.Errorf("AI alarm requires an external ID and a snapshot")
	}
	// Hash the opaque ID so equality has the same case-sensitive semantics across DB collations.
	key := sha256.Sum256([]byte(externalID))
	alarmKey := hex.EncodeToString(key[:])

	event.Source = model.EventSourceAI
	event.Status = model.EventStatusOpen
	event.Severity = model.EventSeverityWarning
	event.CreatedAt = time.Now().UTC()
	event.HasSnapshot = true
	id, err := d.insertID(ctx, `INSERT INTO events
		(camera_id, source, type, severity, status, message, alarm_metadata,
		 alarm_key, alarm_snapshot_jpeg, started_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.CameraID, event.Source, event.Type, event.Severity, event.Status, event.Message,
		event.Metadata, alarmKey, snapshotJPEG, formatTime(event.StartedAt), formatTime(event.CreatedAt))
	if err != nil {
		var existingID int64
		if lookupErr := d.queryRowContext(ctx, "SELECT id FROM events WHERE alarm_key=?", alarmKey).Scan(&existingID); lookupErr == nil {
			return existingID, false, nil
		}
		return 0, false, err
	}
	event.ID = id
	d.NotifyEvent(event)
	return id, true, nil
}

// GetEventSnapshot returns recorded evidence, if present, for the event.
func (d *DB) GetEventSnapshot(ctx context.Context, id int64) ([]byte, error) {
	var jpeg []byte
	err := d.queryRowContext(ctx, "SELECT alarm_snapshot_jpeg FROM events WHERE id=?", id).Scan(&jpeg)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return jpeg, err
}
