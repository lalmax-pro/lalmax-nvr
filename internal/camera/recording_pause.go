package camera

import (
	"context"
	"fmt"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
)

// PauseRecording is a temporary pause used by the runtime (for example after an event).
func (cm *CameraManager) PauseRecording(ctx context.Context, cameraID string) error {
	return cm.pauseRecording(ctx, cameraID, false)
}

// PauseRecordingManually saves the camera-scoped operator override before fencing the writer.
func (cm *CameraManager) PauseRecordingManually(ctx context.Context, cameraID string) error {
	return cm.pauseRecording(ctx, cameraID, true)
}

func (cm *CameraManager) pauseRecording(ctx context.Context, cameraID string, manual bool) error {
	unlockCam := cm.lockCamera(cameraID)
	defer unlockCam()

	cm.mu.RLock()
	cam := cm.cameraSnapshotLocked(cameraID)
	rec := cm.recorders[cameraID]
	already := cm.pausedRecorders[cameraID]
	cm.mu.RUnlock()

	if manual && cam == nil {
		return &model.CameraNotFoundError{CameraID: cameraID}
	}
	if cam != nil && cam.ManualRecordingPaused {
		return nil
	}
	if manual {
		if err := cm.saveManualPauseHeld(ctx, cameraID, true); err != nil {
			return err
		}
	}
	if already {
		return nil
	}
	if cam != nil && cm.groupCovers(*cam) {
		if !manual {
			cm.setRuntimePause(cameraID, true)
		}
		cm.groupWriter.SetStreamWriting(cameraID, config.IngestStreamID(*cam), false)
		cm.kickRecording()
	} else if cam != nil && cm.RecordsViaTask(*cam) {
		if !manual {
			cm.setRuntimePause(cameraID, true)
		}
		cm.stopRecordTask(ctx, *cam, recorder.ReasonPlanInactive)
		cm.kickRecording()
	} else if rec != nil {
		if pausable, ok := rec.(model.PausableRecorder); ok {
			pausable.Pause()
		} else if err := rec.Stop(); err != nil {
			logger.Warn("failed to stop recorder for pause", "camera_id", cameraID, "error", err)
		}
		cm.setRuntimePause(cameraID, true)
		if cm.metrics != nil {
			cm.metrics.ActiveCameras.Dec()
		}
	} else if !manual {
		return &model.CameraNotFoundError{CameraID: cameraID}
	}
	logger.Info("paused recording for camera", "camera_id", cameraID)
	return nil
}

// ResumeRecording clears only a temporary pause. An event cannot override a manual pause.
func (cm *CameraManager) ResumeRecording(ctx context.Context, cameraID string) error {
	return cm.resumeRecording(ctx, cameraID, false)
}

// ResumeRecordingManually clears the durable operator override and resumes the current binding.
func (cm *CameraManager) ResumeRecordingManually(ctx context.Context, cameraID string) error {
	return cm.resumeRecording(ctx, cameraID, true)
}

func (cm *CameraManager) resumeRecording(ctx context.Context, cameraID string, manual bool) error {
	unlockCam := cm.lockCamera(cameraID)
	defer unlockCam()

	cm.mu.RLock()
	cam := cm.cameraSnapshotLocked(cameraID)
	paused := cm.recordingPausedLocked(cameraID)
	rec := cm.recorders[cameraID]
	retry, rebindPending := cm.bindingRetries[cameraID]
	cm.mu.RUnlock()
	if cam == nil && manual {
		return &model.CameraNotFoundError{CameraID: cameraID}
	}
	if cam != nil && cam.ManualRecordingPaused && !manual {
		return nil
	}
	if !paused {
		return fmt.Errorf("camera %q recording is not paused", cameraID)
	}
	group := cam != nil && cm.groupCovers(*cam)
	task := cam != nil && cm.RecordsViaTask(*cam)
	if !group && !task && !rebindPending && (cam == nil || rec == nil && !cam.ManualRecordingPaused) {
		return &model.CameraNotFoundError{CameraID: cameraID}
	}
	if cam != nil && cam.ManualRecordingPaused {
		if err := cm.saveManualPauseHeld(ctx, cameraID, false); err != nil {
			return err
		}
	}
	cm.setRuntimePause(cameraID, false)
	if rebindPending {
		cm.mu.Lock()
		retry.oldWasPaused = cam != nil && rec != nil
		cm.bindingRetries[cameraID] = retry
		cm.mu.Unlock()
		return cm.reconcileCameraBindingHeld(ctx, cameraID)
	}
	if group {
		if !cm.kickRecording() {
			cm.groupWriter.SetStreamWriting(cameraID, config.IngestStreamID(*cam), true)
			cm.groupWriter.AttachCameraContext(ctx, *cam)
		}
	} else if task {
		if !cm.kickRecording() {
			if tasks := cm.recordTaskManager(); tasks != nil {
				if err := tasks.Ensure(ctx, cm.ingestStreamID(*cam)); err != nil {
					logger.Debug("record task resume deferred", "camera_id", cameraID, "error", err)
				}
			}
		}
	} else if pausable, ok := rec.(model.PausableRecorder); ok {
		pausable.Resume()
		if cm.metrics != nil {
			cm.metrics.ActiveCameras.Inc()
		}
	} else if rec != nil || cam.Enabled && cam.ActivationState != config.ActivationPending {
		cm.mu.Lock()
		old := cm.detachRecorderLocked(cameraID)
		segDur, err := time.ParseDuration(cm.cfg.Storage.SegmentDuration)
		if err != nil {
			segDur = recorder.DefaultSegmentDur
		}
		// The original camera snapshot still contains the pre-resume override.
		current := *cm.getCameraConfigByID(cameraID)
		cm.mu.Unlock()
		stopDetachedRecorder(cameraID, old)
		if err := cm.startRecorderHeld(ctx, current, segDur); err != nil {
			return fmt.Errorf("failed to resume recording: %w", err)
		}
	}
	logger.Info("resumed recording for camera", "camera_id", cameraID)
	return nil
}

// saveManualPauseHeld requires the per-camera lifecycle lock, not cm.mu.
func (cm *CameraManager) saveManualPauseHeld(ctx context.Context, cameraID string, paused bool) error {
	if cm.db != nil {
		if err := cm.db.SetManualRecordingPaused(ctx, cameraID, paused); err != nil {
			return fmt.Errorf("save manual recording pause for camera %q: %w", cameraID, err)
		}
	}
	cm.mu.Lock()
	cm.getCameraConfigByID(cameraID).ManualRecordingPaused = paused
	cm.mu.Unlock()
	return nil
}

func (cm *CameraManager) setRuntimePause(cameraID string, paused bool) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if paused {
		cm.pausedRecorders[cameraID] = true
	} else {
		delete(cm.pausedRecorders, cameraID)
	}
}

func (cm *CameraManager) cameraSnapshotLocked(cameraID string) *config.CameraConfig {
	cam := cm.getCameraConfigByID(cameraID)
	if cam == nil {
		return nil
	}
	snapshot := *cam
	return &snapshot
}

func (cm *CameraManager) recordingPausedLocked(cameraID string) bool {
	cam := cm.getCameraConfigByID(cameraID)
	return cm.pausedRecorders[cameraID] || cam != nil && cam.ManualRecordingPaused
}

// RecordingPaused returns the effective pause, including the persisted operator override.
func (cm *CameraManager) RecordingPaused(cameraID string) bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.recordingPausedLocked(cameraID)
}
