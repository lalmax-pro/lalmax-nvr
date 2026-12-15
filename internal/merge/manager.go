package merge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

var logger = slog.Default().With("component", "merge-manager")

// MergeStatus holds the current status of the merge manager.
type MergeStatus struct {
	LastRunTime    time.Time `json:"last_run_time"`
	SegmentsMerged int       `json:"segments_merged"`
	FilesCreated   int       `json:"files_created"`
	ErrorCount     int       `json:"error_count"`
}

// MergeManager handles periodic merging of consecutive MP4 segments.
type MergeManager struct {
	mu           sync.RWMutex
	status       MergeStatus
	db           storage.MergeRepository
	store        *storage.Manager
	getGlobalCfg func() config.MergeConfig
	getCameraCfg func(cameraID string) *config.MergeConfig
	cameras      func() []config.CameraConfig
	cameraMu     sync.Mutex
	cameraLocks  map[string]*sync.Mutex
}

// NewMergeManager creates a new MergeManager with the given dependencies.
// getGlobalCfg is called on each RunOnce to support config hot-reload.
// getCameraCfg returns per-camera merge config override (nil = use global).
func NewMergeManager(
	db storage.MergeRepository,
	store *storage.Manager,
	getGlobalCfg func() config.MergeConfig,
	getCameraCfg func(cameraID string) *config.MergeConfig,
	cameras func() []config.CameraConfig,
) *MergeManager {
	return &MergeManager{
		db:           db,
		store:        store,
		getGlobalCfg: getGlobalCfg,
		getCameraCfg: getCameraCfg,
		cameras:      cameras,
		cameraLocks:  make(map[string]*sync.Mutex),
	}
}

func (m *MergeManager) lockCamera(cameraID string) func() {
	m.cameraMu.Lock()
	lk, ok := m.cameraLocks[cameraID]
	if !ok {
		lk = &sync.Mutex{}
		m.cameraLocks[cameraID] = lk
	}
	m.cameraMu.Unlock()
	lk.Lock()
	return lk.Unlock
}

// Status returns a snapshot of the current merge status.
func (m *MergeManager) Status() MergeStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// PendingCounts returns per-camera pending merge segment counts.
func (m *MergeManager) PendingCounts(ctx context.Context) map[string]int {
	cfg := m.getGlobalCfg()
	minAge, err := time.ParseDuration(cfg.MinSegmentAge)
	if err != nil {
		minAge = 10 * time.Minute
	}

	ids, err := m.mergeCandidateIDs(ctx)
	if err != nil {
		return map[string]int{}
	}
	counts := make(map[string]int, len(ids))
	for _, id := range ids {
		effectiveCfg := config.ResolveMergeConfig(cfg, m.getCameraCfg(id))
		if !effectiveCfg.Enabled {
			continue
		}
		windows, err := m.db.ListCameraMergeWindows(ctx, id, minAge, effectiveCfg.WindowSizeDuration())
		if err != nil {
			continue
		}
		for _, w := range windows {
			counts[id] += w.SegmentCount
		}
	}
	return counts
}

