package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
)

type derivedPlaybackProvider interface {
	DerivedPlayURL(context.Context, transcode.SourceRef, string, string) (*media.PlayURL, error)
}

func (h *Handler) SetTranscodePlayback(provider derivedPlaybackProvider) {
	h.transcodePlayback = provider
}

// RTSP receives a source-bound viewer credential. The internal output
// playback credential remains available only to trusted server consumers.
func (h *Handler) handleTranscodePlayURL(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireTranscodeService(w) {
		return
	}
	protocol := r.URL.Query().Get("protocol")
	if protocol == "" {
		protocol = "rtsp"
	}
	// Only RTSP exposed initially; HLS/WHEP token propagation requires protocol E2E.
	if protocol != "rtsp" {
		writeError(w, 400, "only RTSP derived playback is currently available")
		return
	}
	source, token, ok := h.requireTranscodeSource(w, r, protocol)
	if !ok {
		return
	}
	playback, err := h.resolveDerivedPlayback(r.Context(), source, chi.URLParam(r, "job_id"), protocol)
	if err != nil {
		writeDerivedPlaybackError(w, err, "derived playback unavailable")
		return
	}
	target, err := h.transcodeRTSPViewerURL(playback, source, token)
	if errors.Is(err, errDerivedPlaybackUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "invalid derived playback endpoint")
		return
	}
	if err != nil {
		writeError(w, http.StatusForbidden, "source playback is not authorized")
		return
	}
	result := *playback.URL
	result.URL = target.String()
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) handleTranscodeVariants(w http.ResponseWriter, r *http.Request) {
	if !h.requireTranscodeService(w) {
		return
	}
	source, _, ok := h.requireTranscodeSource(w, r, "flv")
	if !ok {
		return
	}
	variants, err := h.transcodeService.Variants(r.Context(), source)
	if err != nil {
		transcodeAPIError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"variants": variants})
}
