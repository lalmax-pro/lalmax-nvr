package api

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func (h *Handler) handleHomeAssistantTalk(w http.ResponseWriter, r *http.Request) {
	cam := h.homeAssistantCamera(w, r)
	if cam == nil {
		return
	}
	if !websocket.IsWebSocketUpgrade(r) || r.Header.Get("Origin") != "" {
		writeError(w, 400, "expected a server-to-server WebSocket")
		return
	}
	// The binding owns the destination. Never forward query parameters from the client.
	upstream := r.Clone(r.Context())
	switch cam.Protocol {
	case "gb28181":
		device, channel, ok := strings.Cut(cam.ID, ":")
		if !ok || device == "" || channel == "" {
			writeError(w, 400, "invalid GB28181 channel")
			return
		}
		upstream.URL.RawQuery = url.Values{"device_id": {device}, "channel_id": {channel}}.Encode()
		h.handleGB28181TalkWS(w, upstream)
	case "xiaomi":
		upstream.URL.RawQuery = url.Values{"camera_id": {cam.ID}}.Encode()
		h.handleXiaomiTalkWS(w, upstream)
	default:
		writeError(w, 400, "camera does not support talk")
	}
}

// Streams can be unpublished or rebound while a microphone is open.
func (h *Handler) talkGuard(r *http.Request, cameraID string) func() bool {
	sid := streamIDFromRequest(r)
	if sid == "" {
		return func() bool { return true }
	}
	var next time.Time
	return func() bool {
		now := time.Now()
		if now.Before(next) {
			return true
		}
		ok, err := h.homeAssistantPublished(r.Context(), sid)
		if err != nil || !ok {
			return false
		}
		binding, err := h.db.GetStreamBinding(r.Context(), sid)
		if err != nil {
			return false
		}
		owner := sid
		if binding != nil {
			owner = binding.CameraID
		}
		if owner != cameraID {
			return false
		}
		next = now.Add(time.Second)
		return true
	}
}
