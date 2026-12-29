package cleanup

import (
	"sort"
	"sync"
	"fmt"
	"errors"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

const orphanCameraBudgetPerPass = 32

var logger = slog.Default().With("component", "cleanup")

// CleanupManager handles periodic cleanup of old recordings.
// It supports three cleanup strategies:
//   - Recording quota: keep indexed recordings within the configured byte budget
//   - Time-based: delete recordings older than retention period
//   - Disk-threshold: delete oldest recordings when disk usage exceeds threshold
type CleanupManager struct {
	db              storage.CleanupRepository
	store           *storage.Manager
	retention       time.Duration
	diskThreshold   int // percent
	maxRecordingBytes int64
	interval        time.Duration
	metrics         *metrics.Metrics
	healthEnabled   bool
	healthRetention time.Duration
	ffprobePath     string // empty = skip repair
	recoverRecordings func(context.Context) error
	orphanMu sync.Mutex
	orphanLastCameraID string // round-robin scan cursor for large fleets
}

// NewCleanupManager creates a new CleanupManager with the given config.
func NewCleanupManager(db storage.CleanupRepository, store *storage.Manager, cfg config.CleanupConfig, opts ...*metrics.Metrics) (*CleanupManager, error) {
	var m *metrics.Metrics
	if len(opts) > 0 {
		m = opts[0]
	}
	if err := config.ValidateRecordingLimit(cfg.MaxRecordingGB); err != nil {
		return nil, err
	}
	interval, err := time.ParseDuration(cfg.CheckInterval)
	if err != nil {
		return nil, err
	}
	if interval <= 0 {
		interval = time.Hour
	}

	return &CleanupManager{
		db:            db,
		store:         store,
		retention:     time.Duration(cfg.RetentionDays) * 24 * time.Hour,
		diskThreshold: cfg.DiskThresholdPercent,
		maxRecordingBytes: cfg.MaxRecordingGB * 1_000_000_000,
		interval:      interval,
		metrics:       m,
	}, nil
}

// SetRecordingRecovery installs the pending index recovery pass before cleanup starts.
func (cm *CleanupManager) SetRecordingRecovery(recover func(context.Context) error) {
	cm.recoverRecordings = recover
}

// SetHealthConfig enables or disables health event retention cleanup.
func (cm *CleanupManager) SetHealthConfig(enabled bool, retention time.Duration) {
	cm.healthEnabled = enabled
	cm.healthRetention = retention
}

// SetFFprobePath sets the path to the ffprobe binary for zero-duration recording repair.
// If empty or unset, the repair step is skipped gracefully.
func (cm *CleanupManager) SetFFprobePath(path string) {
	cm.ffprobePath = path
}

// Run starts the periodic cleanup loop. It blocks until ctx is cancelled.
func (cm *CleanupManager) Run(ctx context.Context) {
	ticker := time.NewTicker(cm.interval)
	defer ticker.Stop()

	// Keep capacity checks independent of the hourly recovery and orphan scans.
	var quotaTick <-chan time.Time
	if cm.maxRecordingBytes > 0 && cm.interval > 30*time.Second {
		quota := time.NewTicker(30 * time.Second)
		defer quota.Stop()
		quotaTick = quota.C
	}

	if err := cm.RunOnce(ctx); err != nil {
		logger.Warn("initial cleanup pass incomplete", "error", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-quotaTick:
			if err := cm.quotaCleanup(ctx); err != nil {
				logger.Warn("recording quota cleanup incomplete", "error", err)
			}
		case <-ticker.C:
			if err := cm.RunOnce(ctx); err != nil {
				logger.Warn("periodic cleanup pass incomplete", "error", err)
			}
		}
	}
}

// RunOnce performs independent cleanup phases and returns their combined
// errors. Successful phases still run when another phase fails.
func (cm *CleanupManager) RunOnce(ctx context.Context) error {
	var problems []error
	if cm.recoverRecordings != nil {
		if err := cm.recoverRecordings(ctx); err != nil {
			problems = append(problems, fmt.Errorf("recover pending recordings: %w", err))
		}
	}
	if err := cm.timeBasedCleanup(ctx); err != nil {
		logger.Error("time-based cleanup error", "error", err)
		problems = append(problems, fmt.Errorf("time-based cleanup: %w", err))
	}
	cm.archivedRetentionCleanup(ctx)
	if err := cm.quotaCleanup(ctx); err != nil {
		problems = append(problems, fmt.Errorf("recording quota cleanup: %w", err))
	}
	if err := cm.diskThresholdCleanup(ctx); err != nil {
		logger.Error("disk-threshold cleanup error", "error", err)
		problems = append(problems, fmt.Errorf("disk-threshold cleanup: %w", err))
	}
	cm.healthRetentionCleanup(ctx)
	if cm.metrics != nil {
		if count, err := cm.db.CountRecordings(ctx); err == nil {
			cm.metrics.RecordingCount.Set(float64(count))
		} else {
			problems = append(problems, fmt.Errorf("recording count: %w", err))
		}
	}
	cm.orphanFileCleanup(ctx)
	cm.staleRecordCleanup(ctx)
	cm.repairZeroDurationRecordings(ctx)
	return errors.Join(problems...)
}

// timeBasedCleanup deletes recordings per-camera where:
// - ended_at < NOW() - retention
// Each camera uses its own retention_days (0 = fallback to global).
func (cm *CleanupManager) timeBasedCleanup(ctx context.Context) error {
	globalRetentionDays := int(cm.retention.Hours() / 24)
	var problems []error

	cameras, err := cm.db.ListCameras(ctx)
	if err != nil {
		return err
	}

	for _, cam := range cameras {
		retentionDays := cam.RetentionDays
		if retentionDays <= 0 {
			retentionDays = globalRetentionDays
		}
		if retentionDays <= 0 {
			continue
		}

		recordings, err := cm.db.ListExpiredRecordingsByCamera(ctx, cam.ID, retentionDays)
		if err != nil {
			logger.Warn("failed to list expired recordings for camera", "camera_id", cam.ID, "error", err)
			problems = append(problems, fmt.Errorf("list expired recordings for camera %s: %w", cam.ID, err))
			continue
		}

		for _, rec := range recordings {
			if err := cm.deleteRecording(ctx, &rec); err != nil {
				logger.Warn("failed to delete recording", "recording_id", rec.ID, "error", err)
				problems = append(problems, fmt.Errorf("delete expired recording %s (camera %s): %w", rec.ID, cam.ID, err))
				continue
			}
			logger.Info("deleted recording (time-based)", "recording_id", rec.ID, "camera_id", cam.ID)
			if cm.metrics != nil {
				cm.metrics.CleanupDeleted.WithLabelValues("retention").Add(1)
			}
		}
	}
	return errors.Join(problems...)
}

// diskThresholdCleanup deletes oldest recordings when disk usage exceeds threshold.
func (cm *CleanupManager) diskThresholdCleanup(ctx context.Context) error {
	total, used, err := cm.store.GetDiskUsage()
	if err != nil {
		return err
	}

	if total == 0 {
		return nil
	}

	usagePercent := int(float64(used) / float64(total) * 100)
	if usagePercent <= cm.diskThreshold {
		return nil
	}

	logger.Info("disk usage exceeds threshold, starting cleanup", "usage_percent", usagePercent, "threshold_percent", cm.diskThreshold)
	var problems []error
	// Do not retry a failed database deletion within the same cleanup pass.
	failed := make(map[string]struct{})
	// Increase the query window when the oldest records are undeletable.
	// This is a bounded fallback until the repository supports keyset pagination.
	const maxCleanupCandidates = 10000
	queryLimit := 50

	// Fetch recordings in batches until usage drops below threshold
	for {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(problems, err)...)
		}
		recordings, err := cm.db.ListOldestRecordings(ctx, queryLimit)
		if err != nil {
			return errors.Join(append(problems, fmt.Errorf("list oldest recordings: %w", err))...)
		}
		if len(recordings) == 0 {
			break
		}

		deleted := false
		for _, rec := range recordings {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(problems, err)...)
			}
			if _, alreadyFailed := failed[rec.ID]; alreadyFailed {
				continue
			}
			if err := cm.deleteRecording(ctx, &rec); err != nil {
				logger.Warn("failed to delete recording", "recording_id", rec.ID, "error", err)
				failed[rec.ID] = struct{}{}
				problems = append(problems, fmt.Errorf("delete oldest recording %s: %w", rec.ID, err))
				continue
			}
			logger.Info("deleted recording (disk-threshold)", "recording_id", rec.ID)
			if cm.metrics != nil {
				cm.metrics.CleanupDeleted.WithLabelValues("disk_threshold").Add(1)
			}
			deleted = true
		}

		if !deleted {
			if len(recordings) < queryLimit {
				break // All remaining candidates were already attempted.
			}
			if queryLimit >= maxCleanupCandidates {
				problems = append(problems, fmt.Errorf("disk cleanup candidate limit reached (%d) with undeletable recordings", maxCleanupCandidates))
				break
			}
			queryLimit += 50
			if queryLimit > maxCleanupCandidates {
				queryLimit = maxCleanupCandidates
			}
			continue
		}

		// Recheck disk usage
		_, used, err = cm.store.GetDiskUsage()
		if err != nil {
			return errors.Join(append(problems, fmt.Errorf("recheck disk usage: %w", err))...)
		}
		usagePercent = int(float64(used) / float64(total) * 100)
		if usagePercent <= cm.diskThreshold {
			break
		}
	}

	return errors.Join(problems...)
}

