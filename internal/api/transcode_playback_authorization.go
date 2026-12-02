package api

import (
	"net/http"
	"net/url"

	"github.com/lalmax-pro/lalmax-nvr/internal/auth"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
)

type transcodePlaybackAuthorization interface {
	CheckPlayback(protocol, streamID, token string) error
	DerivedRTSPToken(id, source, presented string) (string, error)
}

func (h *Handler) SetTranscodePlaybackAuthorization(policy *auth.MediaAuthorizer) {
	h.transcodePlaybackAuth = policy
}

func (h *Handler) requireTranscodeSource(w http.ResponseWriter, r *http.Request, protocol string) (string, string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	sourceID := streamIDFromRequest(r)
	if err := (transcode.SourceRef{EngineID: "embedded", StreamID: sourceID, AppName: "live"}).Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid source stream")
		return "", "", false
	}
	if h.isInternalMediaStream != nil && h.isInternalMediaStream(sourceID) {
		writeError(w, http.StatusNotFound, "source stream not found")
		return "", "", false
	}
	token, err := auth.QueryToken(r.URL.RawQuery, "token")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid playback query")
		return "", "", false
	}
	if h.transcodePlaybackAuth == nil {
		writeError(w, http.StatusServiceUnavailable, "source playback authorization unavailable")
		return "", "", false
	}
	if err := h.transcodePlaybackAuth.CheckPlayback(protocol, sourceID, token); err != nil {
		writeError(w, http.StatusForbidden, "source playback is not authorized")
		return "", "", false
	}
	return sourceID, token, true
}

func (h *Handler) transcodeRTSPViewerURL(playback *resolvedDerivedPlayback, source, token string) (*url.URL, error) {
	viewerToken, err := h.transcodePlaybackAuth.DerivedRTSPToken(playback.OutputID, source, token)
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(playback.URL.URL)
	if err != nil || target.Scheme != "rtsp" || target.Host == "" {
		return nil, errDerivedPlaybackUnavailable
	}
	query := target.Query()
	query.Set("token", viewerToken)
	target.RawQuery = query.Encode()
	return target, nil
}
