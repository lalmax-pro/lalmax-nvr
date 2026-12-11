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
	}

	cm.mu.Lock()
	cam := cm.getCameraConfigByID(cameraID)
	changed := config.IngestStreamID(*cam) != streamID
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
	if pending {
		_ = cm.applyCameraBindingHeld(ctx, cameraID, false)
	}
	return nil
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
	cam := cm.GetCameraConfig(cameraID)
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
		cam.StreamID = desired.StreamID
		cm.mu.Lock()
		cm.getCameraConfigByID(cameraID).StreamID = cam.StreamID
		cm.mu.Unlock()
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
	for {
		select {
		case <-ctx.Done():
			return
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
