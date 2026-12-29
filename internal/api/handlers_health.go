package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/health"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// StabilityProvider provides camera stability quality data.
type StabilityProvider interface {
	GetAllStability() map[string]*health.StabilityData
	GetStability(cameraID string) *health.StabilityData
}

// HealthManager provides camera health status data.
type HealthManager interface {
	GetAllHealth() map[string]*model.CameraHealth
	GetCameraHealth(cameraID string) *model.CameraHealth
}

func (h *Handler) handleGetHealthStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.cameraHealthWithConfiguredCameras(r))
}

func (h *Handler) cameraRuntimeHealth() map[string]model.RecorderStatus {
	if h.camMgr == nil {
		return nil
	}
	return h.camMgr.HealthStatuses()
}

// GroupWriter subscriptions bypass the per-recorder health hooks. Fall back
// to runtime observations without hiding real alerts or mutating monitor data.
func effectiveCameraHealth(id string, enabled bool, observed *model.CameraHealth, runtime model.RecorderStatus) *model.CameraHealth {
	result := model.CameraHealth{CameraID: id}
	if observed != nil {
		result = *observed
	}
	switch {
	case !enabled:
		result.LatestStatus = string(model.StatusStopped)
	case result.LatestStatus != "" && result.LatestStatus != string(model.HealthStatusUnknown):
		return &result
	case runtime == model.StatusRecording:
		result.LatestStatus = string(model.HealthStatusHealthy)
	case runtime != "":
		result.LatestStatus = string(runtime)
	default:
		result.LatestStatus = string(model.HealthStatusUnknown)
	}
	return &result
}

// handleGetHealthEvents returns paginated health events from the database.
func (h *Handler) handleGetHealthEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	filter := storage.HealthEventsFilter{
		CameraID:  q.Get("camera_id"),
		EventType: q.Get("event_type"),
		Since:     q.Get("since"),
	}

	if v := q.Get("limit"); v != "" {
		limit, err := strconv.Atoi(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid limit parameter")
			return
		}
		filter.Limit = limit
	}

	if v := q.Get("offset"); v != "" {
		offset, err := strconv.Atoi(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid offset parameter")
			return
		}
		filter.Offset = offset
	}

	events, total, err := h.db.ListHealthEvents(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list health events")
		return
	}

	if events == nil {
		events = []model.HealthEvent{}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"events": events,
		"total":  total,
	})
}

// handleGetCameraHealth returns the health status for a single camera.
func (h *Handler) handleGetCameraHealth(w http.ResponseWriter, r *http.Request) {
	cameraID := chi.URLParam(r, "id")
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "missing camera id")
		return
	}

	var health *model.CameraHealth
	if h.healthMgr != nil {
		health = h.healthMgr.GetCameraHealth(cameraID)
	}
	if h.db != nil {
		cam, err := h.db.GetCamera(r.Context(), cameraID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load camera")
			return
		}
		if cam != nil && !cam.Archived {
			health = effectiveCameraHealth(cameraID, cam.Enabled, health, h.cameraRuntimeHealth()[cameraID])
		} else if health == nil || health.LatestStatus == string(model.HealthStatusUnknown) || cam != nil {
			health = nil
		}
	}
	if health == nil {
		writeError(w, http.StatusNotFound, "camera not found")
		return
	}

	writeJSON(w, http.StatusOK, health)
}

// handleGetStability returns stability quality data for all cameras.
func (h *Handler) handleGetStability(w http.ResponseWriter, r *http.Request) {
	if h.stabilityProvider == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"cameras": map[string]*health.StabilityData{}})
		return
	}
	all := h.stabilityProvider.GetAllStability()
	if all == nil {
		all = map[string]*health.StabilityData{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"cameras": all})
}

// handleGetCameraStability returns stability quality data for a single camera.
func (h *Handler) handleGetCameraStability(w http.ResponseWriter, r *http.Request) {
	cameraID := chi.URLParam(r, "camera_id")
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "missing camera id")
		return
	}

	if h.stabilityProvider == nil {
		writeError(w, http.StatusNotFound, "camera not found")
		return
	}

	data := h.stabilityProvider.GetStability(cameraID)
	if data == nil {
		writeError(w, http.StatusNotFound, "camera not found")
		return
	}

	writeJSON(w, http.StatusOK, data)
}
