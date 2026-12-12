package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// --- Recording endpoints ---

func (h *Handler) handleListRecordings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filter := model.RecordingFilter{
		CameraID: r.URL.Query().Get("camera_id"),
		StreamID: r.URL.Query().Get("stream_id"),
		Format:   model.Format(r.URL.Query().Get("format")),
	}

	if v := r.URL.Query().Get("merged"); v != "" {
		merged := v == "true" || v == "1"
		filter.Merged = &merged
	}

	if v := r.URL.Query().Get("archived"); v != "" {
		archived := v == "true" || v == "1"
		filter.Archived = &archived
	}

	if v := r.URL.Query().Get("start"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			filter.StartTime = t
		}
	}

	if v := r.URL.Query().Get("end"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			filter.EndTime = t
		}
	}

	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			filter.Limit = n
		}
	}

	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			filter.Offset = n
		}
	}

	// Sorting
	filter.SortBy = r.URL.Query().Get("sort_by")
	filter.SortOrder = r.URL.Query().Get("order")

	filter.Search = r.URL.Query().Get("search")

	recordings, err := h.db.ListRecordings(ctx, filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list recordings")
		return
	}

	if recordings == nil {
		recordings = []model.Recording{}
	}

	total, err := h.db.CountRecordingsWithFilter(ctx, filter)
	if err != nil {
		total = 0 // non-fatal
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"recordings": recordings,
		"total":      total,
	})
}

// recordingSource is a camera, recording plan, or orphan stream that the
// recordings page can select. ID is the camera_id used to list files.
type recordingSource struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // camera | plan | stream
	StreamID string `json:"stream_id,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	Enabled  bool   `json:"enabled"`
	Status   string `json:"status,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}

