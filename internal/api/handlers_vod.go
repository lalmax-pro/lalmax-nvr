package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/vod"
)

var vodFragmentRE = regexp.MustCompile(`^f(\d+)-(\d+)\.m4s$`)

func writeVODUnsupportedAudio(w http.ResponseWriter, recID string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
		"error":        vod.ErrUnsupportedAudio.Error(),
		"code":         "vod_unsupported_audio",
		"download_url": "/api/recordings/" + url.PathEscape(recID) + "/download",
	})
}

// encodedVODSource resolves the configured encoder and restricts the input to
// recorded media under the storage root before FFmpeg opens it.
func (h *Handler) encodedVODSource(info *merge.SegmentInfo, path string) (string, string, error) {
	if !info.G711 && !info.G726 {
		return "", "", vod.ErrUnsupportedAudio
	}
	ffmpeg, err := h.resolveSnapshotFFmpegPath()
	if err != nil {
		return "", "", err
	}
	path, err = storage.ValidatePath(h.store.RootDir(), path)
	return ffmpeg, path, err
}

func (h *Handler) vodAudioAvailable(info *merge.SegmentInfo, path string) bool {
	if !info.UnsupportedAudio {
		return true
	}
	_, _, err := h.encodedVODSource(info, path)
	return err == nil
}

func vodArchive(r *http.Request) bool {
	v := r.URL.Query().Get("archived")
	return v == "true" || v == "1"
}

func (h *Handler) handleRecordingsTimeline(w http.ResponseWriter, r *http.Request) {
	cameraID := r.URL.Query().Get("camera_id")
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "camera_id is required")
		return
	}
	start, end, ok := parseStartEnd(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "start and end must be RFC3339 timestamps")
		return
	}
	var entries []storage.TimelineEntry
	var err error
	if id := r.URL.Query().Get("stream_id"); id != "" || vodArchive(r) {
		entries, err = h.db.ListRecordingTimelineForStream(r.Context(), cameraID, id, vodArchive(r), start, end, 10000)
	} else {
		entries, err = h.db.ListRecordingTimeline(r.Context(), cameraID, start, end, 10000)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list timeline")
		return
	}
	if entries == nil {
		entries = []storage.TimelineEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"camera_id": cameraID,
		"entries":   entries,
	})
}

func (h *Handler) handleVODPlaylist(w http.ResponseWriter, r *http.Request) {
	cameraID := getCameraID(r)
	start, end, ok := parseStartEnd(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "start and end must be RFC3339 timestamps")
		return
	}
	archived := vodArchive(r)
	recs, err := h.db.ListRecordings(r.Context(), model.RecordingFilter{
		CameraID:  cameraID,
		StreamID:  r.URL.Query().Get("stream_id"),
		Archived:  &archived,
		Overlap:   true,
		StartTime: start,
		EndTime:   end,
		SortBy:    "started_at",
		SortOrder: "asc",
		Limit:     10000,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list recordings")
		return
	}

	var items []vod.PlaylistItem
	for i := range recs {
		rec := recs[i]
		if !vod.IsVODFormat(rec.Format) {
			continue
		}
		info, err := merge.ParseSegment(rec.FilePath)
		if err != nil || info == nil || len(info.Samples) == 0 {
			continue
		}
		if !h.vodAudioAvailable(info, rec.FilePath) {
			writeVODUnsupportedAudio(w, rec.ID)
			return
		}
		info.FilePath = rec.FilePath
		frags := vod.SplitFragments(info)
		if len(frags) == 0 {
			continue
		}
		items = append(items, vod.PlaylistItem{Recording: &rec, Info: info, Frags: frags})
	}

	// Annotate only the verified successor already in this playable list.
	q := r.URL.Query()
	if old := q.Get("resume_from"); old != "" {
		if ms, err := strconv.ParseInt(q.Get("resume_ms"), 10, 64); err == nil {
			at := time.UnixMilli(ms)
			if !at.Before(start) && at.Before(end) {
				id, err := h.db.ResolveMergeResume(r.Context(), cameraID, q.Get("stream_id"), archived, old, at)
				if err == nil && id != "" {
					for i := range items {
						if items[i].Recording.ID == id {
							items[i].ResumeFrom = old
						}
					}
				}
			}
		}
	}
	body := vod.BuildPlaylist(cameraID, items, fmt.Sprintf("/api/cameras/%s/playback/{recId}", cameraID))
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (h *Handler) handleVODExport(w http.ResponseWriter, r *http.Request) {
	cameraID := getCameraID(r)
	start, end, ok := parseStartEnd(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "start and end must be RFC3339 timestamps")
		return
	}
	if end.Sub(start) > 24*time.Hour {
		writeError(w, http.StatusBadRequest, "export window must be <= 24h")
		return
	}
	archived := vodArchive(r)
	recs, err := h.db.ListRecordings(r.Context(), model.RecordingFilter{
		CameraID:  cameraID,
		StreamID:  r.URL.Query().Get("stream_id"),
		Archived:  &archived,
		Overlap:   true,
		StartTime: start,
		EndTime:   end,
		SortBy:    "started_at",
		SortOrder: "asc",
		Limit:     10000,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list recordings")
		return
	}
	var items []vod.PlaylistItem
	for i := range recs {
		rec := recs[i]
		if !vod.IsVODFormat(rec.Format) {
			continue
		}
		if rec.EndedAt.Before(start) || rec.StartedAt.After(end) {
			continue
		}
		info, err := merge.ParseSegment(rec.FilePath)
		if err != nil || info == nil || len(info.Samples) == 0 {
			continue
		}
		info.FilePath = rec.FilePath
		first, last, ok := vod.ClipWindow(info, rec.StartedAt, start, end)
		if !ok {
			continue
		}
		frags := vod.ClipFragments(info, first, last)
		if len(frags) == 0 {
			continue
		}
		if !h.vodAudioAvailable(info, rec.FilePath) {
			writeVODUnsupportedAudio(w, rec.ID)
			return
		}
		items = append(items, vod.PlaylistItem{Recording: &rec, Info: info, Frags: frags})
	}
	if len(items) == 0 {
		writeError(w, http.StatusNotFound, "no recordings in export window")
		return
	}
	body := vod.BuildPlaylist(cameraID, items, fmt.Sprintf("/api/cameras/%s/playback/{recId}", cameraID))
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-export.m3u8\"", cameraID))
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (h *Handler) handleVODInit(w http.ResponseWriter, r *http.Request) {
	info, rec, ok := h.loadVODSegment(w, r)
	if !ok {
		return
	}
	_ = rec
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=60")
	if err := vod.WriteInit(w, info); err != nil {
		logger.Warn("vod init failed", "error", err, "recording_id", rec.ID)
	}
}

