package api

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

const (
	aiAlarmTokenEnv        = "NVR_AI_ALARM_TOKEN"
	aiIntrusionType        = "ai_intrusion"
	maxAlarmBodyBytes      = 3 << 20
	maxAlarmSnapshotBytes  = 2 << 20
	maxAlarmSnapshotPixels = 3840 * 2160
)

var alarmIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type aiAlarmRequest struct {
	EventID      string    `json:"event_id"`
	CameraID     string    `json:"camera_id"`
	Type         string    `json:"type"`
	OccurredAt   time.Time `json:"occurred_at"`
	SnapshotJPEG []byte    `json:"snapshot_jpeg"`
	aiAlarmMetadata
}

type aiAlarmMetadata struct {
	RuleID  string    `json:"rule_id"`
	ZoneID  string    `json:"zone_id"`
	Label   string    `json:"label"`
	TrackID *int      `json:"track_id,omitempty"`
	Box     []float64 `json:"box"`
}

func (req aiAlarmRequest) validate() error {
	if !alarmIDPattern.MatchString(req.EventID) {
		return errors.New("invalid event_id")
	}
	if req.Type != aiIntrusionType {
		return errors.New("unsupported alarm type")
	}
	if strings.TrimSpace(req.CameraID) == "" || req.OccurredAt.IsZero() {
		return errors.New("camera_id and occurred_at are required")
	}
	for _, field := range []string{req.RuleID, req.ZoneID, req.Label} {
		if strings.TrimSpace(field) == "" || len(field) > 128 {
			return errors.New("rule_id, zone_id and label must each contain 1 to 128 bytes")
		}
	}
	if len(req.Box) != 4 {
		return errors.New("box must be normalized [x, y, width, height]")
	}
	x, y, width, height := req.Box[0], req.Box[1], req.Box[2], req.Box[3]
	const boundaryTolerance = 0.000001
	if x < 0 || y < 0 || width <= 0 || height <= 0 ||
		x+width > 1+boundaryTolerance || y+height > 1+boundaryTolerance {
		return errors.New("box must fit inside the normalized image bounds")
	}
	if len(req.SnapshotJPEG) == 0 || len(req.SnapshotJPEG) > maxAlarmSnapshotBytes {
		return errors.New("snapshot_jpeg is required and must be at most 2 MiB")
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(req.SnapshotJPEG))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxAlarmSnapshotPixels/cfg.Height {
		return errors.New("snapshot_jpeg must be a valid JPEG of at most 8294400 pixels")
	}
	if _, err := jpeg.Decode(bytes.NewReader(req.SnapshotJPEG)); err != nil {
		return errors.New("snapshot_jpeg is incomplete or invalid")
	}
	return nil
}

func (h *Handler) handleAIAlarm(w http.ResponseWriter, r *http.Request) {
	expectedToken := os.Getenv(aiAlarmTokenEnv)
	if expectedToken == "" || h.db == nil {
		writeError(w, http.StatusServiceUnavailable, "alarm ingestion is unavailable")
		return
	}
	scheme, token, hasToken := strings.Cut(r.Header.Get("Authorization"), " ")
	if !hasToken || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(token), []byte(expectedToken)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="nvr-ai-alarms"`)
		writeError(w, http.StatusUnauthorized, "invalid alarm credentials")
		return
	}

	var req aiAlarmRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAlarmBodyBytes))
	err := decoder.Decode(&req)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
		if errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = errors.New("additional JSON data")
		}
	}
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "alarm request exceeds 3 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid alarm JSON")
		return
	}
	if err := req.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	camera, err := h.db.GetCamera(r.Context(), req.CameraID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to check alarm camera")
		return
	}
	if camera == nil {
		writeError(w, http.StatusNotFound, "alarm camera not found")
		return
	}

	metadata, err := json.Marshal(req.aiAlarmMetadata)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid alarm metadata")
		return
	}
	id, created, err := h.db.InsertAIAlarm(r.Context(), req.EventID, model.Event{
		CameraID:  req.CameraID,
		Type:      req.Type,
		Message:   fmt.Sprintf("Intrusion detected: %s", req.Label),
		Metadata:  string(metadata),
		StartedAt: req.OccurredAt.UTC(),
	}, req.SnapshotJPEG)
	if err != nil {
		logger.Warn("failed to persist AI alarm", "camera_id", req.CameraID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save alarm")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]int64{"id": id})
}

func (h *Handler) handleEventSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := parseEventID(w, r)
	if !ok {
		return
	}
	snapshot, err := h.db.GetEventSnapshot(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to open event snapshot")
		return
	}
	if len(snapshot) == 0 {
		writeError(w, http.StatusNotFound, "event snapshot not found")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeContent(w, r, "snapshot.jpg", time.Time{}, bytes.NewReader(snapshot))
}
