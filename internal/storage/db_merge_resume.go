package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// A receipt lives only as long as its replacement. Never infer ancestry from
// overlapping timestamps, file names or the camera's current binding.
func (d *DB) initMergeReceipts(ctx context.Context) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS recording_merge_receipts (
   old_id TEXT PRIMARY KEY, target_id TEXT NOT NULL,
   camera_id TEXT NOT NULL, stream_id TEXT NOT NULL, archived INTEGER NOT NULL,
   identity_hash TEXT NOT NULL, from_ms BIGINT NOT NULL, until_ms BIGINT NOT NULL,
   FOREIGN KEY (target_id) REFERENCES recordings(id) ON DELETE CASCADE)`,
		`CREATE INDEX IF NOT EXISTS idx_receipt_target ON recording_merge_receipts(target_id)`,
	} {
		if _, err := d.execContext(ctx, q); err != nil {
			return err
		}
	}
	// SQLite connections need not enforce foreign keys.
	if d.driver == DriverSQLite {
		_, err := d.execContext(ctx, `CREATE TRIGGER IF NOT EXISTS cleanup_merge_receipts AFTER DELETE ON recordings
   BEGIN DELETE FROM recording_merge_receipts WHERE target_id=OLD.id; END`)
		return err
	}
	return nil
}

func mergeIdentity(r *model.Recording) string {
	// The last sample's timing estimate can change on append.
	var src *model.RecordingSource
	if r.Source != nil {
		v := *r.Source
		v.TailEstimated = false
		src = &v
	}
	b, _ := json.Marshal([]any{r.Format, src})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// Capture the consumed row before deletion, in the same transaction. Flatten
// successive merges so recovery always needs just one indexed lookup.
func recordReplacement(ctx context.Context, tx *dialectTx, id string, target *model.Recording) error {
	var old model.Recording
	if err := scanRecordingRow(tx.QueryRowContext(ctx, "SELECT "+recordingSelectCols+" FROM recordings WHERE id=?", id), &old); err != nil {
		return err
	}
	identity := mergeIdentity(&old)
	if old.ID == target.ID || old.CameraID == "" || old.CameraID != target.CameraID ||
		recordingStreamID(&old) != recordingStreamID(target) || old.Archived != target.Archived ||
		old.StartedAt.IsZero() || !old.EndedAt.After(old.StartedAt) ||
		old.StartedAt.Before(target.StartedAt) || old.EndedAt.After(target.EndedAt) ||
		identity != mergeIdentity(target) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE recording_merge_receipts SET target_id=? WHERE target_id=?`, target.ID, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO recording_merge_receipts(old_id,target_id,camera_id,stream_id,archived,identity_hash,from_ms,until_ms) VALUES(?,?,?,?,?,?,?,?)`, id, target.ID, old.CameraID, recordingStreamID(&old), boolToDBInt(old.Archived), identity, old.StartedAt.UnixMilli(), old.EndedAt.UnixMilli())
	return err
}

// ResolveMergeResume is for automatic playlist retries only. Direct reads
// and explicit selections retain exact recording ID semantics.
func (d *DB) ResolveMergeResume(ctx context.Context, camera, stream string, archived bool, oldID string, at time.Time) (string, error) {
	// Read the receipt and current target in one snapshot. Both IDs are
	// primary keys, so at most one destination can satisfy the scope.
	var r model.Recording
	var hash string
	var snapshot, start, end sql.NullString
	err := d.queryRowContext(ctx, `SELECT r.id,r.format,r.source_snapshot,r.started_at,r.ended_at,m.identity_hash
 FROM recording_merge_receipts m JOIN recordings r ON r.id=m.target_id
 WHERE m.old_id=? AND m.camera_id=? AND m.archived=? AND m.from_ms<=? AND m.until_ms>?
 AND r.camera_id=m.camera_id AND r.archived=m.archived AND r.merged=1
 AND m.stream_id<>'' AND m.stream_id=COALESCE(NULLIF(r.stream_id,''),r.camera_id)
 AND (?='' OR m.stream_id=?)
 AND NOT EXISTS (SELECT 1 FROM recordings WHERE id=m.old_id)`,
		oldID, camera, boolToDBInt(archived), at.UnixMilli(), at.UnixMilli(), stream, stream).
		Scan(&r.ID, &r.Format, &snapshot, &start, &end, &hash)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if snapshot.String != "" {
		if err := json.Unmarshal([]byte(snapshot.String), &r.Source); err != nil {
			return "", err
		}
	}
	if mergeIdentity(&r) != hash || at.Before(scanTime(start)) || !at.Before(scanTime(end)) {
		return "", nil
	}
	return r.ID, nil
}
