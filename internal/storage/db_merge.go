package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// MergeWindow represents a group of consecutive recordings eligible for merging.
type MergeWindow struct {
	StreamID     string    `json:"stream_id,omitempty"`
	StartTime    time.Time `json:"start_time"`
	EndTime      time.Time `json:"end_time"`
	SegmentCount int       `json:"segment_count"`
	Format       string    `json:"format"`
}

// MergeAndReplaceRecordings atomically inserts a merged recording and deletes old recordings in a single transaction.
// This reduces SQLITE_BUSY contention compared to separate INSERT + SetMerged + DeleteBatch calls.
func (d *DB) MergeAndReplaceRecordings(ctx context.Context, merged *model.Recording, oldIDs []string) error {
	if len(oldIDs) == 0 {
		return d.InsertRecording(ctx, merged)
	}
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	archived, _, err := lockCameraArchiveState(ctx, tx, merged.CameraID)
	if err != nil {
		return err
	}
	if merged.Archived && !archived {
		return fmt.Errorf("archive merge: camera no longer archived")
	}
	recording := *merged
	recording.Merged = true
	_, err = insertRecordingIndex(ctx, tx, &recording, archived, false)
	if err != nil {
		return err
	}

	recording.Archived = archived
	for _, id := range oldIDs {
		if err := recordReplacement(ctx, tx, id, &recording); err != nil {
			return err
		}
		if err := consumeOriginal(ctx, tx, id, merged.CameraID, recordingStreamID(merged), archived); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	d.invalidateRecordingsCache()
	return nil
}

// ListMergeableSegments returns recordings for a camera within a time window,
// excluding merged and incomplete segments.
func (d *DB) ListMergeableSegments(ctx context.Context, cameraID string, windowStart, windowEnd time.Time) ([]*model.Recording, error) {
	return d.listMergeableSegments(ctx, cameraID, windowStart, windowEnd, false)
}

func (d *DB) ListArchivedMergeableSegments(ctx context.Context, cameraID string, windowStart, windowEnd time.Time) ([]*model.Recording, error) {
	return d.listMergeableSegments(ctx, cameraID, windowStart, windowEnd, true)
}

func (d *DB) listMergeableSegments(ctx context.Context, cameraID string, windowStart, windowEnd time.Time, archived bool) ([]*model.Recording, error) {
	rows, err := d.queryContext(ctx,
		`SELECT `+recordingSelectCols+` FROM recordings WHERE camera_id = ? AND COALESCE(locked,0)=0 AND COALESCE(archived,0)=? AND merge_status = 'pending' AND ended_at IS NOT NULL AND started_at >= ? AND started_at < ? ORDER BY started_at ASC;`,
		cameraID, boolToDBInt(archived), formatTime(windowStart), formatTime(windowEnd))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []*model.Recording
	for rows.Next() {
		var r model.Recording
		if err := scanRecordingRow(rows, &r); err != nil {
			return nil, err
		}
		r.StreamID = recordingStreamID(&r)
		res = append(res, &r)
	}
	return res, nil
}

func mergeWindowSeconds(window time.Duration) int64 {
	s := int64(window / time.Second)
	if s < 60 {
		s = 3600
	}
	return s
}

// ListCameraMergeWindows returns merge windows for a camera with 2+ segments.
// Windows are UTC epoch buckets of `window` (default 1h). Only includes recordings older than minAge.
func (d *DB) ListCameraMergeWindows(ctx context.Context, cameraID string, minAge, window time.Duration) ([]MergeWindow, error) {
	return d.listCameraMergeWindows(ctx, cameraID, minAge, window, false)
}

func (d *DB) ListArchivedCameraMergeWindows(ctx context.Context, cameraID string, minAge, window time.Duration) ([]MergeWindow, error) {
	return d.listCameraMergeWindows(ctx, cameraID, minAge, window, true)
}

func (d *DB) listCameraMergeWindows(ctx context.Context, cameraID string, minAge, window time.Duration, archived bool) ([]MergeWindow, error) {
	cutoff := formatTime(time.Now().Add(-minAge))
	secs := mergeWindowSeconds(window)
	query := `SELECT CAST((CAST(strftime('%s', substr(started_at, 1, 19)) AS INTEGER) / ?) * ? AS BIGINT) as bucket, MIN(started_at), MAX(ended_at), COUNT(*), format,
 COALESCE(NULLIF(stream_id,''),camera_id) AS effective_stream FROM recordings WHERE camera_id = ? AND COALESCE(archived,0)=? AND COALESCE(locked,0)=0 AND merge_status = 'pending' AND ended_at IS NOT NULL AND ended_at < ? GROUP BY bucket, format, effective_stream HAVING COUNT(*) >= 2 ORDER BY bucket ASC, MIN(started_at), effective_stream;`
	rows, err := d.queryContext(ctx, query, secs, secs, cameraID, boolToDBInt(archived), cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []MergeWindow
	for rows.Next() {
		var w MergeWindow
		var bucket int64
		var minStart, maxEnd sql.NullString
		if err := rows.Scan(&bucket, &minStart, &maxEnd, &w.SegmentCount, &w.Format, &w.StreamID); err != nil {
			return nil, err
		}
		w.StartTime = scanTime(minStart)
		w.EndTime = scanTime(maxEnd)
		res = append(res, w)
	}
	return res, nil
}

// ListHourMergedRecordings returns already-merged recordings whose started_at falls in [hourStart, hourEnd).
func (d *DB) ListHourMergedRecordings(ctx context.Context, cameraID string, hourStart, hourEnd time.Time) ([]*model.Recording, error) {
	return d.ListWindowMergedRecordings(ctx, cameraID, hourStart, hourEnd)
}

// ListWindowMergedRecordings returns already-merged recordings whose started_at falls in [windowStart, windowEnd).
func (d *DB) ListWindowMergedRecordings(ctx context.Context, cameraID string, windowStart, windowEnd time.Time) ([]*model.Recording, error) {
	rows, err := d.queryContext(ctx,
		`SELECT `+recordingSelectCols+` FROM recordings WHERE camera_id = ? AND COALESCE(locked,0)=0 AND COALESCE(archived,0)=0 AND merge_status = 'merged' AND COALESCE(archived,0) = 0 AND ended_at IS NOT NULL AND started_at >= ? AND started_at < ? ORDER BY started_at ASC;`,
		cameraID, formatTime(windowStart), formatTime(windowEnd))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []*model.Recording
	for rows.Next() {
		var r model.Recording
		if err := scanRecordingRow(rows, &r); err != nil {
			return nil, err
		}
		r.StreamID = recordingStreamID(&r)
		res = append(res, &r)
	}
	return res, nil
}

// CountPendingMerges returns how many pending (unmerged) closed segments a camera has.
func (d *DB) CountPendingMerges(ctx context.Context, cameraID string) (int, error) {
	var n int
	err := d.queryRowContext(ctx,
		`SELECT COUNT(*) FROM recordings WHERE camera_id = ? AND merge_status = 'pending' AND ended_at IS NOT NULL AND COALESCE(archived,0) = 0;`,
		cameraID).Scan(&n)
	return n, err
}

// TimelineEntry is a lightweight recording row for the 24h DVR bar.
type TimelineEntry struct {
	ID        string       `json:"id"`
	CameraID  string       `json:"camera_id"`
	StartedAt time.Time    `json:"started_at"`
	EndedAt   time.Time    `json:"ended_at"`
	Duration  float64      `json:"duration"`
	Format    model.Format `json:"format"`
	Merged    bool         `json:"merged"`
	GapReason string       `json:"gap_reason,omitempty"`
	Locked    bool         `json:"locked"`
}

// ListRecordingTimeline returns a compact projection of recordings in [start, end], capped at limit.
func (d *DB) ListRecordingTimeline(ctx context.Context, cameraID string, start, end time.Time, limit int) ([]TimelineEntry, error) {
	return d.ListRecordingTimelineForStream(ctx, cameraID, "", false, start, end, limit)
}

// ListRecordingTimelineForStream filters before limiting so older bindings
// cannot displace the requested stream from the timeline.
func (d *DB) ListRecordingTimelineForStream(ctx context.Context, cameraID, streamID string, archived bool, start, end time.Time, limit int) ([]TimelineEntry, error) {
	if limit <= 0 || limit > 10000 {
		limit = 10000
	}
	q := `SELECT id, camera_id, started_at, ended_at, duration, format, merged, COALESCE(gap_reason,''), COALESCE(locked,0) FROM recordings WHERE camera_id = ? AND COALESCE(archived,0) = ? AND ended_at IS NOT NULL AND started_at < ? AND ended_at > ?`
	args := []any{cameraID, boolToDBInt(archived), formatTime(end), formatTime(start)}
	if streamID != "" {
		q += ` AND (stream_id=? OR (COALESCE(stream_id,'')='' AND camera_id=?))`
		args = append(args, streamID, streamID)
	}
	rows, err := d.queryContext(ctx, q+" ORDER BY started_at ASC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []TimelineEntry
	for rows.Next() {
		var e TimelineEntry
		var startedAtStr, endedAtStr sql.NullString
		var locked int
		if err := rows.Scan(&e.ID, &e.CameraID, &startedAtStr, &endedAtStr, &e.Duration, &e.Format, &e.Merged, &e.GapReason, &locked); err != nil {
			return nil, err
		}
		e.StartedAt = scanTime(startedAtStr)
		e.EndedAt = scanTime(endedAtStr)
		e.Locked = locked != 0
		res = append(res, e)
	}
	return res, nil
}

// UpsertCameraMerge writes per-camera merge config columns.
// Pass nil pointers to leave fields unchanged (keep existing values).
func (d *DB) UpsertCameraMerge(ctx context.Context, cameraID string, mergeEnabled *bool, mergeCheckInterval, mergeWindowSize, mergeMinSegmentAge *string, mergeBatchLimit, mergeMinSegmentsToMerge *int, mergeRollingEnabled *bool, mergeRollingDebounce *string) error {
	q := `UPDATE cameras SET
		merge_enabled = COALESCE(?, merge_enabled),
		merge_check_interval = COALESCE(?, merge_check_interval),
		merge_window_size = COALESCE(?, merge_window_size),
		merge_batch_limit = COALESCE(?, merge_batch_limit),
		merge_min_segment_age = COALESCE(?, merge_min_segment_age),
		merge_min_segments_to_merge = COALESCE(?, merge_min_segments_to_merge),
		merge_rolling_enabled = COALESCE(?, merge_rolling_enabled),
		merge_rolling_debounce = COALESCE(?, merge_rolling_debounce)
		WHERE id = ?;`
	_, err := d.execContext(ctx, q,
		ptrToNullBool(mergeEnabled),
		ptrToNullString(mergeCheckInterval),
		ptrToNullString(mergeWindowSize),
		ptrToNullInt64(mergeBatchLimit),
		ptrToNullString(mergeMinSegmentAge),
		ptrToNullInt64(mergeMinSegmentsToMerge),
		ptrToNullBool(mergeRollingEnabled),
		ptrToNullString(mergeRollingDebounce),
		cameraID)
	return err
}

// ListPendingMergeCameraIDs returns camera or stream ids that still have closed segments waiting to merge.
func (d *DB) ListPendingMergeCameraIDs(ctx context.Context) ([]string, error) {
	rows, err := d.queryContext(ctx, `SELECT DISTINCT camera_id FROM recordings WHERE merge_status = 'pending' AND ended_at IS NOT NULL AND COALESCE(archived,0) = 0 ORDER BY camera_id;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// GrowMergedRecording updates an existing hour file's row and deletes the short segments it absorbed.
func (d *DB) GrowMergedRecording(ctx context.Context, rec *model.Recording, deleteIDs []string) error {
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var owner, stream string
	if err := tx.QueryRowContext(ctx, "SELECT camera_id,COALESCE(NULLIF(stream_id,''),camera_id) FROM recordings WHERE id=?", rec.ID).Scan(&owner, &stream); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("merged recording %s not found", rec.ID)
		}
		return err
	}
	if rec.CameraID != "" && (owner != rec.CameraID || stream != recordingStreamID(rec)) {
		return fmt.Errorf("merge source changed")
	}
	archived, _, err := lockCameraArchiveState(ctx, tx, owner)
	if err != nil {
		return err
	}
	if archived {
		return fmt.Errorf("merge owner archived")
	}
	var snapshot any
	if rec.Source != nil {
		raw, e := json.Marshal(rec.Source)
		if e != nil {
			return e
		}
		snapshot = string(raw)
	}
	res, err := tx.ExecContext(ctx, `UPDATE recordings SET ended_at=?, duration=?, file_size=?, frame_count=?,source_snapshot=COALESCE(?,source_snapshot) WHERE id=? AND COALESCE(locked,0)=0 AND COALESCE(archived,0)=0;`,
		timeToDB(rec.EndedAt), rec.Duration, rec.FileSize, rec.FrameCount, snapshot, rec.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("merged recording %s not found", rec.ID)
	}
	var target model.Recording
	if err := scanRecordingRow(tx.QueryRowContext(ctx, "SELECT "+recordingSelectCols+" FROM recordings WHERE id=?", rec.ID), &target); err != nil {
		return err
	}
	for _, id := range deleteIDs {
		if id == rec.ID {
			return fmt.Errorf("cannot consume merge target")
		}
		if err := recordReplacement(ctx, tx, id, &target); err != nil {
			return err
		}
		if err := consumeOriginal(ctx, tx, id, owner, stream, false); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.invalidateRecordingsCache()
	return nil
}

// SetMergeStatus updates merge_status for the given recording IDs in a transaction.
// Empty ids slice is a no-op.
func (d *DB) SetMergeStatus(ctx context.Context, ids []string, status string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	q := `UPDATE recordings SET merge_status = ? WHERE id = ?;`
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, q, status, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.invalidateRecordingsCache()
	return nil
}

// ListSingletonPendingRecordings returns pending recordings for a camera that are
// older than minAge but are NOT part of any multi-segment merge window.
// These are window-boundary orphans that will never be merged.
// Count locked neighbors too: they can become mergeable again after unlock.
func (d *DB) ListSingletonPendingRecordings(ctx context.Context, cameraID string, minAge, window time.Duration) ([]*model.Recording, error) {
	cutoff := formatTime(time.Now().Add(-minAge))
	secs := mergeWindowSeconds(window)
	query := `
		SELECT r.id, r.camera_id, r.file_path, r.format, r.started_at, r.ended_at, r.duration, r.file_size, r.frame_count, r.merged, r.merge_status, r.archived
		FROM recordings r
		WHERE r.camera_id = ? AND COALESCE(r.archived,0)=0 AND COALESCE(r.locked,0)=0
			AND r.merge_status = 'pending'
			AND r.ended_at IS NOT NULL
			AND r.ended_at < ?
			AND (
				SELECT COUNT(*)
				FROM recordings r2
				WHERE r2.camera_id = r.camera_id AND COALESCE(r2.archived,0)=0
					AND r2.merge_status = 'pending'
					AND r2.ended_at IS NOT NULL
					AND r2.format = r.format
					AND COALESCE(NULLIF(r2.stream_id,''),r2.camera_id) = COALESCE(NULLIF(r.stream_id,''),r.camera_id)
					AND (CAST(strftime('%s', substr(r2.started_at, 1, 19)) AS INTEGER) / ?) * ?
					  = (CAST(strftime('%s', substr(r.started_at, 1, 19)) AS INTEGER) / ?) * ?
			) = 1;
		`
	rows, err := d.queryContext(ctx, query, cameraID, cutoff, secs, secs, secs, secs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []*model.Recording
	for rows.Next() {
		var r model.Recording
		var startedAtStr, endedAtStr, mergeStatusStr sql.NullString
		if err := rows.Scan(&r.ID, &r.CameraID, &r.FilePath, &r.Format, &startedAtStr, &endedAtStr, &r.Duration, &r.FileSize, &r.FrameCount, &r.Merged, &mergeStatusStr, &r.Archived); err != nil {
			return nil, err
		}
		scanRecording(&r, startedAtStr, endedAtStr, mergeStatusStr, sql.NullString{})
		res = append(res, &r)
	}
	return res, nil
}

func consumeOriginal(ctx context.Context, tx *dialectTx, id, owner, stream string, archived bool) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM recordings WHERE id=? AND camera_id=? AND COALESCE(NULLIF(stream_id,''),camera_id)=? AND COALESCE(locked,0)=0 AND COALESCE(archived,0)=?`, id, owner, stream, boolToDBInt(archived))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("merge source %s unavailable or protected", id)
	}
	return nil
}
