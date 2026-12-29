package camera

import (
	"context"
	"fmt"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
)

const bindingRetryTick = 2 * time.Second

type bindingRetry struct {
	delay        time.Duration
	next         time.Time
	oldWasPaused bool
}

// SetCameraStream changes the binding without requiring a caller snapshot. The
// repository still refuses to take a stream owned by another camera.
func (cm *CameraManager) SetCameraStream(ctx context.Context, cameraID, streamID string) error {
	return cm.setCameraStream(ctx, cameraID, streamID, nil)
}

// SetCameraStreamIfCurrent rejects stale bind and unbind requests.
func (cm *CameraManager) SetCameraStreamIfCurrent(ctx context.Context, cameraID, streamID, expectedStream string) error {
	return cm.setCameraStream(ctx, cameraID, streamID, &expectedStream)
}

func (cm *CameraManager) setCameraStream(ctx context.Context, cameraID, streamID string, expectedStream *string) error {
	if streamID == "" {
		return fmt.Errorf("stream ID is required")
	}
	unlock := cm.lockCamera(cameraID)
	defer unlock()

	if cm.GetCameraConfig(cameraID) == nil {
		return &model.CameraNotFoundError{CameraID: cameraID}
	}
	if cm.db != nil {
		var err error
		if expectedStream == nil {
			err = cm.db.SetCameraStream(ctx, cameraID, streamID)
		} else {
			err = cm.db.SetCameraStreamIfCurrent(ctx, cameraID, streamID, *expectedStream)
		}
		if err != nil {
			return err
		}
		logger.InfoContext(ctx, "camera binding committed", "state", "committed", "camera_id", cameraID, "stream_id", streamID)
	}

	revision := ""
	if cm.db != nil {
		if row, e := cm.db.GetBindingByCameraID(ctx, cameraID); e == nil && row != nil && row.StreamID == streamID {
			revision = row.Revision
		}
	}
	cm.publishBindingHeld(ctx, cameraID, streamID, revision)
	return nil
}

// publishBindingHeld is shared by successful commits and missed notifications.
// The caller holds the camera lifecycle lock. Never write a scan back to SQL.
func (cm *CameraManager) publishBindingHeld(ctx context.Context, cameraID, streamID, revision string) {
	if cm.updateBindingHeld(ctx, cameraID, streamID, revision) {
		_ = cm.applyCameraBindingHeld(ctx, cameraID, false)
	}
}

func (cm *CameraManager) updateBindingHeld(ctx context.Context, cameraID, streamID, revision string) bool {
	cm.mu.Lock()
	cam := cm.getCameraConfigByID(cameraID)
	if cam == nil {
		cm.mu.Unlock()
		return false
	}
	changed := config.IngestStreamID(*cam) != streamID || cam.BindingRevision != revision
	cam.BindingRevision = revision
	cam.StreamID = streamID
	current := *cam
	writer := cm.groupWriter
	scheduled := cm.recordingReconcile != nil
	_, pending := cm.bindingRetries[cameraID]
	if changed && (cm.recorders[cameraID] != nil || pending) {
		retry := cm.bindingRetries[cameraID]
		cm.bindingRetries[cameraID] = bindingRetry{oldWasPaused: retry.oldWasPaused}
		pending = true
	}
	cm.mu.Unlock()

	if changed {
		logger.InfoContext(ctx, "in-memory binding applied", "state", "binding_applied", "camera_id", cameraID, "stream_id", streamID, "recorder_pending", pending)
		// Plans stay with their streams. Retire the previous binding's write
		// intent and let the scheduler apply the current plan to the new one.
		if writer != nil {
			if scheduled {
				writer.SetStreamWriting(cameraID, streamID, false)
			}
			writer.AttachCameraContext(ctx, current)
		}
		cm.kickRecording()
	}

	// Retain the synchronous fast path, but the response reports the commit,
	// not readiness. A failed or canceled attempt stays pending independently
	// of the request. Idle cameras are not started just because they were bound.
	return pending
}

// clearBindingRetry is called under the camera lock when an explicit lifecycle
// operation supersedes a pending rebind.
func (cm *CameraManager) clearBindingRetry(cameraID string) {
	cm.mu.Lock()
	delete(cm.bindingRetries, cameraID)
	cm.mu.Unlock()
}

func (cm *CameraManager) reconcileCameraBindingHeld(ctx context.Context, cameraID string) error {
	return cm.applyCameraBindingHeld(ctx, cameraID, true)
}

func (cm *CameraManager) applyCameraBindingHeld(ctx context.Context, cameraID string, reload bool) error {
	cm.mu.RLock()
	retry, pending := cm.bindingRetries[cameraID]
	paused := cm.recordingPausedLocked(cameraID)
	cm.mu.RUnlock()
	if !pending || paused {
		return nil
	}
	err := cm.applyBoundRecorderHeld(ctx, cameraID, reload, retry.oldWasPaused)
	if err == nil {
		cm.clearBindingRetry(cameraID)
		return nil
	}
	retry.delay = min(max(retry.delay*2, bindingRetryTick), 30*time.Second)
	retry.next = time.Now().Add(retry.delay)
	cm.mu.Lock()
	cm.bindingRetries[cameraID] = retry
	cm.mu.Unlock()
	logger.Warn("camera recorder binding pending", "camera_id", cameraID, "retry_in", retry.delay, "error", err)
	return err
}