// deleteRecording first removes the file and only then the DB index.
// If unlink fails, keep the row for future cleanup retries. If DB deletion
// fails after unlink (including a process crash), a retry treats ENOENT as
// a completed unlink and removes the stale row, achieving eventual consistency.
func (cm *CleanupManager) deleteRecording(ctx context.Context, rec *model.Recording) error {
	if err := cm.store.DeleteFile(rec.FilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete recording file %s: %w", rec.FilePath, err)
	}
	if err := cm.db.DeleteRecording(ctx, rec.ID); err != nil {
		return fmt.Errorf("delete recording index %s: %w", rec.ID, err)
	}
	return nil
}

// archivedRetentionCleanup deletes expired archived recordings and cleans up empty archive groups.
func (cm *CleanupManager) archivedRetentionCleanup(ctx context.Context) {
	archivedCameras, err := cm.db.ListArchivedCameras(ctx)
	if err != nil {
		logger.Error("failed to list archived cameras", "error", err)
		return
	}

	for _, cam := range archivedCameras {
		// retention_days=0 means keep forever
		if cam.ArchiveRetentionDays <= 0 {
			continue
		}

		recordings, err := cm.db.ListExpiredArchivedRecordingsByCamera(ctx, cam.ID, cam.ArchiveRetentionDays)
		if err != nil {
			logger.Warn("failed to list expired archived recordings", "camera_id", cam.ID, "error", err)
			continue
		}

		for _, rec := range recordings {
			if err := cm.deleteRecording(ctx, &rec); err != nil {
				logger.Warn("failed to delete archived recording", "recording_id", rec.ID, "error", err)
				continue
			}
			logger.Info("deleted archived recording (retention)", "recording_id", rec.ID, "camera_id", cam.ID)
			if cm.metrics != nil {
				cm.metrics.CleanupDeleted.WithLabelValues("archive_retention").Add(1)
			}
		}

		// Check if this archived camera has any recordings left
		remaining, err := cm.db.CountRecordingsByCamera(ctx, cam.ID)
		if err != nil {
			logger.Warn("failed to count recordings for archived camera", "camera_id", cam.ID, "error", err)
			continue
		}
		if remaining == 0 {
			if err := cm.store.DeleteCameraDir(cam.ID); err != nil {
				logger.Warn("failed to delete camera directory", "camera_id", cam.ID, "error", err)
			}
			if err := cm.db.DeleteCamera(ctx, cam.ID); err != nil {
				logger.Warn("failed to delete archived camera", "camera_id", cam.ID, "error", err)
				continue
			}
			logger.Info("cleaned up empty archive group", "camera_id", cam.ID)
		}
	}
}

