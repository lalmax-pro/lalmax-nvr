package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
)

const snapshotCacheTTL = 10 * time.Second

// handleGetSnapshot returns the latest snapshot for a camera.
func (h *Handler) handleGetSnapshot(w http.ResponseWriter, r *http.Request) {
	cameraID := chi.URLParam(r, "camera_id")
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "camera_id is required")
		return
	}
	h.serveCameraSnapshot(w, r, cameraID)
}

func (h *Handler) serveCameraSnapshot(w http.ResponseWriter, r *http.Request, cameraID string) {
	cam := h.getSnapshotCameraConfig(cameraID)
	if cam == nil {
		writeError(w, 404, "camera not found")
		return
	}
	source, size, err := snapshotOptions(r, cam.SnapshotSource)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	legacy := source == "" && size == (snapshot.Size{})
	if legacy && h.snapshotMgr != nil {
		if path := h.snapshotMgr.GetSnapshotPath(cameraID); path != "" {
			w.Header().Set("X-Snapshot-Source", "periodic")
			http.ServeFile(w, r, path)
			return
		}
	}
	data, used, err := h.cameraPreview(r.Context(), *cam, source, size)
	if err == nil {
		w.Header().Set("X-Snapshot-Source", used)
		if used == "cache" {
			serveSnapshotBytes(w, data, "max-age=5")
		} else if legacy && (used == "url" || used == "onvif") {
			h.setCachedSnapshot(cameraID, data)
			serveSnapshotBytes(w, data, "max-age=5")
		} else {
			serveSnapshotBytes(w, data, "no-store")
		}
		return
	}
	// Dashboard clients treat a 404 as permanent lack of snapshot support.
	if !legacy {
		writeError(w, http.StatusServiceUnavailable, "snapshot source unavailable")
		return
	}
	if data, ok := h.getCachedSnapshot(cameraID, 0); ok {
		w.Header().Set("X-Cache", "stale")
		serveSnapshotBytes(w, data, "no-cache")
		return
	}
	writeError(w, 404, "snapshot not found")
}

func (h *Handler) getSnapshotCameraConfig(cameraID string) *config.CameraConfig {
	if h.camMgr != nil {
		return h.camMgr.GetCameraConfig(cameraID)
	}
	if h.config == nil {
		return nil
	}
	for i := range h.config.Cameras {
		if h.config.Cameras[i].ID == cameraID {
			return &h.config.Cameras[i]
		}
	}
	return nil
}

func (h *Handler) getCachedSnapshot(cameraID string, ttl time.Duration) ([]byte, bool) {
	h.snapshotMu.RLock()
	cached, ok := h.snapshots[cameraID]
	h.snapshotMu.RUnlock()
	if !ok || cached == nil || len(cached.data) == 0 {
		return nil, false
	}
	if ttl > 0 && time.Since(cached.timestamp) > ttl {
		return nil, false
	}
	return cached.data, true
}

func (h *Handler) setCachedSnapshot(cameraID string, data []byte) {
	if len(data) == 0 {
		return
	}
	h.snapshotMu.Lock()
	h.snapshots[cameraID] = &snapshotCache{data: data, timestamp: time.Now()}
	h.snapshotMu.Unlock()
}

func serveSnapshotBytes(w http.ResponseWriter, data []byte, cacheControl string) {
	w.Header().Set("Content-Type", "image/jpeg")
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	_, _ = w.Write(data)
}

