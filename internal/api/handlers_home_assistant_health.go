package api

import (
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

type homeAssistantRecordingHealth struct {
	Active      *bool `json:"active"`
	Problem     *bool `json:"problem"`
	PlanEnabled *bool `json:"plan_enabled"`
}

// The runtime camera binding can differ from the camera ID. Standalone streams
// use the same task manager without a camera entry.
func (h *Handler) homeAssistantRecorderStatuses(streams map[string]media.StreamInfo) map[string]model.RecorderStatus {
	statuses := h.derivedRecorder.Status()
	for sid, status := range statuses {
		if status == model.StatusRecording && !streams[sid].Active {
			statuses[sid] = model.StatusOffline
		}
	}
	if h.camMgr == nil {
		return statuses
	}
	byCamera := h.camMgr.Status()
	writer, _ := h.groupStreamSource.(interface{ State(string) (bool, bool) })
	for _, cam := range h.camMgr.ListCameraConfigs() {
		sid := config.IngestStreamID(cam)
		status, known := byCamera[cam.ID]
		viaMedia := h.camMgr.RecordsViaTask(cam)
		if writer != nil {
			if attached, writing := writer.State(cam.ID); attached {
				known, viaMedia = true, true
				status = model.StatusPaused
				if writing {
					status = model.StatusRecording
				}
			}
		}
		if !known {
			continue
		}
		if status == model.StatusRecording && viaMedia && !streams[sid].Active {
			status = model.StatusOffline
		}
		statuses[sid] = status
	}
	return statuses
}

func (h *Handler) homeAssistantRecordingHealth(sid string, status model.RecorderStatus) homeAssistantRecordingHealth {
	var health homeAssistantRecordingHealth
	if enabled, loaded := h.recPlanner.PlanEnabled(sid); loaded {
		health.PlanEnabled = &enabled
	}
	switch status {
	case model.StatusRecording:
		health.Active, health.Problem = new(true), new(false)
	case model.StatusError, model.StatusReconnecting:
		health.Active, health.Problem = new(false), new(true)
	case model.StatusPaused:
		health.Active, health.Problem = new(false), new(false)
	case model.StatusStopped, model.StatusOffline, "":
		if status != "" || h.derivedRecorder != nil {
			health.Active = new(false)
			if desired, loaded := h.recPlanner.ShouldRecord(sid); loaded {
				health.Problem = &desired
			}
		}
	}
	return health
}
