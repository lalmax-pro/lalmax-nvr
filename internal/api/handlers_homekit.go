package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/homekit"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
)

type homeKitEngine interface {
	SubscribeHomeKit(context.Context, string, string) (media.FrameSubscription, error)
}

// StartHomeKit runs before the API begins accepting requests.
func (h *Handler) StartHomeKit(ctx context.Context) {
	engine, ok := h.mediaEngine.(homeKitEngine)
	if !ok || h.db == nil {
		return
	}
	m, err := homekit.New(ctx, h.db, h.homeKitSnapshot, func(ctx context.Context, c homekit.Config) (media.FrameSubscription, error) {
		if !h.homeKitAllowed(c.StreamID) {
			return nil, media.ErrFramesNotSupported
		}
		return engine.SubscribeHomeKit(ctx, c.AppName, c.StreamID)
	})
	if err != nil {
		logger.Error("failed to restore HomeKit bridge, check database and encryption key")
		return
	}
	h.homeKit = m
}

func (h *Handler) StopHomeKit() {
	if h.homeKit != nil {
		h.homeKit.Close()
	}
}

func (h *Handler) homeKitAllowed(id string) bool {
	if id == "" || media.IsSubStreamID(id) || h.isInternalMediaStream != nil && h.isInternalMediaStream(id) {
		return false
	}
	return h.config == nil || len(h.config.Auth.PlaybackTokens) == 0 || h.config.Auth.PlaybackTokens[id] != ""
}

func (h *Handler) homeKitSnapshot(ctx context.Context, c homekit.Config, size snapshot.Size) ([]byte, error) {
	if !h.homeKitAllowed(c.StreamID) {
		return nil, errSnapshotUnavailable
	}
	if c.AppName == "live" {
		if id := h.cameraIDForStream(ctx, c.StreamID); id != "" {
			if cam := h.getSnapshotCameraConfig(id); cam != nil && config.IngestStreamID(*cam) == c.StreamID {
				source := cam.SnapshotSource
				if source == "" {
					source = "auto"
				}
				data, _, err := h.cameraPreview(ctx, *cam, source, size)
				return data, err
			}
		}
	}
	if data, err := h.keyframePreview(ctx, c.AppName, c.StreamID, size); err == nil {
		return data, nil
	}
	return h.streamPreview(ctx, c.AppName, c.StreamID, "", size)
}

type homeKitSettings struct {
	Supported bool `json:"supported"`
	homekit.State
}

func (h *Handler) handleHomeKitList(w http.ResponseWriter, r *http.Request) {
	h.writeHomeKitSettings(w, nil)
}

func (h *Handler) writeHomeKitSettings(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		writeHomeKitError(w, err)
		return
	}
	state := homekit.State{Accessories: []homekit.Status{}, Controllers: []homekit.Controller{}}
	if h.homeKit != nil {
		state = h.homeKit.Status()
	}
	writeJSON(w, http.StatusOK, homeKitSettings{Supported: h.homeKit != nil, State: state})
}

func (h *Handler) handleHomeKitBridge(w http.ResponseWriter, r *http.Request) {
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if decodeSettingsObject(w, r, &body) != nil || body.Enabled == nil {
		writeError(w, 400, "expected HomeKit enabled flag")
		return
	}
	h.writeHomeKitSettings(w, h.homeKit.SetEnabled(r.Context(), *body.Enabled))
}

func (h *Handler) handleHomeKitSave(w http.ResponseWriter, r *http.Request) {
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	var c homekit.Config
	if decodeSettingsObject(w, r, &c) != nil {
		writeError(w, 400, "invalid HomeKit settings")
		return
	}
	c.StreamID = strings.TrimSpace(c.StreamID)
	c.AppName = strings.TrimSpace(c.AppName)
	if c.AppName == "" {
		c.AppName = "live"
	}
	// A previously published stream can always be disabled while offline.
	if c.ID == "" || c.Enabled {
		if !h.homeKitAllowed(c.StreamID) {
			writeError(w, 400, "stream unavailable for HomeKit")
			return
		}
		info, ok, err := h.streamSummaryForID(r.Context(), c.StreamID)
		if err != nil {
			writeError(w, 503, "stream lookup failed")
			return
		}
		if info.AppName == "" {
			info.AppName = "live"
		}
		if !ok || info.StreamID != c.StreamID || info.AppName != c.AppName {
			writeError(w, 400, "unknown HomeKit stream")
			return
		}
		switch strings.ToLower(info.VideoCodec) {
		case "", "-", "unknown", "h264", "h.264", "avc", "avc1":
		default:
			writeError(w, 400, "HomeKit requires H.264 video")
			return
		}
		if c.Audio {
			switch strings.ToLower(info.AudioCodec) {
			case "", "-", "unknown", "opus":
			default:
				writeError(w, 400, "HomeKit audio requires Opus")
				return
			}
		}
	}
	h.writeHomeKitSettings(w, h.homeKit.Save(r.Context(), c))
}

func (h *Handler) handleHomeKitSetup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	var setup homekit.Setup
	var err error
	if r.Method == http.MethodPost {
		setup, err = h.homeKit.OpenPairing()
	} else {
		setup, err = h.homeKit.Setup()
	}
	if err != nil {
		writeHomeKitError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, setup)
}

func (h *Handler) handleHomeKitClosePairing(w http.ResponseWriter, r *http.Request) {
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	h.homeKit.ClosePairing()
	h.writeHomeKitSettings(w, nil)
}

func (h *Handler) handleHomeKitRevoke(w http.ResponseWriter, r *http.Request) {
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	err := h.homeKit.Revoke(r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("reset") == "true")
	h.writeHomeKitSettings(w, err)
}

func (h *Handler) handleHomeKitAudit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": h.homeKit.Events()})
}

func (h *Handler) handleHomeKitPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	data, err := h.homeKit.Preview(r.Context(), chi.URLParam(r, "id"))
	switch {
	case errors.Is(err, homekit.ErrMissing), errors.Is(err, homekit.ErrConflict):
		writeHomeKitError(w, err)
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "HomeKit snapshot unavailable")
	default:
		serveSnapshotBytes(w, data, "no-store")
	}
}

func (h *Handler) handleHomeKitReset(w http.ResponseWriter, r *http.Request) {
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	h.writeHomeKitSettings(w, h.homeKit.Reset(r.Context()))
}

func (h *Handler) handleHomeKitDelete(w http.ResponseWriter, r *http.Request) {
	if h.homeKit == nil {
		writeError(w, 503, "HomeKit unavailable")
		return
	}
	h.writeHomeKitSettings(w, h.homeKit.Delete(r.Context(), chi.URLParam(r, "id")))
}

func writeHomeKitError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, homekit.ErrLocked):
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, homekit.ErrConflict):
		writeError(w, 409, err.Error())
	case errors.Is(err, homekit.ErrInvalid):
		writeError(w, 400, err.Error())
	case errors.Is(err, homekit.ErrMissing):
		writeError(w, 404, err.Error())
	default:
		writeError(w, 500, "HomeKit operation failed")
	}
}
