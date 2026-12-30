package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
)

// --- WHEP (WebRTC-HTTP Egress Protocol) endpoints ---

// handleCreateWHEPSession handles POST /api/cameras/{id}/stream/webrtc
// It accepts an SDP offer and returns an SDP answer with a session URL.
func (h *Handler) handleCreateWHEPSession(w http.ResponseWriter, r *http.Request) {
	id := playResourceID(r)
	streamID, quality := h.resolvePlayStreamID(r, id)
	w.Header().Set("X-Stream-Quality", quality)

	if h.mediaEngine == nil {
		writeError(w, http.StatusServiceUnavailable, "WebRTC not available: media engine not enabled")
		return
	}

	if ct := r.Header.Get("Content-Type"); ct != "application/sdp" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/sdp")
		return
	}

	if streamID == "" {
		writePlayStreamNotFound(w, r)
		return
	}

	if isStreamPlayRoute(r) {
		info, err := h.mediaEngine.GetStream(r.Context(), streamID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to get stream")
			return
		}
		if info == nil {
			writeError(w, http.StatusNotFound, "stream not found")
			return
		}
	} else {
		cam, err := h.db.GetCamera(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to get camera")
			return
		}
		if cam == nil {
			info, err := h.mediaEngine.GetStream(r.Context(), streamID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to get stream")
				return
			}
			if info == nil {
				writeError(w, http.StatusNotFound, "camera not found")
				return
			}
		}
	}

	upstream, err := h.mediaPlayURL(r.Context(), streamID, "webrtc")
	if err != nil || upstream == nil {
		writeError(w, http.StatusServiceUnavailable, "WebRTC not available")
		return
	}
	// Embedded lalmax authenticates both WHEP requests a second time.
	// Only the configured in-process handler receives the account header.
	_, embedded := h.mediaEngine.(media.PlayHandlerProvider)
	resp, err := h.requestHomeAssistantWHEP(r, http.MethodPost, upstream, io.LimitReader(r.Body, 1<<20), embedded)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to proxy WebRTC session")
		return
	}
	defer resp.Body.Close()
	location := resp.Header.Get("Location")
	var session string
	if location != "" && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		resolved, err := url.Parse(resolveUpstreamLocation(upstream, location))
		if err != nil || !sameWHEPOrigin(upstream, resolved) || resolved.User != nil {
			writeError(w, http.StatusBadGateway, "invalid WHEP session location")
			return
		}
		aead, err := h.dashboardWHEPCodec()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "cannot protect WHEP session")
			return
		}
		sealed := aead.Seal(nil, nil, []byte(resolved.String()), dashboardWHEPScope(r))
		session = playAPIPrefix(r, id) + "/stream/webrtc/" + base64.RawURLEncoding.EncodeToString(sealed)
	}
	copyHeaderFiltered(w.Header(), resp.Header)
	w.Header().Del("Location")
	if session != "" {
		w.Header().Set("Location", session)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleDeleteWHEPSession handles DELETE /api/cameras/{id}/stream/webrtc/{session}
// It tears down an active WHEP session.
func (h *Handler) handleDeleteWHEPSession(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "session")

	if h.mediaEngine == nil {
		writeError(w, http.StatusServiceUnavailable, "WebRTC not available: media engine not enabled")
		return
	}

	aead, err := h.dashboardWHEPCodec()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot read WHEP session")
		return
	}
	sealed, err := base64.RawURLEncoding.DecodeString(sessionID)
	if err != nil || len(sealed) < aead.Overhead() || len(sealed) > 8192 {
		writeError(w, http.StatusBadRequest, "invalid session token")
		return
	}
	upstreamLocation, err := aead.Open(nil, nil, sealed, dashboardWHEPScope(r))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid session token")
		return
	}
	target, err := url.Parse(string(upstreamLocation))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid session location")
		return
	}
	_, embedded := h.mediaEngine.(media.PlayHandlerProvider)
	resp, err := h.requestHomeAssistantWHEP(r, http.MethodDelete, target, nil, embedded)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to proxy delete session")
		return
	}
	defer resp.Body.Close()
	// ICE disconnect and DELETE race. Only an issued lalmax session that
	// is already absent is success. Preserve other upstream failures.
	if resp.StatusCode == http.StatusNotFound && strings.HasPrefix(target.Path, "/webrtc/whep/") && len(target.Path) > len("/webrtc/whep/") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	copyHeaderFiltered(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func resolveUpstreamLocation(base *url.URL, location string) string {
	if location == "" {
		return ""
	}
	ref, err := url.Parse(location)
	if err != nil {
		return location
	}
	if base == nil {
		return ref.String()
	}
	return base.ResolveReference(ref).String()
}

// Bind the upstream Location (which may carry a media token) to the original
// principal and camera/stream route. Never accept a client-supplied DELETE URL.
func dashboardWHEPScope(r *http.Request) []byte {
	user := ""
	if u := middleware.ContextUser(r); u != nil {
		user = u.Username
	}
	return []byte(playAPIPrefix(r, playResourceID(r)) + "\x00" + user)
}

func (h *Handler) dashboardWHEPCodec() (cipher.AEAD, error) {
	key := sha256.Sum256(h.dashboardWHEPKey)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
