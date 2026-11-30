package api

import (
	"context"
	"fmt"
	"net/url"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// Resolve a selected output while keeping the publication's source identity.
// No task is started by catalog polling; unavailable selected output stays offline.
func (h *Handler) homeAssistantVariant(ctx context.Context, cfg storage.HomeAssistantSettings, p storage.HomeAssistantPublication) (string, media.StreamInfo, error) {
	playback, err := h.resolveDerivedPlayback(ctx, p.StreamID, p.TranscodeJobID, "rtsp")
	if err != nil {
		return "", media.StreamInfo{}, fmt.Errorf("derived RTSP unavailable: %w", err)
	}
	if h.transcodePlaybackAuth == nil {
		return "", media.StreamInfo{}, fmt.Errorf("source playback authorization unavailable")
	}
	u, err := h.transcodeRTSPViewerURL(playback, p.StreamID, h.homeAssistantSourceToken(p.StreamID))
	if err != nil {
		return "", media.StreamInfo{}, fmt.Errorf("derived RTSP viewer credential unavailable: %w", err)
	}
	if cfg.RTSPBaseURL != "" {
		base, err := url.Parse(cfg.RTSPBaseURL)
		if err != nil {
			return "", media.StreamInfo{}, err
		}
		u.Host = base.Host
	}
	u.User = nil
	u.Fragment = ""
	return u.String(), *playback.Stream, nil
}

// HA already authorizes access through the source's publication. Use the
// same server-side source credential as original playback for that publication.
func (h *Handler) homeAssistantSourceToken(sourceID string) string {
	if h.config == nil {
		return ""
	}
	return h.config.Auth.PlaybackTokens[sourceID]
}