func fetchRemoteSnapshot(ctx context.Context, rawURL, username, password string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if username != "" {
		req.SetBasicAuth(username, password)
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (10<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > 10<<20 {
		return nil, fmt.Errorf("invalid snapshot length")
	}
	return data, nil
}

func (h *Handler) fetchONVIFSnapshot(ctx context.Context, cameraID string, cam *config.CameraConfig) ([]byte, error) {
	client, err := h.camMgr.GetONVIFClient(ctx, cameraID)
	if err != nil {
		return nil, err
	}
	profiles, err := client.GetProfiles(ctx)
	if err != nil {
		return nil, err
	}
	tokens := camera.OrderedSnapshotTokens(cam.ProfileToken, profiles)
	var lastErr error
	for _, token := range tokens {
		provider := client.NewSnapshotProvider(token)
		if provider == nil {
			continue
		}
		uri, err := provider.GetSnapshotUri(ctx)
		if err != nil || strings.TrimSpace(uri) == "" {
			if err != nil {
				lastErr = err
			}
			logger.Debug("onvif snapshot uri unavailable", "camera_id", cameraID, "profile_token", token, "error", err)
			continue
		}
		data, err := fetchRemoteSnapshot(ctx, uri, cam.Username, cam.Password)
		if err == nil {
			return data, nil
		}
		lastErr = err
		logger.Debug("onvif snapshot fetch failed", "camera_id", cameraID, "profile_token", token, "error", err)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("snapshot not available")
	}
	return nil, lastErr
}

func (h *Handler) resolveSnapshotFFmpegPath() (string, error) {
	if h.config == nil || h.config.Transcoding.FFmpegPath == "" {
		if path := os.Getenv("NVR_SNAPSHOT_FFMPEG"); filepath.IsAbs(path) {
			if tool, err := exec.LookPath(path); err == nil {
				return tool, nil
			}
		}
	}
	return h.resolveFFmpegPath()
}

// Audio conversion must never use the snapshot-only build.
func (h *Handler) resolveFFmpegPath() (string, error) {
	name := "ffmpeg"
	if h.config != nil && h.config.Transcoding.FFmpegPath != "" {
		name = h.config.Transcoding.FFmpegPath
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("ffmpeg not available for stream snapshot fallback")
}

// handleGetLatestSnapshot returns the latest snapshot file path.
func (h *Handler) handleGetLatestSnapshot(w http.ResponseWriter, r *http.Request) {
	cameraID := chi.URLParam(r, "camera_id")
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "camera_id is required")
		return
	}

	if h.snapshotMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "snapshot manager not available")
		return
	}

	path := h.snapshotMgr.GetSnapshotPath(cameraID)
	if path == "" {
		writeError(w, http.StatusNotFound, "snapshot not found")
		return
	}

	// Check if file exists
	if _, err := os.Stat(path); os.IsNotExist(err) {
		writeError(w, http.StatusNotFound, "snapshot file not found")
		return
	}

	// Return file info
	info, _ := os.Stat(path)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"camera_id": cameraID,
		"path":      path,
		"size":      info.Size(),
		"mod_time":  info.ModTime(),
		"url":       h.snapshotMgr.GetSnapshotURL(cameraID),
	})
}

// handleTakeSnapshot takes an immediate snapshot from a camera.
func (h *Handler) handleTakeSnapshot(w http.ResponseWriter, r *http.Request) {
	cameraID := chi.URLParam(r, "camera_id")
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "camera_id is required")
		return
	}

	cam := h.getSnapshotCameraConfig(cameraID)
	q := r.URL.Query()
	if q.Has("source") || q.Has("width") || q.Has("height") || cam != nil && cam.SnapshotSource != "" {
		h.serveCameraSnapshot(w, r, cameraID)
		return
	}
	if h.snapshotMgr == nil {
		writeError(w, 503, "snapshot manager not available")
		return
	}
	if h.camMgr == nil {
		writeError(w, 503, "camera manager not available")
		return
	}
	if cam == nil {
		writeError(w, 404, "camera not found")
		return
	}
	// Preserve the original ONVIF URI response for legacy callers.
	if cam.ONVIFEndpoint != "" {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/api/cameras/" + cameraID + "/snapshot/uri"
		h.handleSnapshotGetUri(w, r2)
		return
	}
	data, err := h.devicePreview(r.Context(), *cam, "url", snapshot.Size{}, 0)
	if err != nil {
		writeError(w, 404, "unable to take snapshot")
		return
	}
	h.logSuccess(r, "snapshot.take", "camera", cameraID, "snapshot taken", nil)
	serveSnapshotBytes(w, data, "no-cache")
}

// GetSnapshotDir returns the snapshot directory path.
func GetSnapshotDir(rootDir string) string {
	return filepath.Join(rootDir, "snapshots")
}
