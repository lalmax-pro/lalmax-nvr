package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// homeAssistantEvent deliberately excludes event messages, arbitrary metadata,
// filesystem paths and upstream addresses from the integration feed.
type homeAssistantEvent struct {
	ID          int64     `json:"id"`
	InstanceID  string    `json:"instance_id"`
	StreamID    string    `json:"stream_id"`
	Type        string    `json:"type"`
	Source      string    `json:"source"`
	StartedAt   time.Time `json:"started_at"`
	Labels      []string  `json:"labels"`
	HasSnapshot bool      `json:"has_snapshot"`
	Replayed    bool      `json:"replayed,omitempty"`
}

type homeAssistantEventScope struct {
	instanceID string
	streams    map[string][]string
}

func (h *Handler) homeAssistantEventScope(ctx context.Context) (homeAssistantEventScope, error) {
	var scope homeAssistantEventScope
	cfg, err := h.db.GetHomeAssistantSettings(ctx)
	if err != nil || !cfg.Enabled {
		return scope, err
	}
	bindings, err := h.db.ListStreamBindings(ctx)
	if err != nil {
		return scope, err
	}
	owners := make(map[string]string, len(bindings))
	for _, b := range bindings {
		owners[b.StreamID] = b.CameraID
	}
	scope.instanceID = cfg.InstanceID
	scope.streams = make(map[string][]string, len(cfg.Streams))
	for _, p := range cfg.Streams {
		owner := owners[p.StreamID]
		if owner == "" {
			owner = p.StreamID
		}
		scope.streams[owner] = append(scope.streams[owner], p.StreamID)
	}
	return scope, nil
}

func (h *Handler) homeAssistantEvents(ctx context.Context, ev model.Event) ([]homeAssistantEvent, error) {
	scope, err := h.homeAssistantEventScope(ctx)
	if err != nil {
		return nil, err
	}
	return scope.events(ev), nil
}

func (scope homeAssistantEventScope) events(ev model.Event) []homeAssistantEvent {
	ids := scope.streams[ev.CameraID]
	if len(ids) == 0 {
		return nil
	}
	kind, labels := homeAssistantEventDetails(ev)
	if kind == "" {
		return nil
	}
	result := make([]homeAssistantEvent, 0, len(ids))
	for _, sid := range ids {
		result = append(result, homeAssistantEvent{
			ID: ev.ID, InstanceID: scope.instanceID, StreamID: sid,
			Type: kind, Source: ev.Source, StartedAt: ev.StartedAt,
			Labels: labels, HasSnapshot: ev.HasSnapshot,
		})
	}
	return result
}

func homeAssistantEventDetails(ev model.Event) (string, []string) {
	kind := ""
	labels := []string{}
	switch {
	case ev.Source == model.EventSourceAI && ev.Type == "ai_detection":
		kind = "ai_detection"
		var metadata struct {
			Detections []struct {
				Label string `json:"label"`
			} `json:"detections"`
		}
		if json.Unmarshal([]byte(ev.Metadata), &metadata) == nil {
			for _, d := range metadata.Detections {
				label := strings.ToLower(strings.TrimSpace(d.Label))
				if label != "" && len(label) <= 64 && !slices.Contains(labels, label) {
					labels = append(labels, label)
				}
				if len(labels) == 32 {
					break
				}
			}
		}
	case ev.Source == model.EventSourceAI && ev.Type == aiIntrusionType:
		kind = aiIntrusionType
		var metadata aiAlarmMetadata
		if json.Unmarshal([]byte(ev.Metadata), &metadata) == nil {
			if label := strings.ToLower(strings.TrimSpace(metadata.Label)); label != "" && len(label) <= 64 {
				labels = append(labels, label)
			}
		}
	case ev.Source == model.EventSourceMQTT && ev.Type == "mqtt_trigger":
		kind = "mqtt_trigger"
		var metadata struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(ev.Metadata), &metadata) == nil && metadata.Action == "motion" {
			kind = "motion"
		}
	case ev.Source == model.EventSourceRecorder && ev.Type == "recorder_reconnected":
		kind = "recorder_reconnected"
	case ev.Source == model.EventSourceHealth:
		kind = "health"
	}
	return kind, labels
}

const homeAssistantReplayLimit = 512

func writeHomeAssistantEvents(w http.ResponseWriter, events []homeAssistantEvent, replayed bool) error {
	for _, event := range events {
		event.Replayed = replayed
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(w, "event: nvr\ndata: %s\n\n", data); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) handleHomeAssistantEvents(w http.ResponseWriter, r *http.Request) {
	if h.eventHub == nil {
		writeError(w, 503, "event stream unavailable")
		return
	}
	cfg, err := h.db.GetHomeAssistantSettings(r.Context())
	if err != nil {
		writeError(w, 500, "failed to load publications")
		return
	}
	instance := r.URL.Query().Get("resume")
	if instance != "" && instance != cfg.InstanceID {
		writeError(w, 409, "NVR instance changed")
		return
	}
	last := r.Header.Get("Last-Event-ID")
	resume := instance != "" || last != ""
	var cursor int64
	if last != "" {
		cursor, err = strconv.ParseInt(last, 10, 64)
		if err != nil || cursor < 0 {
			writeError(w, 400, "invalid event cursor")
			return
		}
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, 500, "streaming not supported")
		return
	}
	ch := h.eventHub.Subscribe()
	defer h.eventHub.Unsubscribe(ch)
	var history []model.Event
	var watermark int64
	var scope homeAssistantEventScope
	if resume {
		limit := 0
		if last != "" {
			limit = homeAssistantReplayLimit + 1
		}
		history, watermark, err = h.db.EventWindow(r.Context(), cursor, limit)
		if err == nil && len(history) > 0 {
			scope, err = h.homeAssistantEventScope(r.Context())
		}
		if err != nil {
			writeError(w, 500, "failed to load event history")
			return
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	flusher.Flush()

	// A single database event can target several streams. Advance the SSE
	// cursor only after all of them, including when a publication was revoked.
	checkpoint := func(id int64) error {
		cursor = id
		_, err := fmt.Fprintf(w, "id: %d\n\n", id)
		return err
	}
	if resume {
		if cursor > watermark || len(history) > homeAssistantReplayLimit {
			if _, err := fmt.Fprint(w, "event: gap\ndata: {}\n\n"); err != nil {
				return
			}
		}
		for i := min(len(history), homeAssistantReplayLimit) - 1; i >= 0; i-- {
			ev := history[i]
			events := scope.events(ev)
			if len(events) == 0 {
				continue
			}
			if writeHomeAssistantEvents(w, events, true) != nil || checkpoint(ev.ID) != nil {
				return
			}
			flusher.Flush()
		}
		if last == "" || cursor != watermark {
			if checkpoint(watermark) != nil {
				return
			}
			flusher.Flush()
		}
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		// A full live buffer may have dropped events while writing the replay.
		// Reconnect from the last completed checkpoint instead of skipping ahead.
		if resume && len(ch) == cap(ch) {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if resume && ev.ID <= watermark {
				continue
			}
			events, err := h.homeAssistantEvents(r.Context(), ev)
			if err != nil || writeHomeAssistantEvents(w, events, false) != nil {
				return
			}
			if resume && len(events) > 0 && ev.ID > cursor && checkpoint(ev.ID) != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
