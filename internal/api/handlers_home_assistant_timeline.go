package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

type homeAssistantInterval struct {
	kind       string
	start, end time.Time
}

func (h *Handler) handleHomeAssistantTimeline(w http.ResponseWriter, r *http.Request) {
	if !h.requireHomeAssistantPublication(w, r) {
		return
	}
	q := r.URL.Query()
	start, startErr := strconv.ParseInt(q.Get("start"), 10, 64)
	end, endErr := strconv.ParseInt(q.Get("end"), 10, 64)
	kind := q.Get("kind")
	// Local calendar days can exceed 24 hours during a clock change.
	if startErr != nil || endErr != nil || start < 0 || end <= start ||
		time.Unix(end, 0).UTC().Year() > 9999 || end-start > 26*3600 || (kind != "recordings" && kind != "events") {
		writeError(w, 400, "expected recordings or events and a time interval up to 26 hours in Unix seconds")
		return
	}
	h.homeAssistantMediaPage(w, r, homeAssistantInterval{kind: kind, start: time.Unix(start, 0).UTC(), end: time.Unix(end, 0).UTC()})
}

func (h *Handler) homeAssistantTimelineEvents(w http.ResponseWriter, r *http.Request, interval homeAssistantInterval, limit, offset int) {
	sid := streamIDFromRequest(r)
	binding, err := h.db.GetStreamBinding(r.Context(), sid)
	if err != nil {
		writeError(w, 500, "failed to resolve stream binding")
		return
	}
	filter := storage.EventsFilter{CameraID: sid, Offset: offset, Limit: limit}
	if binding != nil && binding.CameraID != "" {
		filter.CameraID = binding.CameraID
	}
	filter.SetInterval(interval.start, interval.end)
	rows, total, err := h.db.ListEvents(r.Context(), filter)
	if err != nil {
		writeError(w, 500, "failed to list events")
		return
	}
	type entry struct {
		ID        int64     `json:"id"`
		Type      string    `json:"type"`
		StartedAt time.Time `json:"started_at"`
		Labels    []string  `json:"labels"`
	}
	events := make([]entry, 0, len(rows))
	for _, row := range rows {
		kind, labels := homeAssistantEventDetails(row)
		if kind != "" {
			events = append(events, entry{row.ID, kind, row.StartedAt, labels})
		}
	}
	writeJSON(w, 200, map[string]any{"events": events, "total": total, "offset": offset, "limit": limit})
}
