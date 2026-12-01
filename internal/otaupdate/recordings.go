package otaupdate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

const trialRecordingColumns = "id, camera_id, stream_id, file_path, format, started_at, ended_at, duration, file_size, frame_count, merged, created_at, archived, merge_status, reconnected_at, gap_reason, locked"

// Read timestamp text verbatim. Scanning a DATETIME into time.Time and then
// rebinding it changes the SQLite representation used by date-based queries.
const trialRecordingSelection = "id, camera_id, stream_id, file_path, format, CAST(started_at AS TEXT), CAST(ended_at AS TEXT), duration, file_size, frame_count, merged, CAST(created_at AS TEXT), archived, merge_status, CAST(reconnected_at AS TEXT), gap_reason, locked"

// reconcileTrialRecordings copies only newly completed, still present media
// into the restored index. All media stays in place. The trial snapshot and
// the pristine source snapshot are retained after the operation.
func reconcileTrialRecordings(ctx context.Context, trialSnapshot, destinationSnapshot, dataDir string, since time.Time) (int, error) {
	trial, err := openSQLite(trialSnapshot, "ro")
	if err != nil {
		return 0, err
	}
	defer trial.Close()
	source, err := openSQLite(destinationSnapshot, "rw")
	if err != nil {
		return 0, err
	}
	defer source.Close()
	if _, err := source.ExecContext(ctx, "PRAGMA journal_mode=DELETE"); err != nil {
		return 0, err
	}
	recordings, err := os.OpenRoot(dataDir)
	if err != nil {
		return 0, err
	}
	defer recordings.Close()
	rows, err := trial.QueryContext(ctx, "SELECT "+trialRecordingSelection+" FROM recordings"+
		" WHERE started_at>=? AND ended_at>=started_at AND file_size>0"+
		" AND length(id)<=1024 AND length(camera_id)<=1024 AND length(stream_id)<=1024"+
		" AND length(file_path)<=4096 AND COALESCE(length(gap_reason),0)<=1024", since.UTC().Format("2006-01-02 15:04:05.999999999"))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	tx, err := source.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE recovery_recordings AS SELECT "+trialRecordingColumns+" FROM main.recordings WHERE 0"); err != nil {
		return 0, err
	}
	save, err := tx.PrepareContext(ctx, "INSERT INTO temp.recovery_recordings VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
	if err != nil {
		return 0, err
	}
	defer save.Close()
	staged := 0
	for rows.Next() {
		var id, path, format string
		var values [17]any
		var columns [17]any
		for i := range values {
			columns[i] = &values[i]
		}
		columns[0], columns[3], columns[4] = &id, &path, &format
		if err := rows.Scan(columns[:]...); err != nil {
			return 0, err
		}
		size, ok := trialMediaSize(recordings, dataDir, path, format)
		if !ok {
			continue
		}
		values[0], values[3], values[4] = id, path, format
		if size > 0 {
			values[8] = size
		}
		if _, err := save.ExecContext(ctx, values[:]...); err != nil {
			return 0, fmt.Errorf("stage trial recording index: %w", err)
		}
		staged++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if staged == 0 {
		return 0, nil
	}
	// Index only the verified trial paths. The path lookup scans the historic
	// recordings once, and the source table's primary key handles ID conflicts.
	if _, err := tx.ExecContext(ctx, "CREATE INDEX temp.recovery_paths ON recovery_recordings(file_path)"); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM temp.recovery_recordings WHERE file_path IN (
		SELECT file_path FROM main.recordings WHERE file_path IN (SELECT file_path FROM temp.recovery_recordings)
	) OR EXISTS (SELECT 1 FROM main.recordings WHERE recordings.id = recovery_recordings.id)`); err != nil {
		return 0, err
	}
	inserted, err := tx.ExecContext(ctx, "INSERT INTO main.recordings("+trialRecordingColumns+") SELECT "+trialRecordingColumns+
		" FROM temp.recovery_recordings WHERE rowid IN (SELECT min(rowid) FROM temp.recovery_recordings GROUP BY file_path)")
	if err != nil {
		return 0, fmt.Errorf("reconcile trial recording index: %w", err)
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(count), nil
}

func trialMediaSize(root *os.Root, dataDir, path, format string) (int64, bool) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return 0, false
	}
	relative, err := filepath.Rel(dataDir, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return 0, false
	}
	// Check both components explicitly. Recording files are named under one
	// per-stream directory and the updater never follows a media link as root.
	dir, name := filepath.Split(relative)
	dir = strings.TrimSuffix(dir, string(os.PathSeparator))
	if dir == "" || filepath.Base(dir) != dir || name == "" {
		return 0, false
	}
	parent, err := root.Lstat(dir)
	if err != nil || !parent.IsDir() {
		return 0, false
	}
	file, err := root.Lstat(relative)
	if err != nil {
		return 0, false
	}
	switch model.Format(format) {
	case model.FormatMJPEG:
		return 0, file.IsDir() && filepath.Ext(name) == ""
	case model.FormatH264, model.FormatH265, model.FormatAAC, model.FormatG711, model.FormatOpus:
		return file.Size(), file.Mode().IsRegular() && file.Size() > 0 && filepath.Ext(name) == ".mp4"
	default:
		return 0, false
	}
}