// mergeCandidateIDs lists recordings that still have pending segments.
// Disabled devices are skipped. A stream that was never registered as a device is included.
func (m *MergeManager) mergeCandidateIDs(ctx context.Context) ([]string, error) {
	pending, err := m.db.ListPendingMergeCameraIDs(ctx)
	if err != nil {
		return nil, err
	}
	disabled := make(map[string]struct{})
	if m.cameras != nil {
		for _, cam := range m.cameras() {
			if !cam.Enabled {
				disabled[cam.ID] = struct{}{}
			}
		}
	}
	ids := make([]string, 0, len(pending))
	for _, id := range pending {
		if _, skip := disabled[id]; skip {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

type diskBudget struct {
	free int64
	ok   bool
}

func (m *MergeManager) loadDiskBudget() *diskBudget {
	total, used, err := m.store.GetDiskUsage()
	if err != nil {
		logger.Warn("failed to get disk usage", "error", err)
		return &diskBudget{}
	}
	return &diskBudget{free: total - used, ok: true}
}

func (b *diskBudget) reserve(n int64) bool {
	if b == nil || !b.ok || n < 0 || b.free < n {
		return false
	}
	b.free -= n
	return true
}

func (m *MergeManager) Run(ctx context.Context) {
	cfg := m.getGlobalCfg()
	interval, err := time.ParseDuration(cfg.CheckInterval)
	if err != nil || interval <= 0 {
		interval = time.Hour
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Run once immediately
	m.RunOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.RunOnce(ctx)
		}
	}
}

// RunOnce performs a single merge pass across all enabled cameras.
// It enforces a batch limit on total segments processed per run.
// Config is resolved fresh on each call for hot-reload support.
func (m *MergeManager) RunOnce(ctx context.Context) error {
	cfg := m.getGlobalCfg()

	minAge, err := time.ParseDuration(cfg.MinSegmentAge)
	if err != nil {
		minAge = 10 * time.Minute
	}

	ids, listErr := m.mergeCandidateIDs(ctx)
	if listErr != nil {
		logger.Error("list pending merge cameras", "error", listErr)
		if m.cameras != nil {
			for _, cam := range m.cameras() {
				if cam.Enabled {
					ids = append(ids, cam.ID)
				}
			}
		}
	}
	var totalMerged int
	var totalSegments int
	var totalFreed int64
	var totalErrors int
	var processedSegments int

	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}

		// Resolve per-camera config via hot-reload callbacks.
		effectiveCfg := config.ResolveMergeConfig(cfg, m.getCameraCfg(id))
		if !effectiveCfg.Enabled {
			continue
		}

		merged, segments, freed, mergeErr := m.processCamera(ctx, id, minAge, effectiveCfg)
		if mergeErr != nil {
			logger.Error("merge pass error for camera", "camera_id", id, "error", mergeErr)
			totalErrors++
			continue
		}
		totalMerged += merged
		totalSegments += segments
		totalFreed += freed
		processedSegments += segments
		if processedSegments >= effectiveCfg.BatchLimit {
			logger.Info("batch limit reached, stopping merge pass", "limit", effectiveCfg.BatchLimit)
			break
		}
	}

	if totalMerged > 0 {
		logger.Info("merge pass complete",
			"merged_groups", totalMerged,
			"merged_segments", totalSegments,
			"freed_bytes", totalFreed,
		)
	}

	// Update status under lock.
	m.mu.Lock()
	m.status.LastRunTime = time.Now()
	m.status.SegmentsMerged = totalSegments
	m.status.FilesCreated = totalMerged
	m.status.ErrorCount = totalErrors
	m.mu.Unlock()

	return nil
}

// MergeCamera performs a single merge pass for the given camera.
// It resolves the effective merge config (global + per-camera override) and delegates to processCamera.
// Errors are logged but never returned — the method is intentionally non-blocking for the archive flow.
func (m *MergeManager) MergeCamera(ctx context.Context, cameraID string) error {
	cfg := m.getGlobalCfg()

	minAge, err := time.ParseDuration(cfg.MinSegmentAge)
	if err != nil {
		minAge = 10 * time.Minute
	}

	effectiveCfg := config.ResolveMergeConfig(cfg, m.getCameraCfg(cameraID))
	if !effectiveCfg.Enabled {
		return nil
	}

	_, _, _, mergeErr := m.processCamera(ctx, cameraID, minAge, effectiveCfg)
	if mergeErr != nil {
		logger.Warn("merge pass error for camera", "camera_id", cameraID, "error", mergeErr)
	}

	return nil
}

// MergeArchivedCamera runs after the visibility transaction. Never fall
// back to active rows if a restore races this final pass.
func (m *MergeManager) MergeArchivedCamera(ctx context.Context, cameraID string) error {
	db, ok := m.db.(interface {
		ListArchivedCameraMergeWindows(context.Context, string, time.Duration, time.Duration) ([]storage.MergeWindow, error)
		ListArchivedMergeableSegments(context.Context, string, time.Time, time.Time) ([]*model.Recording, error)
	})
	if !ok {
		return errors.New("archive merge queries unavailable")
	}
	cfg := config.ResolveMergeConfig(m.getGlobalCfg(), m.getCameraCfg(cameraID))
	if !cfg.Enabled {
		return nil
	}
	age, err := time.ParseDuration(cfg.MinSegmentAge)
	if err != nil {
		age = 10 * time.Minute
	}
	unlock := m.lockCamera(cameraID)
	defer unlock()
	windows, err := db.ListArchivedCameraMergeWindows(ctx, cameraID, age, cfg.WindowSizeDuration())
	if err != nil {
		return err
	}
	m.mergeWindows(ctx, cameraID, cfg, windows, db.ListArchivedMergeableSegments)
	return ctx.Err()
}

