package cleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// quotaCleanup runs on the cleanup goroutine, never in a recorder's write path.
// Stop at the first segment that brings the total under the limit. Bound each
// pass so a large reduction or a broken storage volume cannot starve other jobs.
func (cm *CleanupManager) quotaCleanup(ctx context.Context) error {
	if cm.maxRecordingBytes == 0 {
		return nil
	}
	const batch = 50
	for remaining := 10000; remaining > 0; remaining -= batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		total, err := cm.db.RecordingBytes(ctx)
		if err != nil {
			return err
		}
		if total <= cm.maxRecordingBytes {
			return nil
		}
		oldest, err := cm.db.ListOldestRecordings(ctx, batch)
		if err != nil {
			return err
		}
		if len(oldest) == 0 {
			return fmt.Errorf("recording quota exceeded by %d bytes, no eligible recordings", total-cm.maxRecordingBytes)
		}
		for _, rec := range oldest {
			if err := ctx.Err(); err != nil {
				return err
			}
			// The writer stores paths including the configured root, which can itself be relative.
			path, err := filepath.Abs(rec.FilePath)
			if err != nil {
				return err
			}
			path, err = storage.ValidatePath(cm.store.RootDir(), path)
			if err != nil {
				return err
			}
			deleted, err := cm.db.DeleteQuotaRecording(ctx, rec, func() error {
				err := cm.store.DeleteFile(path)
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			})
			if err != nil {
				return fmt.Errorf("remove recording %s: %w", rec.ID, err)
			}
			if !deleted {
				// Another operation locked, moved or removed it. Recount.
				break
			}
			logger.Info("deleted recording (quota)", "recording_id", rec.ID, "bytes", rec.FileSize)
			if cm.metrics != nil {
				cm.metrics.CleanupDeleted.WithLabelValues("recording_quota").Inc()
			}
			if rec.FileSize > 0 {
				total -= rec.FileSize
			}
			if total <= cm.maxRecordingBytes {
				return nil
			}
		}
	}
	return errors.New("recording quota cleanup reached candidate limit")
}
