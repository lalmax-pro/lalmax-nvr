package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

var upgradeOrigins = http.NewCrossOriginProtection()

func (h *Handler) SetUpgradeManager(manager *upgrade.Manager) {
	h.upgrade = manager
}

func (h *Handler) upgradeRoutes(r chi.Router) {
	r.Use(middleware.RequireOperatePermission(), h.guardUpgrade)
	r.Get("/", h.upgradeStatus)
	r.Get("/check", h.upgradeCheck)
	r.Post("/download", h.upgradeDownload)
	r.Post("/upload", h.upgradeUpload)
	r.Post("/tasks/{id}/cancel", h.upgradeCancel)
	r.Post("/preflight", h.upgradePreflight)
	r.Post("/install", h.upgradeInstall)
	r.Get("/install/tasks/{id}", h.upgradeInstallTask)
	r.Post("/install/tasks/{id}/cancel", h.upgradeCancelInstall)
}

func (h *Handler) guardUpgrade(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, _, ok := r.BasicAuth(); !ok || r.URL.Query().Has("token") {
			writeError(w, http.StatusUnauthorized, "upgrade requires HTTP Basic authentication")
			return
		}
		if h.config == nil || (h.config.Auth.PasswordHash == "" && h.config.Auth.Password == "") {
			writeError(w, http.StatusForbidden, "complete NVR setup before using the upgrade API")
			return
		}
		if r.Method != http.MethodGet {
			if r.Header.Get("X-NVR-Upgrade") != "1" || upgradeOrigins.Check(r) != nil {
				writeError(w, http.StatusForbidden, "invalid upgrade request origin")
				return
			}
		}
		if h.upgrade == nil {
			writeError(w, http.StatusServiceUnavailable, "upgrade capability is unavailable")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) upgradeStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.upgrade.Status(r.Context()))
}

func (h *Handler) upgradeCheck(w http.ResponseWriter, r *http.Request) {
	channel := r.URL.Query().Get("channel")
	if channel == "" {
		channel = "stable"
	}
	offer, err := h.upgrade.Check(r.Context(), channel, r.URL.Query().Get("version"))
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"release": offer})
}

func (h *Handler) upgradeDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tag     string `json:"tag"`
		Channel string `json:"channel"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid update download request")
		return
	}
	task, err := h.upgrade.Download(middleware.ContextUser(r).Username, req.Channel, req.Tag)
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	h.logOperation(r, "upgrade.download", "upgrade", task.ID, "accepted", "update download accepted", task)
	writeJSON(w, http.StatusAccepted, task)
}

func (h *Handler) upgradeUpload(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/octet-stream" {
		writeError(w, http.StatusUnsupportedMediaType, "expected an application/octet-stream update bundle")
		return
	}
	if r.ContentLength > upgrade.MaxBundleSize {
		writeError(w, http.StatusRequestEntityTooLarge, "update bundle exceeds size limit")
		return
	}
	ctl := http.NewResponseController(w)
	if err := ctl.SetReadDeadline(time.Now().Add(4 * time.Minute)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		writeError(w, http.StatusServiceUnavailable, "could not set an upload deadline")
		return
	}
	defer ctl.SetReadDeadline(time.Time{})
	task, err := h.upgrade.Import(r.Context(), middleware.ContextUser(r).Username,
		http.MaxBytesReader(w, r.Body, upgrade.MaxBundleSize))
	if task.ID != "" {
		h.logOperation(r, "upgrade.upload", "upgrade", task.ID, task.State, "update upload finished", task)
	}
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, task)
}

func (h *Handler) upgradeCancel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.upgrade.Cancel(id); err != nil {
		writeUpgradeError(w, err)
		return
	}
	h.logOperation(r, "upgrade.cancel", "upgrade", id, "accepted", "update cancellation accepted", nil)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) upgradePreflight(w http.ResponseWriter, r *http.Request) {
	var ref upgrade.PackageRef
	if !decodeInstallRequest(w, r, &ref) {
		return
	}
	report, err := h.upgrade.Preflight(r.Context(), ref)
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *Handler) upgradeInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		upgrade.PackageRef
		Confirmed bool `json:"confirmed"`
	}
	if !decodeInstallRequest(w, r, &req) {
		return
	}
	if !req.Confirmed {
		writeError(w, http.StatusBadRequest, "confirm installation and the recording interruption")
		return
	}
	task, err := h.upgrade.Install(r.Context(), req.PackageRef, middleware.ContextUser(r).Username)
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	h.logOperation(r, "upgrade.install", "upgrade", task.ID, "accepted", "update installation accepted", task)
	writeJSON(w, http.StatusAccepted, task)
}

func (h *Handler) upgradeInstallTask(w http.ResponseWriter, r *http.Request) {
	task, err := h.upgrade.InstallTask(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (h *Handler) upgradeCancelInstall(w http.ResponseWriter, r *http.Request) {
	task, err := h.upgrade.CancelInstall(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	h.logOperation(r, "upgrade.install.cancel", "upgrade", task.ID, "accepted", "installation cancellation accepted", task)
	writeJSON(w, http.StatusOK, task)
}

func decodeInstallRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid update installation request")
		return false
	}
	return true
}

func writeUpgradeError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	var installerError *upgrade.InstallerError
	switch {
	case errors.As(err, &installerError):
		code = installerError.Status
		if code == http.StatusNotFound {
			writeJSON(w, code, map[string]string{"error": err.Error(), "code": "UPGRADE_TASK_NOT_FOUND"})
			return
		}
	case errors.Is(err, upgrade.ErrNoInstaller):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": err.Error(), "code": "UPDATER_UNAVAILABLE",
		})
		return
	case errors.Is(err, upgrade.ErrNoStage), errors.Is(err, upgrade.ErrNoSource):
		code = http.StatusServiceUnavailable
	case errors.Is(err, upgrade.ErrBusy):
		code = http.StatusConflict
	case errors.Is(err, upgrade.ErrNoTask):
		code = http.StatusNotFound
	}
	writeError(w, code, err.Error())
}