func (cm *CameraManager) applyBoundRecorderHeld(ctx context.Context, cameraID string, reload, oldWasPaused bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cm.mu.RLock()
	cam := cm.cameraSnapshotLocked(cameraID)
	cm.mu.RUnlock()
	if cam == nil || !cam.Enabled || cam.ActivationState == config.ActivationPending {
		return nil
	}
	if reload && cm.db != nil {
		// Reload the committed ingest identity; the retry stores no old stream.
		desired, err := cm.db.GetCameraIngestConfig(ctx, cameraID)
		if err != nil {
			return err
		}
		if desired == nil {
			return nil
		}
		if config.IngestStreamID(*cam) != desired.StreamID || cam.BindingRevision != desired.BindingRevision {
			if err := cm.db.CheckCameraStreamBinding(ctx, cameraID, desired.StreamID); err != nil {
				return err
			}
			cm.updateBindingHeld(ctx, cameraID, desired.StreamID, desired.BindingRevision)
			cam.BindingRevision = desired.BindingRevision
			cam.StreamID = desired.StreamID
		}
	}
	cm.mu.RLock()
	rec := cm.recorders[cameraID]
	duration := cm.cfg.Storage.SegmentDuration
	cm.mu.RUnlock()
	// Never stop a shared upstream by stream name. If the local recorder
	// cannot stop, keep it registered and retry rather than start two writers.
	if rec != nil {
		if err := rec.Stop(); err != nil {
			return err
		}
		cm.mu.Lock()
		cm.detachRecorderLocked(cameraID)
		if cm.metrics != nil && !oldWasPaused {
			cm.metrics.ActiveCameras.Dec()
		}
		cm.mu.Unlock()
		cm.healthMgr.OnCameraRemoved(cameraID, rec)
	}
	segDur, err := time.ParseDuration(duration)
	if err != nil {
		segDur = recorder.DefaultSegmentDur
	}
	return cm.startRecorderWithPullCleanupHeld(ctx, *cam, segDur, false)
}

// RunBindingReconciler retries failed local recorder transitions. On process
// start, the normal DB config load and recorder startup use committed bindings,
// so pending operations don't need to be replayed after a restart.
func (cm *CameraManager) RunBindingReconciler(ctx context.Context) {
	ticker := time.NewTicker(bindingRetryTick)
	defer ticker.Stop()
	relay := time.NewTicker(5 * time.Second)
	defer relay.Stop()
	audit := time.NewTicker(30 * time.Second)
	defer audit.Stop()
	cm.auditBindings(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-relay.C:
			cm.reconcileRTSPPulls(ctx)
		case <-audit.C:
			cm.auditBindings(ctx)
		case now := <-ticker.C:
			cm.reconcilePendingBindings(ctx, now)
		}
	}
}

func (cm *CameraManager) reconcilePendingBindings(ctx context.Context, now time.Time) {
	cm.mu.RLock()
	var due []string
	for id, retry := range cm.bindingRetries {
		if !cm.recordingPausedLocked(id) && !retry.next.After(now) {
			due = append(due, id)
		}
	}
	cm.mu.RUnlock()
	for _, id := range due {
		if ctx.Err() != nil {
			return
		}
		lk := cm.cameraLock(id)
		if !lk.TryLock() {
			continue // a busy camera must not block retries for other cameras
		}
		cm.mu.RLock()
		retry, pending := cm.bindingRetries[id]
		cm.mu.RUnlock()
		if pending && !retry.next.After(now) && ctx.Err() == nil {
			attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
			_ = cm.reconcileCameraBindingHeld(attempt, id)
			cancel()
		}
		lk.Unlock()
	}
}

// auditBindings uses one index scan in steady state. Rows are hints only:
// re-read a mismatch under the camera lock before changing subscriptions.
func (cm *CameraManager) auditBindings(parent context.Context) {
	if cm.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	rows, err := cm.db.ListStreamBindings(ctx)
	if err != nil {
		logger.Warn("camera binding scan failed", "error", err)
		return
	}
	cm.mu.RLock()
	active := make(map[string][2]string, len(cm.cfg.Cameras))
	for _, cam := range cm.cfg.Cameras {
		active[cam.ID] = [2]string{config.IngestStreamID(cam), cam.BindingRevision}
	}
	cm.mu.RUnlock()
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		id := row.CameraID
		if stream, ok := active[id]; !ok || stream == [2]string{row.StreamID, row.Revision} {
			continue
		}
		lk := cm.cameraLock(id)
		if !lk.TryLock() {
			continue
		}
		cm.auditBindingHeld(ctx, id)
		lk.Unlock()
		delete(active, id)
	}
}

func (cm *CameraManager) auditBindingHeld(ctx context.Context, id string) {
	cm.mu.RLock()
	cam := cm.cameraSnapshotLocked(id)
	cm.mu.RUnlock()
	if cam == nil {
		return
	}
	desired, err := cm.db.GetCameraIngestConfig(ctx, id)
	if err != nil {
		logger.Warn("camera binding read failed", "camera_id", id, "error", err)
		return
	}
	if desired == nil || (desired.StreamID == config.IngestStreamID(*cam) && desired.BindingRevision == cam.BindingRevision) {
		return
	}
	if err := cm.db.CheckCameraStreamBinding(ctx, id, desired.StreamID); err != nil {
		logger.Warn("camera binding not confirmed", "camera_id", id, "error", err)
		return
	}
	cm.publishBindingHeld(ctx, id, desired.StreamID, desired.BindingRevision)
}
