package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
)

func (h *Handler) handleGetGB28181Settings(w http.ResponseWriter, r *http.Request) {
	h.localVideos.authMu.Lock()
	if h.config == nil {
		h.localVideos.authMu.Unlock()
		writeError(w, http.StatusInternalServerError, "config not available")
		return
	}

	gb := h.config.GB28181.Clone()
	h.localVideos.authMu.Unlock()
	enabled := gb.Enabled != nil && *gb.Enabled

	// Use default values if empty
	id := gb.ID
	if id == "" {
		id = "34020000002000000001"
	}
	password := gb.Password
	if password == "" {
		password = "12345678"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                enabled,
		"host":                   gb.Host,
		"port":                   gb.Port,
		"id":                     id,
		"password":               password,
		"media_ip":               gb.MediaIP,
		"media_port":             gb.MediaPort,
		"standard_version":       gb.StandardVersion,
		"whep_on_demand_enabled": gb.WHEPOnDemandEnabled,
	})
}

func (h *Handler) handleUpdateGB28181Settings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled             *bool   `json:"enabled"`
		Host                *string `json:"host"`
		Port                *int    `json:"port"`
		ID                  *string `json:"id"`
		Password            *string `json:"password"`
		MediaIP             *string `json:"media_ip"`
		MediaPort           *int    `json:"media_port"`
		StandardVersion     *string `json:"standard_version"`
		WHEPOnDemandEnabled *bool   `json:"whep_on_demand_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	h.gbSettingsMu.Lock()
	defer h.gbSettingsMu.Unlock()
	h.localVideos.authMu.Lock()
	cfg := h.config
	if cfg == nil {
		h.localVideos.authMu.Unlock()
		writeError(w, http.StatusInternalServerError, "config not available")
		return
	}
	old := cfg.GB28181.Clone()
	watcher := h.configWatcher
	h.localVideos.authMu.Unlock()
	next := old.Clone()
	if body.Enabled != nil {
		next.Enabled = body.Enabled
	}
	if body.Host != nil {
		next.Host = *body.Host
	}
	if body.Port != nil {
		next.Port = *body.Port
	}
	if body.ID != nil {
		next.ID = *body.ID
	}
	if body.Password != nil {
		next.Password = *body.Password
	}
	if body.MediaIP != nil {
		next.MediaIP = *body.MediaIP
	}
	if body.MediaPort != nil {
		next.MediaPort = *body.MediaPort
	}
	if body.StandardVersion != nil {
		next.StandardVersion = *body.StandardVersion
	}
	if body.WHEPOnDemandEnabled != nil {
		next.WHEPOnDemandEnabled = *body.WHEPOnDemandEnabled
	}

	if watcher != nil && watcher.CheckExternalChange() {
		writeError(w, http.StatusConflict, "config file was modified externally; please reload before saving")
		return
	}
	apply := !reflect.DeepEqual(old, next) && h.gb28181Restarter != nil
	if apply {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		err := h.gb28181Restarter.RestartGB28181(ctx, &next)
		cancel()
		if err != nil {
			logger.Warn("GB28181 apply failed", "error", err)
			writeError(w, http.StatusInternalServerError, "GB28181 restart failed")
			return
		}
	}

	h.localVideos.authMu.Lock()
	restore := old
	var err error
	if cfg != h.config {
		err = config.ErrConfigModified
		if h.config != nil {
			restore = h.config.GB28181.Clone()
		}
	} else {
		cfg.GB28181 = next.Clone()
		err = h.persistConfigLocked()
		if err != nil {
			cfg.GB28181 = old
		}
	}
	h.localVideos.authMu.Unlock()

	if err != nil {
		if apply {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			restoreErr := h.gb28181Restarter.RestartGB28181(ctx, &restore)
			cancel()
			if restoreErr != nil {
				logger.Error("GB28181 settings rollback failed", "error", restoreErr)
				writeError(w, http.StatusInternalServerError, "GB28181 settings were not saved and runtime restore failed")
				return
			}
		}
		if errors.Is(err, config.ErrConfigModified) {
			writeError(w, http.StatusConflict, "config file was modified externally; please reload before saving")
		} else {
			logger.Warn("failed to save GB28181 config", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to save config")
		}
		return
	}

	h.logOperation(r, "config.update", "config", "gb28181", "success", "GB28181 settings updated", nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