func (h *Handler) handleListRecordingSources(w http.ResponseWriter, r *http.Request) {
	if h.db == nil {
		writeJSON(w, http.StatusOK, map[string]any{"sources": []recordingSource{}})
		return
	}
	ctx := r.Context()
	seen := map[string]bool{}
	var sources []recordingSource

	add := func(src recordingSource) {
		id := strings.TrimSpace(src.ID)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if src.StreamID != "" {
			seen[src.StreamID] = true
		}
		sources = append(sources, src)
	}

	includeArchived := r.URL.Query().Get("include_archived") == "true"
	cameras, err := h.db.ListCameras(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list cameras")
		return
	}
	if includeArchived {
		archived, err := h.db.ListArchivedCameras(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list archived cameras")
			return
		}
		cameras = append(cameras, archived...)
	}
	streamByCamera := map[string]string{}
	if bindings, err := h.db.ListStreamBindings(ctx); err != nil {
		logger.Warn("failed to list stream bindings for recording sources", "error", err)
	} else {
		for _, b := range bindings {
			streamByCamera[b.CameraID] = b.StreamID
		}
	}
	for _, cam := range cameras {
		streamID := cam.StreamID
		if streamID == "" {
			streamID = streamByCamera[cam.ID]
		}
		add(recordingSource{
			ID:       cam.ID,
			Name:     cam.Name,
			Kind:     "camera",
			StreamID: streamID,
			Archived: cam.Archived,
			Enabled:  cam.Enabled,
			Status:   string(cam.Status),
			Protocol: cam.Protocol,
		})
	}

	plans, err := h.db.ListRecordingPlans(ctx)
	if err != nil {
		logger.Warn("failed to list recording plans for sources", "error", err)
	} else {
		for _, plan := range plans {
			name := strings.TrimSpace(plan.Name)
			if name == "" {
				name = plan.StreamID
			}
			add(recordingSource{
				ID:       plan.StreamID,
				Name:     name,
				Kind:     "plan",
				StreamID: plan.StreamID,
				Enabled:  plan.Enabled,
				Protocol: "hls",
			})
		}
	}

	owners, err := h.db.ListDistinctRecordingOwners(ctx)
	if err != nil {
		logger.Warn("failed to list recording owners", "error", err)
	} else {
		for _, id := range owners {
			add(recordingSource{
				ID:       id,
				Name:     id,
				Kind:     "stream",
				StreamID: id,
				Enabled:  true,
				Protocol: "hls",
			})
		}
	}

	if sources == nil {
		sources = []recordingSource{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": sources})
}

func (h *Handler) handleGetRecording(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	rec, err := h.db.GetRecording(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get recording")
		return
	}
	if rec == nil {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	// Preserve the established recording JSON shape. Add provenance only
	// for explicitly derived media; original recording responses are unchanged.
	if rec.StreamID != "" {
		if provenance, ok := h.db.(interface {
			GetDerivedRecordingSource(context.Context, string) (storage.DerivedRecordingSource, error)
		}); ok {
			if origin, err := provenance.GetDerivedRecordingSource(r.Context(), rec.StreamID); err == nil {
				writeJSON(w, http.StatusOK, struct {
					*model.Recording
					Transcoding *storage.DerivedRecordingSource `json:"transcoding,omitempty"`
				}{Recording: rec, Transcoding: &origin})
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, rec)
}

func (h *Handler) handleDeleteRecording(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	ctx := r.Context()

	rec, err := h.db.GetRecording(ctx, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get recording")
		return
	}
	if rec == nil {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if rec.Locked {
		writeError(w, http.StatusConflict, "recording is locked")
		return
	}

	// Delete from DB first (authoritative source)
	if err := h.db.DeleteRecording(ctx, id); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete recording")
		return
	}

	// Then delete file (non-fatal if fails)
	if rec.FilePath != "" {
		if err := h.store.DeleteFile(rec.FilePath); err != nil {
			logger.Warn("failed to delete file", "file_path", rec.FilePath, "error", err)
		}
	}

	h.logSuccess(r, "recording.delete", "recording", id, "recording deleted", map[string]any{"camera_id": rec.CameraID})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) handleBatchDeleteRecordings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(body.IDs) == 0 {
		writeError(w, http.StatusBadRequest, "ids must not be empty")
		return
	}
	if len(body.IDs) > 100 {
		writeError(w, http.StatusBadRequest, "ids must not exceed 100")
		return
	}
	// Fetch file paths before batch delete
	filePaths := map[string]string{}
	skipLocked := []string{}
	unlockedIDs := make([]string, 0, len(body.IDs))
	for _, id := range body.IDs {
		rec, err := h.db.GetRecording(ctx, id)
		if err == nil && rec != nil {
			if rec.Locked {
				skipLocked = append(skipLocked, id)
				continue
			}
			unlockedIDs = append(unlockedIDs, id)
			if rec.FilePath != "" {
				filePaths[id] = rec.FilePath
			}
		} else {
			unlockedIDs = append(unlockedIDs, id)
		}
	}
	body.IDs = unlockedIDs
	if len(body.IDs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"deleted": []string{}, "failed": skipLocked, "locked": skipLocked})
		return
	}

	// Delete DB records (transaction)
	deleted, err := h.db.DeleteRecordingsBatch(ctx, body.IDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete recordings")
		return
	}

	// Attempt file deletion for successfully deleted records (non-fatal)
	failed := []string{}
	deletedSet := make(map[string]bool, len(deleted))
	for _, id := range deleted {
		deletedSet[id] = true
		if fp, ok := filePaths[id]; ok {
			if err := h.store.DeleteFile(fp); err != nil {
				logger.Warn("batch delete: failed to delete file", "file_path", fp, "error", err)
			}
		}
	}
	for _, id := range body.IDs {
		if !deletedSet[id] {
			failed = append(failed, id)
		}
	}

	result := map[string]any{"deleted": deleted, "failed": failed, "locked": skipLocked}
	h.logSuccess(r, "recording.batch_delete", "recording", "", "recordings batch deleted", map[string]any{"count": len(deleted)})
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) handleDownloadRecording(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	rec, err := h.db.GetRecording(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get recording")
		return
	}
	if rec == nil {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}

	if rec.FilePath == "" {
		writeError(w, http.StatusNotFound, "file not available")
		return
	}

	// Validate that the recording file path is within the storage root to prevent
	// path traversal. This ensures rec.FilePath (which may come from external
	// sources like WebDAV uploads) is confined to the storage directory.
	validPath, err := storage.ValidatePath(h.store.RootDir(), rec.FilePath)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, &model.PathTraversalError{Path: rec.FilePath})
		return
	}

	// Check for frame parameter (MJPEG frame download)
	frameStr := r.URL.Query().Get("frame")
	if frameStr != "" && rec.Format == model.FormatMJPEG {
		frameIndex, err := strconv.Atoi(frameStr)
		if err == nil {
			entries, err := os.ReadDir(validPath)
			if err == nil {
				jpgFiles := []os.DirEntry{}
				for _, e := range entries {
					if !e.IsDir() && isImageFile(e.Name()) {
						jpgFiles = append(jpgFiles, e)
					}
				}
				sort.Slice(jpgFiles, func(i, j int) bool { return jpgFiles[i].Name() < jpgFiles[j].Name() })
				if frameIndex >= 0 && frameIndex < len(jpgFiles) {
					framePath := filepath.Join(validPath, jpgFiles[frameIndex].Name())
					http.ServeFile(w, r, framePath)
					return
				}
			}
		}
		http.Error(w, "frame not found", http.StatusNotFound)
		return
	}

	filePath := validPath
	info, err := os.Stat(filePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	if info.IsDir() {
		entries, err := os.ReadDir(filePath)
		if err != nil || len(entries) == 0 {
			writeError(w, http.StatusNotFound, "no files in recording directory")
			return
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasSuffix(name, ".jpg") || strings.HasSuffix(name, ".jpeg") || strings.HasSuffix(name, ".mp4") {
				filePath = filepath.Join(filePath, name)
				break
			}
		}
	}

	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".mp4":
		w.Header().Set("Content-Type", "video/mp4")
	case ".jpg", ".jpeg":
		w.Header().Set("Content-Type", "image/jpeg")
	}
	disposition := "attachment"
	if r.URL.Query().Get("inline") == "1" {
		disposition = "inline"
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=\"%s\"", disposition, filepath.Base(filePath)))
	http.ServeFile(w, r, filePath)
}

