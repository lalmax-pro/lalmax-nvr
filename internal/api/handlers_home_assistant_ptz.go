package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/onvif"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

func (h *Handler) validateHomeAssistantPTZUsers(w http.ResponseWriter, r *http.Request, streams []storage.HomeAssistantPublication) bool {
	if !slices.ContainsFunc(streams, func(p storage.HomeAssistantPublication) bool { return len(p.PTZUserIDs) > 0 }) {
		return true
	}
	users, err := h.db.ListUsers(r.Context())
	if err != nil {
		writeError(w, 500, "failed to load PTZ accounts")
		return false
	}
	eligible := make(map[int64]bool)
	for _, user := range users {
		if user.Enabled && user.Role == model.RoleUser {
			eligible[user.ID] = true
		}
	}
	for _, p := range streams {
		seen := make(map[int64]bool)
		for _, id := range p.PTZUserIDs {
			if id <= 0 || !eligible[id] || seen[id] {
				writeError(w, 400, "PTZ grants must reference distinct enabled regular users")
				return false
			}
			seen[id] = true
		}
	}
	return true
}

func (h *Handler) requireHomeAssistantPTZ(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := middleware.ContextUser(r)
		if user.Role.CanOperate() {
			next.ServeHTTP(w, r)
			return
		}
		cfg, err := h.db.GetHomeAssistantSettings(r.Context())
		if err != nil {
			writeError(w, 500, "failed to load PTZ permissions")
			return
		}
		sid := streamIDFromRequest(r)
		if !cfg.Enabled || !slices.ContainsFunc(cfg.Streams, func(p storage.HomeAssistantPublication) bool {
			return p.StreamID == sid && slices.Contains(p.PTZUserIDs, user.ID)
		}) {
			writeError(w, 403, "PTZ access not granted for this stream")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) homeAssistantCamera(w http.ResponseWriter, r *http.Request) *storage.CameraRow {
	if !h.requireHomeAssistantPublication(w, r) {
		return nil
	}
	id := streamIDFromRequest(r)
	binding, err := h.db.GetStreamBinding(r.Context(), id)
	if err != nil {
		writeError(w, 500, "failed to resolve camera binding")
		return nil
	}
	if binding != nil {
		id = binding.CameraID
	}
	cam, err := h.db.GetCamera(r.Context(), id)
	if err != nil {
		writeError(w, 500, "failed to resolve camera")
		return nil
	}
	if cam == nil || (cam.Protocol != "onvif" && cam.Protocol != "gb28181" && cam.Protocol != "xiaomi") {
		writeError(w, 400, "published stream has no supported camera")
		return nil
	}
	return cam
}

func (h *Handler) handleHomeAssistantPTZPresets(w http.ResponseWriter, r *http.Request) {
	cam := h.homeAssistantCamera(w, r)
	if cam == nil {
		return
	}
	if cam.Protocol != "onvif" {
		writeJSON(w, 200, map[string]any{"presets": []onvif.PTZPreset{}})
		return
	}
	if h.camMgr == nil {
		writeError(w, 503, "camera manager unavailable")
		return
	}
	controller, err := h.camMgr.GetONVIFPTZController(r.Context(), cam.ID)
	if err != nil {
		writeError(w, 502, "PTZ device unavailable")
		return
	}
	presets, err := controller.GetPresets(r.Context())
	if err != nil {
		writeError(w, 502, "PTZ presets unavailable")
		return
	}
	if presets == nil {
		presets = []onvif.PTZPreset{}
	}
	writeJSON(w, 200, map[string]any{"presets": presets})
}

func (h *Handler) handleHomeAssistantPTZ(w http.ResponseWriter, r *http.Request) {
	gbServer := h.gbServerSnapshot()
	cam := h.homeAssistantCamera(w, r)
	if cam == nil {
		return
	}
	var req struct {
		Mode        string  `json:"mode"`
		Pan         float64 `json:"pan"`
		Tilt        float64 `json:"tilt"`
		Zoom        float64 `json:"zoom"`
		Duration    float64 `json:"duration"`
		PresetToken string  `json:"preset_token"`
	}
	if err := decodeHomeAssistantBody(w, r, &req); err != nil {
		writeError(w, 400, "invalid PTZ command")
		return
	}
	if req.Mode != "continuous" && req.Mode != "absolute" && req.Mode != "relative" && req.Mode != "stop" && req.Mode != "goto_preset" {
		writeError(w, 400, "invalid PTZ mode")
		return
	}
	if math.Abs(req.Pan) > 1 || math.Abs(req.Tilt) > 1 || math.Abs(req.Zoom) > 1 || (req.Mode == "absolute" && req.Zoom < 0) {
		writeError(w, 400, "PTZ axes must be normalized to -1..1; absolute zoom is 0..1")
		return
	}
	if req.Duration == 0 {
		req.Duration = 0.5
	}
	if req.Duration < 0.1 || req.Duration > 5 {
		writeError(w, 400, "duration must be between 0.1 and 5 seconds")
		return
	}
	if req.Mode == "goto_preset" && (req.PresetToken == "" || len(req.PresetToken) > 128 || strings.ContainsAny(req.PresetToken, "<>&\"'\r\n")) {
		writeError(w, 400, "invalid preset token")
		return
	}
	var move func(context.Context) error
	var stop func(context.Context) error
	if cam.Protocol == "onvif" {
		if h.camMgr == nil {
			writeError(w, 503, "camera manager unavailable")
			return
		}
		controller, err := h.camMgr.GetONVIFPTZController(r.Context(), cam.ID)
		if err != nil {
			writeError(w, 502, "PTZ device unavailable")
			return
		}
		stop = func(ctx context.Context) error { return controller.Stop(ctx, true, true) }
		vec := onvif.PTZVector{Pan: req.Pan, Tilt: req.Tilt, Zoom: req.Zoom}
		move = func(ctx context.Context) error {
			switch req.Mode {
			case "continuous":
				return controller.ContinuousMove(ctx, vec)
			case "absolute":
				return controller.AbsoluteMove(ctx, vec)
			case "relative":
				return controller.RelativeMove(ctx, vec)
			case "goto_preset":
				return controller.GoToPreset(ctx, req.PresetToken)
			default:
				return stop(ctx)
			}
		}
	} else if cam.Protocol == "xiaomi" {
		direction, speed := "stop", 0
		if req.Mode != "stop" {
			var err error
			direction, speed, err = xiaomiMotorVector(req.Mode, req.Pan, req.Tilt, req.Zoom)
			if err != nil {
				writeError(w, 400, err.Error())
				return
			}
		}
		stop = func(ctx context.Context) error { return h.sendXiaomiMotor(ctx, cam.ID, "stop", 0) }
		move = func(ctx context.Context) error { return h.sendXiaomiMotor(ctx, cam.ID, direction, speed) }
	} else {
		if req.Mode != "continuous" && req.Mode != "stop" {
			writeError(w, 400, "GB28181 supports continuous movement and stop only")
			return
		}
		if gbServer == nil {
			writeError(w, 503, "GB28181 unavailable")
			return
		}
		parts := strings.SplitN(cam.ID, ":", 2)
		if len(parts) != 2 {
			writeError(w, 400, "invalid GB28181 channel")
			return
		}
		direction, speed, axes := "stop", 0.0, 0
		for i, axis := range []float64{req.Pan, req.Tilt, req.Zoom} {
			if axis == 0 {
				continue
			}
			axes++
			speed = math.Abs(axis)
			direction = []string{"right", "up", "zoomin"}[i]
			if axis < 0 {
				direction = []string{"left", "down", "zoomout"}[i]
			}
		}
		if axes > 1 {
			writeError(w, 400, "GB28181 supports one movement axis per command")
			return
		}
		stop = func(ctx context.Context) error { return h.sendGB28181PTZControl(ctx, parts[0], parts[1], "stop", 0) }
		move = func(ctx context.Context) error {
			if req.Mode == "stop" {
				return stop(ctx)
			}
			return h.sendGB28181PTZControl(ctx, parts[0], parts[1], direction, speed)
		}
	}
	moveErr := move(r.Context())
	if req.Mode == "continuous" {
		if moveErr == nil {
			timer := time.NewTimer(time.Duration(req.Duration * float64(time.Second)))
			var renew *time.Ticker
			var renewCh <-chan time.Time
			if cam.Protocol == "xiaomi" {
				renew = time.NewTicker(500 * time.Millisecond)
				renewCh = renew.C
			}
		wait:
			for {
				select {
				case <-timer.C:
					break wait
				case <-r.Context().Done():
					break wait
				case <-renewCh:
					if moveErr = move(r.Context()); moveErr != nil {
						break wait
					}
				}
			}
			timer.Stop()
			if renew != nil {
				renew.Stop()
			}
		}
		// Stop uses the captured device even if publication is withdrawn or the
		// caller disconnects during the pulse. Do not reauthorize a cleanup stop.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		stopErr := stop(ctx)
		cancel()
		if moveErr == nil {
			moveErr = stopErr
		}
	}
	if moveErr != nil {
		writeError(w, 502, "PTZ command or automatic stop failed")
		return
	}
	h.logSuccess(r, "home_assistant.ptz", "camera", cam.ID, fmt.Sprintf("Home Assistant PTZ %s completed", req.Mode), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}