// processCamera handles all merge windows for a single camera.
// cfg is the effective merge config for this camera (resolved from global + per-camera override).
func (m *MergeManager) processCamera(ctx context.Context, cameraID string, minAge time.Duration, cfg config.MergeConfig) (merged, segments int, freed int64, err error) {
	unlock := m.lockCamera(cameraID)
	defer unlock()
	windows, err := m.db.ListCameraMergeWindows(ctx, cameraID, minAge, cfg.WindowSizeDuration())
	if err != nil {
		return 0, 0, 0, fmt.Errorf("list merge windows: %w", err)
	}

	merged, segments, freed = m.mergeWindows(ctx, cameraID, cfg, windows, m.db.ListMergeableSegments)
	// Mark singleton pending segments as merged — they're window-boundary orphans
	// that will never be merged because their window has only 1 segment.
	singletons, err := m.db.ListSingletonPendingRecordings(ctx, cameraID, minAge, cfg.WindowSizeDuration())
	if err != nil {
		logger.Warn("failed to list singleton pending recordings", "camera_id", cameraID, "error", err)
	} else if len(singletons) > 0 {
		ids := make([]string, len(singletons))
		for i, r := range singletons {
			ids[i] = r.ID
		}
		if err := m.db.SetMergeStatus(ctx, ids, model.MergeStatusMerged); err != nil {
			logger.Warn("failed to mark singletons as merged", "camera_id", cameraID, "error", err)
		} else {
			logger.Info("marked singleton segments as merged", "camera_id", cameraID, "count", len(singletons))
		}
	}

	return merged, segments, freed, nil
}

func (m *MergeManager) mergeWindows(ctx context.Context, cameraID string, cfg config.MergeConfig, windows []storage.MergeWindow, list func(context.Context, string, time.Time, time.Time) ([]*model.Recording, error)) (merged, segments int, freed int64) {
	remainingLimit := cfg.BatchLimit
	budget := m.loadDiskBudget()
	for _, win := range windows {
		if ctx.Err() != nil || (cfg.BatchLimit > 0 && remainingLimit < cfg.MinSegmentsToMerge) {
			break
		}
		if win.SegmentCount < cfg.MinSegmentsToMerge {
			continue
		}

		recs, err := list(ctx, cameraID, win.StartTime, win.EndTime)
		if err != nil {
			logger.Warn("failed to list mergeable segments", "camera_id", cameraID, "error", err)
			continue
		}
		if len(recs) < cfg.MinSegmentsToMerge {
			continue
		}

		// Preserve time order within each stream before checking adjacency.
		// Interleaved streams share the same window and batch budget.
		type streamFormat struct {
			stream string
			format model.Format
		}
		groups := make(map[streamFormat][]*model.Recording)
		var order []streamFormat
		for _, rec := range recs {
			if (win.StreamID != "" && rec.StreamID != win.StreamID) || (win.Format != "" && string(rec.Format) != win.Format) || (!win.EndTime.IsZero() && rec.EndedAt.After(win.EndTime)) {
				continue
			}
			key := streamFormat{rec.StreamID, rec.Format}
			if len(groups[key]) == 0 {
				order = append(order, key)
			}
			groups[key] = append(groups[key], rec)
		}
		for _, key := range order {
			format, formatRecs := string(key.format), groups[key]
			if len(formatRecs) < cfg.MinSegmentsToMerge {
				continue
			}
			batch := cfg
			batch.BatchLimit = remainingLimit
			g, s, f := m.mergeFormatGroup(ctx, cameraID, format, formatRecs, batch, budget)
			merged += g
			segments += s
			freed += f
			if remainingLimit > 0 {
				remainingLimit -= s
			}
			if cfg.BatchLimit > 0 && remainingLimit < cfg.MinSegmentsToMerge {
				break
			}
		}
	}

	return
}

// mergeGroupKey returns a key that is identical only for segments that can be
// safely merged into one file. It covers every dimension MergeMP4Segments requires
// to be consistent: codec, video parameter sets (SPS/PPS/VPS), video timescale, and
// audio presence/config/timescale. Segments with any difference get different keys
// and are therefore merged into separate recordings.
func mergeGroupKey(info *SegmentInfo) string {
	key := info.Codec + "\x00" +
		string(info.SPS) + "\x00" +
		string(info.PPS) + "\x00" +
		string(info.VPS) + "\x00" +
		fmt.Sprintf("%d", info.Timescale) + "\x00"
	if info.HasAudio {
		key += "a" + string(info.AudioConfig) + "\x00" + fmt.Sprintf("%d", info.AudioTimescale)
	} else {
		key += "n"
	}
	return key
}

