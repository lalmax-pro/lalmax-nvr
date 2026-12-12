package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

type flowCameraResponse struct {
	CameraID     string         `json:"camera_id"`
	Name         string         `json:"name"`
	Status       string         `json:"status"`
	Protocol     string         `json:"protocol"`
	Encoding     string         `json:"encoding"`
	StreamID     string         `json:"stream_id,omitempty"`
	StreamStatus streamStatus   `json:"stream_status,omitempty"`
	Path         string         `json:"path"`
	Media        string         `json:"media_status,omitempty"`
	Error        string         `json:"error,omitempty"`
	Source       flowSource     `json:"source"`
	Engine       *flowEngine    `json:"engine,omitempty"`
	Recording    flowRecording  `json:"recording"`
	Substream    flowSubstream  `json:"substream"`
	Viewers      map[string]int `json:"viewers_by_protocol"`
}

type flowSource struct {
	Active    bool   `json:"active"`
	Status    string `json:"status"`
	URLHost   string `json:"url_host,omitempty"`
	Transport string `json:"transport,omitempty"`
}

type flowEngine struct {
	Active         bool     `json:"active"`
	VideoCodec     string   `json:"video_codec,omitempty"`
	AudioCodec     string   `json:"audio_codec,omitempty"`
	FPS            float64  `json:"fps"`
	LastFrameAgeS  *float64 `json:"last_frame_age_s,omitempty"`
	PublisherProto string   `json:"publisher_protocol,omitempty"`
}

type flowRecording struct {
	BindingRevision string                     `json:"binding_revision,omitempty"`
	CommittedStream string                     `json:"committed_stream,omitempty"`
	AppliedStream   string                     `json:"applied_stream,omitempty"`
	Progress        *storage.RecordingProgress `json:"progress,omitempty"`
	Status          string                     `json:"status"`
	Paused          bool                       `json:"paused"`
	MergePending    int                        `json:"merge_pending"`
}

type flowSubstream struct {
	Active   bool   `json:"active"`
	StreamID string `json:"stream_id,omitempty"`
	Status   string `json:"status,omitempty"`
}

func (h *Handler) handleCameraFlow(w http.ResponseWriter, r *http.Request) {
	id := getCameraID(r)
	cam, err := h.db.GetCamera(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get camera")
		return
	}
	if cam == nil {
		writeError(w, http.StatusNotFound, "camera not found")
		return
	}
	writeJSON(w, http.StatusOK, h.buildFlow(r, cam, h.flowRecorderStatuses()))
}

func (h *Handler) handleFlowStreams(w http.ResponseWriter, r *http.Request) {
	cams, err := h.db.ListCameras(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list cameras")
		return
	}
	out := make([]flowCameraResponse, 0, len(cams))
	statuses := h.flowRecorderStatuses()
	for i := range cams {
		out = append(out, h.buildFlow(r, &cams[i], statuses))
	}
	writeJSON(w, http.StatusOK, map[string]any{"cameras": out})
}

