package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
)

type homeAssistantRecordingCommand string

const (
	haRecordingStart homeAssistantRecordingCommand = "start"
	haRecordingStop  homeAssistantRecordingCommand = "stop"
	haPlanEnable     homeAssistantRecordingCommand = "enable_plan"
	haPlanDisable    homeAssistantRecordingCommand = "disable_plan"
)

func (h *Handler) setHomeAssistantManualRecording(ctx context.Context, id string, active bool) {
	if h.recPlanner != nil && h.recPlanner.SetManualRecording(id, active) && h.reconcileRecording != nil {
		h.reconcileRecording(ctx)
	}
}

func (h *Handler) canStartHomeAssistantRecording(id string) bool {
	if media.IsSubStreamID(id) || h.isInternalMediaStream != nil && h.isInternalMediaStream(id) {
		return false
	}
	if h.camMgr == nil {
		return true
	}
	cam := h.camMgr.CameraByStream(id)
	return cam == nil || h.camMgr.UsesScheduledRecording(*cam) && !h.camMgr.RecordingPaused(cam.ID)
}

func (h *Handler) handleHomeAssistantRecordingControl(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command homeAssistantRecordingCommand `json:"command"`
	}
	if err := decodeHomeAssistantBody(w, r, &body); err != nil {
		writeError(w, 400, "invalid recording command")
		return
	}
	// Serialize with publication withdrawal so a revoked stream cannot retain a manual request.
	h.homeAssistantMu.Lock()
	defer h.homeAssistantMu.Unlock()
	if !h.requireHomeAssistantPublication(w, r) {
		return
	}
	id := streamIDFromRequest(r)
	switch body.Command {
	case haRecordingStart, haRecordingStop:
		if h.recPlanner == nil || h.reconcileRecording == nil {
			writeError(w, 503, "recording scheduler unavailable")
			return
		}
		if body.Command == haRecordingStart && !h.canStartHomeAssistantRecording(id) {
			writeError(w, 409, "recording paused or unsupported for this stream")
			return
		}
		h.setHomeAssistantManualRecording(r.Context(), id, body.Command == haRecordingStart)
	case haPlanEnable, haPlanDisable:
		err := h.db.SetRecordingPlanEnabled(r.Context(), id, body.Command == haPlanEnable)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "recording plan not found")
			return
		}
		if err != nil {
			writeError(w, 500, "failed to update recording plan")
			return
		}
		h.refreshRecordingPlans(r)
	default:
		writeError(w, 400, "invalid recording command")
		return
	}
	h.logSuccess(r, "home_assistant.recording."+string(body.Command), "stream", id, "recording command accepted", nil)
	writeJSON(w, 200, body)
}