// MP4s from different bound streams must not lose their recorded source
// identity, even if their codec parameters and camera owner match.
type recordingMergeKey struct {
	streamID  string
	formatKey string
}

func mergeKey(rec *model.Recording, info *SegmentInfo) recordingMergeKey {
	return recordingMergeKey{streamID: rec.StreamID, formatKey: mergeGroupKey(info)}
}

// Contiguous ranges may differ by one clock rounding tick, never by a
// reconnect, a new source generation, or a change of binding or purpose.
func adjacent(a, b *model.Recording) bool {
	if a.CameraID != b.CameraID || a.StreamID != b.StreamID || a.Format != b.Format || a.Locked || b.Locked || a.Archived != b.Archived || b.GapReason != "" || !b.ReconnectedAt.IsZero() {
		return false
	}
	if (a.Source == nil) != (b.Source == nil) {
		return false
	}
	if a.Source != nil {
		x, y := *a.Source, *b.Source
		x.TailEstimated = false
		y.TailEstimated = false
		if x != y {
			return false
		}
	}
	return !a.EndedAt.IsZero() && b.StartedAt.Sub(a.EndedAt).Abs() <= time.Millisecond
}

// Identity is invariant across a run. Only its last sample determines
// whether the end time of the replacement was estimated.
func mergedSource(rs []*model.Recording) *model.RecordingSource {
	if len(rs) == 0 || rs[0].Source == nil {
		return nil
	}
	src := *rs[0].Source
	src.TailEstimated = rs[len(rs)-1].Source.TailEstimated
	return &src
}
func runs(rs []*model.Recording) [][]*model.Recording {
	var out [][]*model.Recording
	for len(rs) > 0 {
		i := 1
		for i < len(rs) && adjacent(rs[i-1], rs[i]) {
			i++
		}
		out = append(out, rs[:i])
		rs = rs[i:]
	}
	return out
}

// mergeFormatGroup parses segments, groups by compatibility, and merges eligible groups.
// For MJPEG format, it skips ParseSegment and calls MergeMJPEGSegments directly.
func (m *MergeManager) mergeFormatGroup(ctx context.Context, cameraID, format string, recs []*model.Recording, cfg config.MergeConfig, budget *diskBudget) (merged, segments int, freed int64) {
	if groups := runs(recs); len(groups) > 1 {
		for _, group := range groups {
			if len(group) < cfg.MinSegmentsToMerge {
				continue
			}
			batch := cfg
			if cfg.BatchLimit > 0 {
				batch.BatchLimit -= segments
				if batch.BatchLimit < cfg.MinSegmentsToMerge {
					break
				}
			}
			a, b, c := m.mergeFormatGroup(ctx, cameraID, format, group, batch, budget)
			merged += a
			segments += b
			freed += c
		}
		return
	}
	// MJPEG segments are directories containing JPEG files — ParseSegment only handles MP4.
	if format == string(model.FormatMJPEG) {
		if cfg.BatchLimit > 0 && len(recs) > cfg.BatchLimit {
			recs = recs[:cfg.BatchLimit]
		}
		return m.mergeMJPEGGroup(ctx, cameraID, recs, cfg, budget)
	}

	// Only charge compatible runs against the batch. Stream the scan so
	// a long window never needs more than one batch of parsed MP4s.
	var infos []*SegmentInfo
	var group []*model.Recording
	var key recordingMergeKey
	var parseFailedIDs []string
	flush := func() {
		if len(group) > 0 && len(group) >= cfg.MinSegmentsToMerge {
			if ok, size := m.writeMergedGroup(ctx, cameraID, format, group, infos, budget); ok {
				merged++
				segments += len(group)
				freed += size
			}
		}
		group = nil
		infos = nil
	}
	for _, rec := range recs {
		if ctx.Err() != nil || (cfg.BatchLimit > 0 && cfg.BatchLimit-segments < cfg.MinSegmentsToMerge) {
			break
		}
		info, err := ParseSegment(rec.FilePath)
		if err != nil || info.UnsupportedAudio {
			flush()
			logger.Warn("merge skipped; retaining unreadable or unsupported segment", "recording_id", rec.ID, "error", err)
			parseFailedIDs = append(parseFailedIDs, rec.ID)
			continue
		}
		if info.Codec != format {
			flush()
			continue
		}
		next := mergeKey(rec, info)
		if len(group) > 0 && next != key {
			flush()
			if cfg.BatchLimit > 0 && cfg.BatchLimit-segments < cfg.MinSegmentsToMerge {
				break
			}
		}
		key = next
		group = append(group, rec)
		infos = append(infos, info)
		if cfg.BatchLimit > 0 && segments+len(group) >= cfg.BatchLimit {
			flush()
		}
	}
	flush()

	// Stop auto-retrying unreadable or unsupported segments; the originals stay indexed.
	if len(parseFailedIDs) > 0 {
		if err := m.db.SetMergeStatus(ctx, parseFailedIDs, model.MergeStatusFailed); err != nil {
			logger.Warn("failed to mark skipped merge segments", "error", err)
		} else {
			logger.Info("marked skipped segments as merge_status=failed", "count", len(parseFailedIDs))
		}
	}

	return merged, segments, freed
}