func (h *Handler) handleVODFragment(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "fragment")
	m := vodFragmentRE.FindStringSubmatch(name)
	if m == nil {
		writeError(w, http.StatusNotFound, "fragment not found")
		return
	}
	first, firstErr := strconv.Atoi(m[1])
	last, lastErr := strconv.Atoi(m[2])
	if firstErr != nil || lastErr != nil || last < first {
		writeError(w, http.StatusNotFound, "fragment not found")
		return
	}
	var shift time.Duration
	if raw := r.URL.Query().Get("shift_ns"); raw != "" {
		ns, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid fragment timeline shift")
			return
		}
		shift = time.Duration(ns)
	}
	info, rec, ok := h.loadVODSegment(w, r)
	if !ok {
		return
	}
	if last >= len(info.Samples) {
		writeError(w, http.StatusNotFound, "fragment not found")
		return
	}
	seq := uint32(1)
	for _, frag := range vod.SplitFragments(info) {
		if first <= frag.Last {
			break
		}
		seq++
	}
	w.Header().Set("Content-Type", "video/iso.segment")
	w.Header().Set("Cache-Control", "private, max-age=60")
	if err := vod.WriteShiftedFragment(w, info, seq, first, last, shift); errors.Is(err, vod.ErrInvalidFragmentShift) {
		w.Header().Del("Cache-Control")
		writeError(w, http.StatusBadRequest, err.Error())
	} else if err != nil {
		logger.Warn("vod fragment failed", "error", err, "recording_id", rec.ID)
	}
}

func (h *Handler) loadVODSegment(w http.ResponseWriter, r *http.Request) (*merge.SegmentInfo, *model.Recording, bool) {
	cameraID := getCameraID(r)
	recID := chi.URLParam(r, "recId")
	rec, err := h.db.GetRecording(r.Context(), recID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get recording")
		return nil, nil, false
	}
	if rec == nil || rec.CameraID != cameraID {
		writeError(w, http.StatusNotFound, "recording not found")
		return nil, nil, false
	}
	if !vod.IsVODFormat(rec.Format) {
		writeError(w, http.StatusNotFound, "recording is not fMP4 VOD")
		return nil, nil, false
	}
	info, err := merge.ParseSegment(rec.FilePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "segment missing")
		return nil, nil, false
	}
	if info.UnsupportedAudio {
		ffmpeg, path, err := h.encodedVODSource(info, rec.FilePath)
		if err == nil && info.G726 {
			err = h.deriveG726(r, ffmpeg, path, rec, info)
		} else if err == nil {
			err = vod.DeriveG711Audio(r.Context(), ffmpeg, path, info)
		}
		if err != nil {
			logger.Warn("VOD audio unavailable", "recording_id", rec.ID, "error", err)
			writeVODUnsupportedAudio(w, rec.ID)
			return nil, nil, false
		}
	}
	info.FilePath = rec.FilePath
	return info, rec, true
}

func parseStartEnd(r *http.Request) (time.Time, time.Time, bool) {
	start, err1 := time.Parse(time.RFC3339, r.URL.Query().Get("start"))
	end, err2 := time.Parse(time.RFC3339, r.URL.Query().Get("end"))
	if err1 != nil || err2 != nil || end.Before(start) {
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

// Use only indexed segments of the same owner and stream, never filenames
// discovered from an untrusted archive. Export validates generation and order.
func (h *Handler) deriveG726(r *http.Request, ffmpeg, path string, rec *model.Recording, info *merge.SegmentInfo) error {
	count, err := vod.G726HistoryLength(path)
	if err != nil {
		return err
	}
	paths := make([]string, count)
	paths[count-1] = path
	if count > 1 {
		rows, err := h.db.ListRecordings(r.Context(), model.RecordingFilter{
			CameraID: rec.CameraID, StreamID: rec.StreamID, Archived: &rec.Archived, EndTime: rec.StartedAt, SortBy: "started_at", SortOrder: "desc", Limit: count,
		})
		if err != nil {
			return err
		}
		if len(rows) != count || rows[0].ID != rec.ID {
			return vod.ErrUnsupportedAudio
		}
		for i := 1; i < count; i++ {
			row := rows[i]
			if row.CameraID != rec.CameraID || row.StreamID != rec.StreamID || row.Archived != rec.Archived {
				return vod.ErrUnsupportedAudio
			}
			paths[count-1-i], err = storage.ValidatePath(h.store.RootDir(), row.FilePath)
			if err != nil {
				return err
			}
		}
	}
	return vod.DeriveG726Audio(r.Context(), ffmpeg, paths, info)
}