func (h *Handler) handleStreamFlow(w http.ResponseWriter, r *http.Request) {
	streamID := streamIDFromRequest(r)
	if streamID == "" {
		writeError(w, http.StatusBadRequest, "stream_id is required")
		return
	}
	if h.isInternalMediaStream != nil && h.isInternalMediaStream(streamID) {
		writeError(w, http.StatusNotFound, "stream not found")
		return
	}
	ctx := r.Context()
	binding, err := h.db.GetStreamBinding(ctx, streamID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load stream binding")
		return
	}
	if binding != nil {
		cam, err := h.db.GetCamera(ctx, binding.CameraID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to get camera")
			return
		}
		// Older configurations can leave multiple streams bound to one camera.
		// Only attach device recording and substream state to its current input.
		if cam != nil && !cam.Archived && h.cameraIngestStreamID(ctx, cam.ID) == streamID {
			writeJSON(w, http.StatusOK, h.buildCameraFlow(r, cam, h.flowRecorderStatuses(), streamID))
			return
		}
	}

	resp := flowCameraResponse{
		StreamID: streamID,
		Name:     streamID,
		Path:     "media",
		Media:    "unknown",
		Source:   flowSource{Status: "unknown"},
		Viewers:  map[string]int{},
	}
	var info *media.StreamInfo
	runtimeKnown := false
	if h.mediaEngine != nil {
		info, err = h.mediaEngine.GetStream(ctx, streamID)
		runtimeKnown = err == nil
	}
	if !runtimeKnown || info == nil {
		found, err := h.loadStandaloneFlowMetadata(ctx, &resp)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load stream metadata")
			return
		}
		if !found {
			if !runtimeKnown {
				writeError(w, http.StatusServiceUnavailable, "stream state unavailable")
			} else {
				writeError(w, http.StatusNotFound, "stream not found")
			}
			return
		}
	}
	if runtimeKnown {
		applyMediaFlow(&resp, info)
	}
	if runtimeKnown && info != nil {
		resp.Encoding = info.VideoCodec
		if info.Publisher != nil {
			resp.Protocol = info.Publisher.Protocol
			resp.Source.URLHost = hostOfURL(info.Publisher.Remote)
		}
	}
	resp.Status = resp.Media
	resp.Source.Active = resp.Source.Status == "active"
	h.resolveFlowStreamStatus(ctx, &resp, info)
	h.applyStandaloneRecordingFlow(ctx, &resp)
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) loadStandaloneFlowMetadata(ctx context.Context, resp *flowCameraResponse) (bool, error) {
	gbStatus := h.gbStatusSnapshot()
	created, err := h.db.GetCreatedStream(ctx, resp.StreamID)
	if err != nil {
		return false, err
	}
	if created != nil {
		resp.Name = normalizeStreamDisplayName(created.Name, resp.StreamID)
		switch created.InputMode {
		case storage.CreatedStreamPull:
			if u, err := url.Parse(created.SourceURL); err == nil {
				resp.Protocol = u.Scheme
				resp.Source.URLHost = u.Host
			}
		case storage.CreatedStreamLocalVideo:
			resp.Protocol = "file"
		}
		return true, nil
	}
	if gbStatus != nil && gbStatus.IsStreamPlaying(resp.StreamID) {
		resp.Protocol = "GB28181"
		return true, nil
	}
	history, _, err := h.db.ListStreamHistory(ctx, resp.StreamID, 1, 0)
	if err != nil {
		return false, err
	}
	if len(history) == 0 || time.Since(streamLastActivity(history[0].StartedAt, history[0].EndedAt)) > streamIdleHistoryMaxAge {
		return false, nil
	}
	resp.Protocol = history[0].Protocol
	resp.StreamStatus = streamOffline
	return true, nil
}

func (h *Handler) resolveFlowStreamStatus(ctx context.Context, resp *flowCameraResponse, info *media.StreamInfo) {
	if resp.Path != "media" || resp.StreamID == "" || resp.Media == "unknown" {
		resp.StreamStatus = ""
		return
	}
	item := streamSummary{StreamID: resp.StreamID, Active: resp.Media == "active", Status: resp.StreamStatus}
	if info != nil {
		item.Publisher = sessionStatusFromInfo(info.Publisher)
		item.InFPS = info.InFPS
		item.LastFrameTime = timePointer(info.LastFrameTime)
	}
	h.resolveOneStreamStatus(ctx, &item)
	resp.StreamStatus = item.Status
}

func (h *Handler) applyStandaloneRecordingFlow(ctx context.Context, resp *flowCameraResponse) {
	var status model.RecorderStatus
	// Application wiring also gives the transcoding API the task manager
	// responsible for recording regular streams with no camera binding.
	if rec := h.derivedRecorder.Recorder(resp.StreamID); rec != nil {
		status = rec.Status()
		resp.Recording.Paused = status == model.StatusPaused
		if p, ok := rec.(model.PausableRecorder); ok {
			resp.Recording.Paused = resp.Recording.Paused || p.IsPaused()
		}
	}
	resp.Recording.Status = cameraFlowRecordingStatus(status, resp.Recording.Paused, resp.Path, resp.Media)
	if desired, known := h.recPlanner.ShouldRecord(resp.StreamID); status == "" && known && desired {
		resp.Recording.Status = "waiting"
		if resp.Media == "unknown" {
			resp.Recording.Status = "unknown"
		}
	}
	if n, err := h.db.CountPendingMerges(ctx, resp.StreamID); err == nil {
		resp.Recording.MergePending = n
	}
}