// writeMergedGroup remuxes recordings+infos into one file and replaces the DB rows.
// Caller must hold the per-camera lock. recordings must be ordered by started_at.
func (m *MergeManager) writeMergedGroup(ctx context.Context, cameraID, format string, recordings []*model.Recording, segmentInfos []*SegmentInfo, budget *diskBudget) (ok bool, freed int64) {
	if len(runs(recordings)) != 1 || len(recordings) == 0 || len(recordings) != len(segmentInfos) {
		return false, 0
	}
	var estSize int64
	for _, r := range recordings {
		estSize += r.FileSize
	}
	if budget == nil {
		budget = m.loadDiskBudget()
	}
	required := estSize * 11 / 10
	if !budget.reserve(required) {
		logger.Warn("insufficient disk space for merge", "camera_id", cameraID, "needed", required)
		return false, 0
	}

	tempPath, finalPath, err := m.store.CreateSegment(cameraID, format)
	if err != nil {
		logger.Warn("failed to create merge output segment", "error", err)
		return false, 0
	}

	if err := MergeMP4Segments(segmentInfos, tempPath); err != nil {
		logger.Error("failed to merge MP4 segments", "camera_id", cameraID, "error", err)
		os.Remove(tempPath)
		return false, 0
	}

	if err := verifyMerged(tempPath, segmentInfos); err != nil {
		logger.Warn("reject invalid merged output", "error", err)
		os.Remove(tempPath)
		return false, 0
	}
	fi, err := os.Stat(tempPath)
	if err != nil || fi.Size() == 0 {
		logger.Error("merged file is empty or missing", "temp_path", tempPath)
		os.Remove(tempPath)
		return false, 0
	}

	if err := m.store.CloseSegment(tempPath, finalPath); err != nil {
		logger.Error("failed to finalize merged segment", "error", err)
		os.Remove(tempPath)
		return false, 0
	}

	var totalDuration float64
	var totalFrames int
	for _, si := range segmentInfos {
		totalDuration += si.TotalDuration.Seconds()
		totalFrames += si.SampleCount
	}
	startTime := recordings[0].StartedAt
	endTime := recordings[len(recordings)-1].EndedAt

	mergedRec := &model.Recording{
		ID:       fmt.Sprintf("%d", time.Now().UnixNano()),
		CameraID: cameraID,
		Archived: recordings[0].Archived,
		Source:   mergedSource(recordings), StreamID: recordings[0].StreamID,
		GapReason:     recordings[0].GapReason,
		ReconnectedAt: recordings[0].ReconnectedAt,
		FilePath:      finalPath,
		Format:        model.Format(format),
		StartedAt:     startTime,
		EndedAt:       endTime,
		Duration:      totalDuration,
		FileSize:      fi.Size(),
		FrameCount:    totalFrames,
		Merged:        true,
	}

	ids := make([]string, len(recordings))
	for i, r := range recordings {
		ids[i] = r.ID
	}
	if err := m.db.MergeAndReplaceRecordings(ctx, mergedRec, ids); err != nil {
		logger.Error("failed to merge and replace recordings", "camera_id", cameraID, "error", err)
		os.Remove(finalPath)
		return false, 0
	}

	var oldSize int64
	for _, r := range recordings {
		oldSize += r.FileSize
		m.store.DeleteFile(r.FilePath)
	}

	logger.Info("merged segments",
		"camera_id", cameraID,
		"segments", len(recordings),
		"duration_s", totalDuration,
		"size_bytes", fi.Size(),
		"freed_bytes", oldSize,
	)
	return true, oldSize
}

