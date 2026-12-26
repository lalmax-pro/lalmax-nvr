package api

import (
	"net/http"
	"net/url"
	"strings"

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
