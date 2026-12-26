package api

import (
	"net/http"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

func (h *Handler) getHomeAssistantEvent(w http.ResponseWriter, r *http.Request) *model.Event {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := parseEventID(w, r)
	if !ok {
		return nil
	}
	event, err := h.db.GetEvent(r.Context(), id)
	if err != nil {
		writeError(w, 500, "failed to load event")
		return nil
	}
	if event != nil {
		// Keep media access in sync with the SSE publication and camera binding.
		events, err := h.homeAssistantEvents(r.Context(), *event)
		if err != nil {
			writeError(w, 500, "failed to load publications")
			return nil
		}
		sid := streamIDFromRequest(r)
		for _, e := range events {
			if e.StreamID == sid {
				return event
			}
		}
	}
	writeError(w, 404, "event not found for this publication")
	return nil
}

func (h *Handler) handleHomeAssistantEventSnapshot(w http.ResponseWriter, r *http.Request) {
	if h.getHomeAssistantEvent(w, r) != nil {
		h.handleEventSnapshot(w, r)
	}
}

func (h *Handler) handleHomeAssistantEventRecording(w http.ResponseWriter, r *http.Request) {
	event := h.getHomeAssistantEvent(w, r)
	if event == nil {
		return
	}
	sid := streamIDFromRequest(r)
	recs, err := h.db.ListRecordings(r.Context(), model.RecordingFilter{
		StreamID: sid, Overlap: true,
		StartTime: event.StartedAt, EndTime: event.StartedAt.Add(time.Nanosecond),
		SortOrder: "asc",
	})
	if err != nil {
		writeError(w, 500, "failed to load event recordings")
		return
	}
	var selected *model.Recording
	for i := range recs {
		rec := &recs[i]
		if !homeAssistantRecordingMatches(rec, sid) {
			continue
		}
		if rec.ID == event.RecordingID {
			selected = rec
			break
		}
		if selected == nil {
			selected = rec
		}
	}
	if selected == nil {
		writeError(w, 404, "no completed MP4 covers this event")
		return
	}
	offset := max(0, event.StartedAt.Sub(selected.StartedAt).Seconds()-10)
	writeJSON(w, 200, map[string]any{"recording_id": selected.ID, "offset_seconds": offset})
}