// MergeHour appends pending segments in the configured UTC window of `at` onto that window's bucket.
// Rolling merge uses this with min_age=0. Caller should not hold the camera lock.
func (m *MergeManager) MergeHour(ctx context.Context, cameraID string, at time.Time) error {
	cfg := m.getGlobalCfg()
	effectiveCfg := config.ResolveMergeConfig(cfg, m.getCameraCfg(cameraID))
	if !effectiveCfg.Enabled {
		return nil
	}
	unlock := m.lockCamera(cameraID)
	defer unlock()
	return m.mergeHourLocked(ctx, cameraID, at, effectiveCfg)
}

func hourWindowUTC(t time.Time) (start, end time.Time) {
	return mergeWindowUTC(t, time.Hour)
}

func mergeWindowUTC(t time.Time, window time.Duration) (start, end time.Time) {
	if window <= 0 {
		window = time.Hour
	}
	t = t.UTC()
	start = t.Truncate(window)
	return start, start.Add(window)
}

func (m *MergeManager) mergeHourLocked(ctx context.Context, cameraID string, at time.Time, cfg config.MergeConfig) error {
	windowStart, windowEnd := mergeWindowUTC(at, cfg.WindowSizeDuration())
	pending, err := m.db.ListMergeableSegments(ctx, cameraID, windowStart, windowEnd)
	if err != nil {
		return fmt.Errorf("list pending: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}
	buckets, err := m.db.ListWindowMergedRecordings(ctx, cameraID, windowStart, windowEnd)
	if err != nil {
		return fmt.Errorf("list hour buckets: %w", err)
	}
	for _, rec := range buckets {
		if err := reconcileMergeJournal(ctx, m.db, rec.FilePath); err != nil {
			logger.Warn("merge journal reconcile failed", "file", rec.FilePath, "error", err)
		}
	}
	budget := m.loadDiskBudget()

	byFormat := groupByFormat(pending)
	for format, pendingRecs := range byFormat {
		if format == string(model.FormatMJPEG) || format == "jpeg" {
			rollCfg := cfg
			rollCfg.MinSegmentsToMerge = 2
			for _, run := range runs(pendingRecs) {
				m.mergeMJPEGGroup(ctx, cameraID, run, rollCfg, budget)
			}
			continue
		}

		type parsedRec struct {
			rec  *model.Recording
			info *SegmentInfo
		}
		parseAll := func(recs []*model.Recording, pending bool) []parsedRec {
			var out []parsedRec
			var unsupportedIDs []string
			for _, rec := range recs {
				info, err := ParseSegmentTables(rec.FilePath)
				if err != nil {
					logger.Warn("rolling skip unreadable segment", "recording_id", rec.ID, "error", err)
					continue
				}
				if info.UnsupportedAudio {
					logger.Warn("rolling merge skipped; retaining segment with unsupported audio", "recording_id", rec.ID)
					if pending {
						unsupportedIDs = append(unsupportedIDs, rec.ID)
					}
					continue
				}
				out = append(out, parsedRec{rec: rec, info: info})
			}
			if len(unsupportedIDs) != 0 {
				if err := m.db.SetMergeStatus(ctx, unsupportedIDs, model.MergeStatusFailed); err != nil {
					logger.Warn("failed to mark unsupported rolling segments", "camera_id", cameraID, "error", err)
				}
			}
			return out
		}

		pendingParsed := parseAll(pendingRecs, true)
		bucketParsed := parseAll(filterByFormat(buckets, format), false)

		pendingGroups := make(map[recordingMergeKey][]parsedRec)
		for _, p := range pendingParsed {
			pendingGroups[mergeKey(p.rec, p.info)] = append(pendingGroups[mergeKey(p.rec, p.info)], p)
		}
		bucketByKey := make(map[recordingMergeKey]parsedRec)
		for _, p := range bucketParsed {
			bucketByKey[mergeKey(p.rec, p.info)] = p // last in started_at order wins
		}

		for key, group := range pendingGroups {
			addRecs := make([]*model.Recording, 0, len(group))
			addInfos := make([]*SegmentInfo, 0, len(group))
			for _, g := range group {
				addRecs = append(addRecs, g.rec)
				addInfos = append(addInfos, g.info)
			}
			if bucket, ok := bucketByKey[key]; ok && adjacent(bucket.rec, addRecs[0]) && len(runs(addRecs)) == 1 {
				err := m.appendOntoBucket(ctx, cameraID, bucket.rec, addRecs, addInfos, budget)
				if err == nil {
					continue
				}
				if errors.Is(err, errMergeNeedSpace) {
					logger.Warn("insufficient disk space to append hour file", "camera_id", cameraID)
					continue
				}
				if errors.Is(err, errAppendNotPossible) {
					recs := make([]*model.Recording, 0, 1+len(addRecs))
					infos := make([]*SegmentInfo, 0, 1+len(addInfos))
					recs = append(recs, bucket.rec)
					infos = append(infos, bucket.info)
					recs = append(recs, addRecs...)
					infos = append(infos, addInfos...)
					m.writeMergedGroup(ctx, cameraID, format, recs, infos, budget)
					continue
				}
				logger.Warn("append onto hour file failed", "camera_id", cameraID, "error", err)
				continue
			}
			if len(addRecs) < 2 {
				continue
			}
			for _, run := range runs(addRecs) {
				if len(run) >= 2 {
					m.writeMergedGroup(ctx, cameraID, format, run, addInfos[:len(run)], budget)
				}
				addInfos = addInfos[len(run):]
			}
		}
	}
	return nil
}

// appendOntoBucket copies only the new segments onto an existing hour file and keeps that recording row.
func (m *MergeManager) appendOntoBucket(ctx context.Context, cameraID string, bucket *model.Recording, addRecs []*model.Recording, addInfos []*SegmentInfo, budget *diskBudget) error {
	if bucket == nil || len(addRecs) == 0 || len(addRecs) != len(addInfos) {
		return fmt.Errorf("nothing to append")
	}
	if !adjacent(bucket, addRecs[0]) || len(runs(addRecs)) != 1 {
		return fmt.Errorf("discontinuous append")
	}
	if err := reconcileMergeJournal(ctx, m.db, bucket.FilePath); err != nil {
		return err
	}
	info, err := ParseSegmentTables(bucket.FilePath)
	if err != nil {
		return err
	}
	fi, err := os.Stat(bucket.FilePath)
	if err != nil {
		return err
	}
	if !segmentAppendable(info, fi.Size()) {
		return errAppendNotPossible
	}
	var need int64
	ids := make([]string, len(addRecs))
	paths := make([]string, len(addRecs))
	for i, r := range addRecs {
		need += r.FileSize
		ids[i] = r.ID
		paths[i] = r.FilePath
	}
	if budget == nil {
		budget = m.loadDiskBudget()
	}
	if !budget.reserve(need) {
		return errMergeNeedSpace
	}

	moov := make([]byte, info.MoovSize)
	mf, err := os.Open(info.FilePath)
	if err != nil {
		return err
	}
	_, err = mf.ReadAt(moov, info.MoovOffset)
	mf.Close()
	if err != nil {
		return err
	}
	journal := mergeJournal{
		mdatOffset: info.MdatOffset,
		moovOffset: info.MoovOffset,
		moovSize:   info.MoovSize,
		mdatSize:   uint32(info.MdatSize),
		ids:        ids,
		paths:      paths,
		oldMoov:    moov,
	}
	if err := writeMergeJournal(info.FilePath, journal); err != nil {
		return err
	}
	if err := AppendMP4Samples(info, addInfos); err != nil {
		// The journal is already on disk. Do not report errAppendNotPossible here:
		// the caller would remux a file that the next pass should restore instead.
		return fmt.Errorf("append samples: %v", err)
	}

	if err := verifyMerged(info.FilePath, append([]*SegmentInfo{info}, addInfos...)); err != nil {
		if restoreErr := restoreJournalFile(info.FilePath, journal); restoreErr == nil {
			_ = os.Remove(journalPath(info.FilePath))
		}
		return err
	}
	for _, p := range paths {
		if err := hideConsumed(p); err != nil {
			unhideConsumed(paths)
			_ = restoreJournalFile(info.FilePath, journal)
			_ = os.Remove(journalPath(info.FilePath))
			return err
		}
	}

	fi, err = os.Stat(info.FilePath)
	if err != nil {
		unhideConsumed(paths)
		_ = restoreJournalFile(info.FilePath, journal)
		_ = os.Remove(journalPath(info.FilePath))
		return err
	}
	end := bucket.EndedAt
	duration := info.TotalDuration.Seconds()
	frames := info.SampleCount
	for i, rec := range addRecs {
		if rec.EndedAt.After(end) {
			end = rec.EndedAt
		}
		duration += addInfos[i].TotalDuration.Seconds()
		frames += addInfos[i].SampleCount
	}
	updated := *bucket
	updated.Source = mergedSource(addRecs)
	updated.EndedAt = end
	updated.Duration = duration
	updated.FileSize = fi.Size()
	updated.FrameCount = frames
	if err := m.db.GrowMergedRecording(ctx, &updated, ids); err != nil {
		unhideConsumed(paths)
		_ = restoreJournalFile(info.FilePath, journal)
		_ = os.Remove(journalPath(info.FilePath))
		return err
	}
	if err := os.Remove(journalPath(info.FilePath)); err != nil {
		logger.Warn("remove merge journal", "file", info.FilePath, "error", err)
	}
	var freed int64
	for i, p := range paths {
		if err := os.Remove(consumedPath(p)); err != nil && !os.IsNotExist(err) {
			logger.Warn("remove consumed segment", "path", p, "error", err)
		}
		freed += addRecs[i].FileSize
	}
	logger.Info("appended segments onto hour file",
		"camera_id", cameraID,
		"recording_id", bucket.ID,
		"segments", len(addRecs),
		"size_bytes", fi.Size(),
		"freed_bytes", freed,
	)
	return nil
}

func filterByFormat(recs []*model.Recording, format string) []*model.Recording {
	var out []*model.Recording
	for _, r := range recs {
		if string(r.Format) == format {
			out = append(out, r)
		}
	}
	return out
}

// groupByFormat partitions recordings by their format string.
func groupByFormat(recs []*model.Recording) map[string][]*model.Recording {
	m := make(map[string][]*model.Recording)
	for _, r := range recs {
		f := string(r.Format)
		m[f] = append(m[f], r)
	}
	return m
}

// mergeMJPEGGroup merges MJPEG segment directories into a single merged directory.
// MJPEG segments cannot be parsed by ParseSegment (MP4-only), so this path
// collects all MJPEG recordings and delegates to MergeMJPEGSegments.
func (m *MergeManager) mergeMJPEGGroup(ctx context.Context, cameraID string, recs []*model.Recording, cfg config.MergeConfig, budget *diskBudget) (merged, segments int, freed int64) {
	if len(recs) < cfg.MinSegmentsToMerge {
		return 0, 0, 0
	}

	// Estimate merged size from source recordings.
	var estSize int64
	for _, r := range recs {
		estSize += r.FileSize
	}

	if budget == nil {
		budget = m.loadDiskBudget()
	}
	required := estSize * 11 / 10
	if !budget.reserve(required) {
		logger.Warn("insufficient disk space for MJPEG merge", "camera_id", cameraID, "needed", required)
		return 0, 0, 0
	}

	// Stage links without retiring originals before the DB transaction.
	mergedRec, err := MergeMJPEGSegments(ctx, recs, m.store, cameraID)
	if err != nil {
		logger.Error("failed to merge MJPEG segments", "camera_id", cameraID, "error", err)
		return 0, 0, 0
	}

	// Mark as merged.
	mergedRec.Merged = true
	mergedRec.Archived = recs[0].Archived

	// Atomic: insert merged recording + delete old recordings in single transaction.
	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.ID
	}
	if err := m.db.MergeAndReplaceRecordings(ctx, mergedRec, ids); err != nil {
		logger.Error("failed to merge and replace MJPEG recordings", "camera_id", cameraID, "error", err)
		// Originals remain available on rollback.
		os.RemoveAll(mergedRec.FilePath)
		return 0, 0, 0
	}

	for _, r := range recs {
		if err := retireLinkedJPEGs(r.FilePath, mergedRec.FilePath); err != nil {
			logger.Warn("retire merged MJPEG source", "error", err)
		}
	}
	logger.Info("merged MJPEG segments",
		"camera_id", cameraID,
		"segments", len(recs),
		"duration_s", mergedRec.Duration,
		"size_bytes", mergedRec.FileSize,
		"freed_bytes", estSize,
	)

	return 1, len(recs), estSize
}

func verifyMerged(path string, inputs []*SegmentInfo) error {
	got, err := ParseSegmentTables(path)
	if err != nil {
		return err
	}
	video, audio := 0, 0
	for _, in := range inputs {
		video += in.SampleCount
		audio += in.AudioSampleCount
	}
	if got.SampleCount != video || got.AudioSampleCount != audio || mergeGroupKey(got) != mergeGroupKey(inputs[0]) {
		return fmt.Errorf("merged sample tables do not match originals")
	}
	return nil
}