func (h *Handler) handleLockRecording(w http.ResponseWriter, r *http.Request) {
	h.setRecordingLocked(w, r, true)
}

func (h *Handler) handleUnlockRecording(w http.ResponseWriter, r *http.Request) {
	h.setRecordingLocked(w, r, false)
}

func (h *Handler) setRecordingLocked(w http.ResponseWriter, r *http.Request, locked bool) {
	id := chi.URLParam(r, "id")
	rec, err := h.db.GetRecording(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get recording")
		return
	}
	if rec == nil {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if err := h.db.SetRecordingLocked(r.Context(), id, locked); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update lock")
		return
	}
	action := "recording.unlock"
	status := "unlocked"
	if locked {
		action = "recording.lock"
		status = "locked"
	}
	h.logSuccess(r, action, "recording", id, "recording "+status, map[string]any{"camera_id": rec.CameraID})
	writeJSON(w, http.StatusOK, map[string]any{"status": status, "id": id, "locked": locked})
}

func (h *Handler) handleListFrames(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	rec, err := h.db.GetRecording(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get recording")
		return
	}
	if rec == nil {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}

	if rec.Format != "mjpeg" {
		writeError(w, http.StatusBadRequest, "not a JPEG recording")
		return
	}

	filePath := rec.FilePath
	info, err := os.Stat(filePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "recording files not found")
		return
	}
	if !info.IsDir() {
		writeError(w, http.StatusNotFound, "recording is not a directory")
		return
	}

	entries, err := os.ReadDir(filePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read recording directory")
		return
	}

	type FrameInfo struct {
		Index    int    `json:"index"`
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
	}

	var frames []FrameInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".jpg") && !strings.HasSuffix(strings.ToLower(name), ".jpeg") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		frames = append(frames, FrameInfo{
			Filename: name,
			Size:     fi.Size(),
		})
	}

	// Sort by filename (natural order - timestamp-based names sort correctly)
	sort.Slice(frames, func(i, j int) bool {
		return frames[i].Filename < frames[j].Filename
	})

	// Assign sequential indices
	for i := range frames {
		frames[i].Index = i
	}

	if frames == nil {
		frames = []FrameInfo{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"frames": frames,
	})
}