func (h *Handler) flowRecorderStatuses() map[string]model.RecorderStatus {
	if h.camMgr == nil {
		return nil
	}
	return h.camMgr.Status()
}

func (h *Handler) buildFlow(r *http.Request, cam *storage.CameraRow, statuses map[string]model.RecorderStatus) flowCameraResponse {
	return h.buildCameraFlow(r, cam, statuses, h.cameraIngestStreamID(r.Context(), cam.ID))
}

func (h *Handler) buildCameraFlow(r *http.Request, cam *storage.CameraRow, statuses map[string]model.RecorderStatus, streamID string) flowCameraResponse {
	resp := flowCameraResponse{
		CameraID: cam.ID,
		Name:     cam.Name,
		Status:   string(cam.Status),
		Protocol: cam.Protocol,
		Encoding: flowFirstNonEmpty(cam.Encoding, cam.StreamEncoding),
		StreamID: streamID,
		Path:     "unbound",
		Viewers:  map[string]int{},
		Source: flowSource{
			Status:    "unknown",
			Transport: cam.RTSPTransport,
			URLHost:   hostOfURL(flowFirstNonEmpty(cam.URL, cam.ONVIFEndpoint)),
		},
	}
	if cam.ErrorDetail != nil {
		resp.Error = *cam.ErrorDetail
	}

	status, hasRecorder := statuses[cam.ID]
	paused := cam.RecordingPaused
	var localRecorder, subConfigured bool
	if h.camMgr != nil {
		paused = paused || h.camMgr.RecordingPaused(cam.ID)
		if rec := h.camMgr.GetRecorder(cam.ID); rec != nil {
			localRecorder = true
			if p, ok := rec.(model.PausableRecorder); ok {
				paused = paused || p.IsPaused()
			}
		}
		subConfigured = h.camMgr.HasSubStream(cam.ID)
		if detail := h.camMgr.GetErrorDetail(cam.ID); detail != nil {
			resp.Error = detail.Message
		}
	}
	if writer, ok := h.groupStreamSource.(interface{ State(string) (bool, bool) }); ok {
		if attached, writing := writer.State(cam.ID); attached {
			hasRecorder = true
			status = model.StatusStopped
			// The scheduler updates the group writer directly. Its current
			// write switch can differ from the camera's previous pause flag.
			if writing {
				status = model.StatusRecording
				paused = false
			}
		}
	}
	if hasRecorder {
		resp.Status = string(status)
	}
	resp.Recording.Paused = paused
	if h.camMgr != nil {
		if cfg := h.camMgr.GetCameraConfig(cam.ID); cfg != nil {
			resp.Recording.AppliedStream = config.IngestStreamID(*cfg)
		}
	}
	if h.db != nil {
		if binding, err := h.db.GetBindingByCameraID(r.Context(), cam.ID); err == nil && binding != nil {
			resp.Recording.CommittedStream = binding.StreamID
			resp.Recording.BindingRevision = binding.Revision
		}
		if n, err := h.db.CountPendingMerges(r.Context(), cam.ID); err == nil {
			resp.Recording.MergePending = n
		}
	}

	var mediaInfo *media.StreamInfo
	if cameraUsesDirectFlow(cam, resp.Encoding) || localRecorder && h.mediaEngine == nil {
		resp.Path = "direct"
		switch status {
		case model.StatusRecording, model.StatusPaused:
			resp.Source.Status = "active"
		case model.StatusError, model.StatusReconnecting:
			resp.Source.Status = string(status)
		default:
			if statuses != nil {
				resp.Source.Status = "idle"
			}
		}
	} else if resp.StreamID != "" {
		resp.Path = "media"
		resp.Media = "unknown"
		if h.mediaEngine != nil {
			if info, err := h.mediaEngine.GetStream(r.Context(), resp.StreamID); err == nil {
				mediaInfo = info
				applyMediaFlow(&resp, info)
			}
		}
	}
	if resp.StreamID != "" && (resp.Path == "media" || subConfigured) {
		resp.Substream = h.buildSubstreamFlow(r, media.SubStreamID(resp.StreamID), subConfigured)
	}
	if !cam.Enabled {
		resp.Source.Status = "disabled"
	}
	resp.Source.Active = resp.Source.Status == "active"
	h.resolveFlowStreamStatus(r.Context(), &resp, mediaInfo)
	actual := streamID
	if actual == "" || resp.Path == "direct" {
		actual = cam.ID
	}
	resp.Recording.Progress = h.store.RecordingProgress(cam.ID, actual)
	resp.Recording.Status = cameraFlowRecordingStatus(status, paused, resp.Path, resp.Media)
	return resp
}