// healthRetentionCleanup deletes expired health events older than the retention period.
func (cm *CleanupManager) healthRetentionCleanup(ctx context.Context) {
	if !cm.healthEnabled {
		return
	}
	if cm.healthRetention <= 0 {
		return
	}
	cutoff := time.Now().UTC().Add(-cm.healthRetention)
	deleted, err := cm.db.DeleteHealthEventsBefore(ctx, cutoff)
	if err != nil {
		logger.Warn("health event retention cleanup failed", "error", err)
		return
	}
	if deleted > 0 {
		logger.Info("health events cleaned up", "deleted", deleted)
	}
}

// orphanFileCleanup scans camera directories for files/directories not tracked
// in the recordings table and removes them.
func (cm *CleanupManager) orphanFileCleanup(ctx context.Context) {
	cameras, err := cm.db.ListCameras(ctx)
	if err != nil {
		logger.Warn("orphan cleanup: failed to list cameras", "error", err)
		return
	}
	if len(cameras) == 0 { return }
	sort.Slice(cameras, func(i,j int) bool { return cameras[i].ID < cameras[j].ID })
	cm.orphanMu.Lock()
	first := sort.Search(len(cameras), func(i int) bool { return cameras[i].ID > cm.orphanLastCameraID })
	if first >= len(cameras) { first = 0 }
	count := len(cameras)
	if count > orphanCameraBudgetPerPass { count = orphanCameraBudgetPerPass }
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		ids = append(ids, cameras[(first+i)%len(cameras)].ID)
	}
	cm.orphanLastCameraID = ids[len(ids)-1]
	cm.orphanMu.Unlock()
	var totalRetained int
	for _, cameraID := range ids {
		if ctx.Err() != nil { return }
		totalRetained += cm.cleanOrphansForCamera(ctx, cameraID)
	}
	if totalRetained > 0 {
		logger.Warn("unindexed recordings retained for recovery", "count", totalRetained)
	}
}

