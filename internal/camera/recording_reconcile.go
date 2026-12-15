package camera

import (
	"context"

	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
)

// ReconcilePlannedWriter applies a live stream's plan to its current camera.
// Revalidate ownership under the same lock used for bind and pause. The
// scheduler never owns the publisher or replays an old camera command.
func (cm *CameraManager) ReconcilePlannedWriter(ctx context.Context, streamID string, want bool) (handled, retry bool) {
	cam := cm.CameraByStream(streamID)
	if cam == nil {
		return false, false
	}
	lk := cm.cameraLock(cam.ID)
	if !lk.TryLock() {
		return true, true
	}
	defer lk.Unlock()
	current := cm.CameraByStream(streamID)
	if current == nil || current.ID != cam.ID || !recorder.EventBindingMatches(ctx, current.ID, current.BindingRevision) {
		return true, true // re-evaluate the new owner on the next pass
	}
	cm.mu.RLock()
	writer, tasks := cm.groupWriter, cm.recordTasks
	paused := cm.recordingPausedLocked(cam.ID)
	cm.mu.RUnlock()

	group := writer != nil && writer.Covers(*current)
	if !group && !paused {
		return false, false
	}
	if group {
		// Pause before fencing a task and never enable the group while an
		// explicitly requested derived writer still owns the stream.
		if !want || paused {
			writer.SetStreamWriting(cam.ID, streamID, false)
		}
	}
	if tasks != nil && tasks.HasWriter(streamID) {
		if tasks.IsExplicitDerived(streamID) {
			if group {
				writer.SetStreamWriting(cam.ID, streamID, false)
			}
			return true, false
		}
		reason := recorder.ReasonGroupHandoff
		if paused || !want {
			reason = recorder.ReasonPlanInactive
		}
		if err := tasks.Stop(ctx, streamID, reason); err != nil {
			logger.Warn("planned recorder handoff pending", "stream_id", streamID, "error", err)
			return true, true
		}
	}
	if group {
		writer.SetBoundWriting(*current, streamID, want && !paused)
		writer.AttachCameraContext(ctx, *current)
	}
	return true, false
}