func applyMediaFlow(resp *flowCameraResponse, info *media.StreamInfo) {
	resp.Media = "idle"
	resp.Source.Status = "idle"
	if info == nil {
		return
	}
	engine := &flowEngine{
		Active:     info.Active,
		VideoCodec: info.VideoCodec,
		AudioCodec: info.AudioCodec,
		FPS:        info.InFPS,
	}
	if info.Active {
		resp.Media = "active"
		resp.Source.Status = "unknown"
	}
	if info.Publisher != nil {
		engine.PublisherProto = info.Publisher.Protocol
		proto := strings.ToLower(strings.TrimSpace(info.Publisher.Protocol))
		if info.Active && (info.Publisher.SessionID != "" || proto != "" && proto != "customize") {
			resp.Source.Status = "active"
		}
	}
	if !info.LastFrameTime.IsZero() {
		age := max(0, time.Since(info.LastFrameTime).Seconds())
		engine.LastFrameAgeS = &age
	}
	for _, sub := range info.Subscribers {
		if media.IsInternalRecorderSession(sub.Protocol, sub.SessionID) {
			continue
		}
		proto := strings.ToLower(strings.TrimSpace(sub.Protocol))
		if proto == "" {
			proto = "unknown"
		}
		resp.Viewers[proto]++
	}
	resp.Engine = engine
}

func (h *Handler) buildSubstreamFlow(r *http.Request, streamID string, configured bool) flowSubstream {
	if h.isInternalMediaStream != nil && h.isInternalMediaStream(streamID) {
		return flowSubstream{}
	}
	if h.mediaEngine == nil {
		if configured {
			return flowSubstream{StreamID: streamID, Status: "unknown"}
		}
		return flowSubstream{}
	}
	sub, err := h.mediaEngine.GetStream(r.Context(), streamID)
	if !configured && sub == nil {
		return flowSubstream{}
	}
	if err != nil {
		return flowSubstream{StreamID: streamID, Status: "unknown"}
	}
	if sub != nil && sub.Active {
		return flowSubstream{StreamID: streamID, Status: "active", Active: true}
	}
	return flowSubstream{StreamID: streamID, Status: "idle"}
}

func cameraUsesDirectFlow(cam *storage.CameraRow, encoding string) bool {
	switch strings.ToLower(cam.Protocol) {
	case string(model.ProtoHTTP), string(model.ProtoHTTPJPEG), string(model.ProtoRTSPMJPEG), "timelapse":
		return true
	case string(model.ProtoRTSP):
		return strings.EqualFold(encoding, string(model.FormatMJPEG))
	default:
		return false
	}
}

func cameraFlowRecordingStatus(status model.RecorderStatus, paused bool, path, mediaStatus string) string {
	if paused {
		return "paused"
	}
	switch status {
	case model.StatusRecording:
		if path == "media" && mediaStatus == "unknown" {
			return "unknown"
		}
		if path == "media" && mediaStatus != "active" {
			return "waiting"
		}
		return "writing"
	case model.StatusError, model.StatusReconnecting:
		return string(status)
	case model.StatusOffline:
		return "waiting"
	default:
		return "idle"
	}
}

func hostOfURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "//") {
		raw = "//" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func flowFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