// cleanOrphansForCamera reports existing final files missing from the index.
// Absence from SQL is not proof of safe deletion and age is not proof a writer
// has finished. Ordinary retention still removes indexed recordings.
func (cm *CleanupManager) cleanOrphansForCamera(ctx context.Context, cameraID string) int {
	dbBasenames, err := cm.db.ListRecordingPathsByCamera(ctx, cameraID)
	if err != nil {
		logger.Warn("orphan cleanup: failed to list recording paths", "camera_id", cameraID, "error", err)
		return 0
	}
	entries, err := cm.store.ListCameraDirEntries(cameraID)
	if err != nil {
		return 0 // directory may not exist
	}
	var retained int
	for _, entry := range entries {
		if ctx.Err() != nil { break }
		name := entry.Name()
		if dbBasenames[name] || !strings.HasPrefix(name, cm.store.CameraRecordingPrefix(cameraID)) {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		ext := filepath.Ext(name)
		if (info.IsDir() && ext == "") || (info.Mode().IsRegular() && (ext == ".mp4" || ext == ".jpg" || ext == ".jpeg")) {
			retained++
		}
	}
	return retained
}

// staleRecordCleanup scans DB for MJPEG recordings with merge_status='pending'
// whose directory on disk no longer exists, and marks them as merge_status='failed'.
func (cm *CleanupManager) staleRecordCleanup(ctx context.Context) {
	cameras, err := cm.db.ListCameras(ctx)
	if err != nil {
		logger.Warn("stale record cleanup: failed to list cameras", "error", err)
		return
	}
	var totalFixed int
	for _, cam := range cameras {
		totalFixed += cm.fixStaleMJPEGRecords(ctx, cam.ID)
	}
	if totalFixed > 0 {
		logger.Info("stale MJPEG records marked as failed", "fixed", totalFixed)
	}
}

// fixStaleMJPEGRecords checks pending MJPEG recordings for a camera and marks
// those with missing directories as failed. Returns count of fixed records.
func (cm *CleanupManager) fixStaleMJPEGRecords(ctx context.Context, cameraID string) int {
	recordings, err := cm.db.ListPendingMJPEGRecordings(ctx, cameraID)
	if err != nil {
		logger.Warn("stale record cleanup: failed to list pending MJPEG recordings",
			"camera_id", cameraID, "error", err)
		return 0
	}
	var staleIDs []string
	for _, rec := range recordings {
		if _, err := os.Stat(rec.FilePath); os.IsNotExist(err) {
			staleIDs = append(staleIDs, rec.ID)
		}
	}
	if len(staleIDs) == 0 {
		return 0
	}
	if err := cm.db.SetMergeStatus(ctx, staleIDs, model.MergeStatusFailed); err != nil {
		logger.Warn("stale record cleanup: failed to update merge status",
			"camera_id", cameraID, "error", err)
		return 0
	}
	logger.Info("stale MJPEG records marked failed", "camera_id", cameraID, "count", len(staleIDs))
	return len(staleIDs)
}

// repairZeroDurationRecordings fixes recordings with duration=0 by probing actual
// media files with ffprobe. Only runs when ffprobePath is configured.
func (cm *CleanupManager) repairZeroDurationRecordings(ctx context.Context) {
	if cm.ffprobePath == "" {
		return
	}
	// Verify ffprobe is available
	if _, err := os.Stat(cm.ffprobePath); err != nil {
		logger.Warn("zero-duration repair: ffprobe not available, skipping", "path", cm.ffprobePath)
		cm.ffprobePath = "" // don't keep retrying
		return
	}
	recordings, err := cm.db.RepairZeroDurationRecordings(ctx)
	if err != nil {
		logger.Warn("zero-duration repair: failed to query recordings", "error", err)
		return
	}
	if len(recordings) == 0 {
		return
	}
	logger.Info("zero-duration repair: found recordings to repair", "count", len(recordings))
	var repaired int
	for _, rec := range recordings {
		// Check file exists on disk
		if _, err := os.Stat(rec.FilePath); err != nil {
			continue
		}
		duration := cm.probeDuration(ctx, rec.FilePath)
		if duration <= 0 {
			continue
		}
		// Calculate corrected ended_at = started_at + probed duration
		endedAt := rec.StartedAt.Add(time.Duration(duration * float64(time.Second)))
		if err := cm.db.UpdateRecordingDuration(ctx, rec.ID, duration, endedAt); err != nil {
			logger.Warn("zero-duration repair: failed to update recording",
				"id", rec.ID, "error", err)
			continue
		}
		logger.Info("zero-duration repair: fixed recording",
			"id", rec.ID, "camera_id", rec.CameraID, "duration", duration)
		repaired++
	}
	if repaired > 0 {
		logger.Info("zero-duration repair: completed", "repaired", repaired, "total", len(recordings))
	}
}

// probeDuration runs ffprobe to get the duration of a media file.
// Returns 0 on any error.
func (cm *CleanupManager) probeDuration(ctx context.Context, filePath string) float64 {
	cmd := exec.CommandContext(ctx, cm.ffprobePath,
		"-v", "quiet",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		filePath,
	)
	out, err := cmd.Output()
	if err != nil {
		logger.Warn("zero-duration repair: ffprobe failed", "path", filePath, "error", err)
		return 0
	}
	// Parse float from output (e.g. "32.400000\n")
	trimmed := strings.TrimSpace(string(out))
	d, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		logger.Warn("zero-duration repair: failed to parse ffprobe output", "path", filePath, "output", trimmed, "error", err)
		return 0
	}
	return d
}
