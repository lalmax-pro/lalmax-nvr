package api

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"
)

// --- HTTP-FLV streaming endpoint ---

// handleFLVStream handles GET /api/cameras/{id}/stream.flv
func (h *Handler) handleFLVStream(w http.ResponseWriter, r *http.Request) {
	id := playResourceID(r)
	streamID, quality := h.resolvePlayStreamID(r, id)
	w.Header().Set("X-Stream-Quality", quality)
	if h.mediaEngine == nil {
		writeError(w, http.StatusServiceUnavailable, "FLV streaming not available")
		return
	}
	if streamID == "" {
		writePlayStreamNotFound(w, r)
		return
	}
	if websocket.IsWebSocketUpgrade(r) {
		h.proxyWSFLV(w, r, streamID)
		return
	}
	upstream, err := h.mediaPlayURL(r.Context(), streamID, "flv")
	if err != nil || upstream == nil {
		writeError(w, http.StatusBadGateway, "failed to build FLV URL")
		return
	}
	if r.URL.RawQuery != "" {
		if upstream.RawQuery == "" {
			upstream.RawQuery = r.URL.RawQuery
		} else {
			upstream.RawQuery = upstream.RawQuery + "&" + r.URL.RawQuery
		}
	}
	if err := h.proxyMediaRequest(w, r, upstream); err != nil {
		logger.Error("failed to proxy FLV request to media engine", "camera_id", id, "error", err)
		writeError(w, http.StatusBadGateway, "failed to proxy FLV stream")
	}
}

// WS-FLV uses the same authenticated route and quality selection as HTTP-FLV.
// The engine address may be loopback-only. Forward the upgrade, never the
// dashboard token, cookies or client-supplied upstream query parameters.
func (h *Handler) proxyWSFLV(w http.ResponseWriter, r *http.Request, streamID string) {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) || (r.TLS != nil && u.Scheme != "https") {
			writeError(w, http.StatusForbidden, "invalid WebSocket origin")
			return
		}
	}
	target, err := h.mediaPlayURL(r.Context(), streamID, "ws-flv")
	if err != nil || target == nil || target.Host == "" || (target.Scheme != "ws" && target.Scheme != "wss") {
		writeError(w, http.StatusBadGateway, "WS-FLV unavailable")
		return
	}
	target.Scheme = "http" + strings.TrimPrefix(target.Scheme, "ws")
	proxy := httputil.ReverseProxy{
		Transport: mediaProxyClient.Transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = target
			pr.Out.Host = target.Host
			pr.Out.Header = http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}
			for _, name := range []string{"Sec-WebSocket-Key", "Sec-WebSocket-Version"} {
				pr.Out.Header.Set(name, pr.In.Header.Get(name))
			}
		},
	}
	proxy.ServeHTTP(w, r)
}
