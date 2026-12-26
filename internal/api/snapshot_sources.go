package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
)

const (
	previewTTL     = 3 * time.Second
	maxKeyframeAge = 10 * time.Second
)

var errSnapshotUnavailable = errors.New("snapshot unavailable")

func validSnapshotURL(raw string, endpoints ...string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	for _, endpoint := range endpoints {
		if cam, err := url.Parse(endpoint); err == nil && strings.EqualFold(cam.Hostname(), u.Hostname()) {
			return true
		}
	}
	return false
}

func snapshotOptions(r *http.Request, defaultSource string) (string, snapshot.Size, error) {
	q := r.URL.Query()
	source := q.Get("source")
	if source == "" {
		source = defaultSource
	}
	var size snapshot.Size
	if !config.ValidSnapshotSource(source) {
		return "", size, errors.New("invalid snapshot source")
	}
	for key, dst := range map[string]*int{"width": &size.Width, "height": &size.Height} {
		if q.Has(key) {
			n, err := strconv.Atoi(q.Get(key))
			if err != nil || n < 1 || n > 4096 {
				return "", size, fmt.Errorf("%s must be between 1 and 4096", key)
			}
			*dst = n
		}
	}
	return source, size, nil
}

// Keep credentials out of cache keys and distinguish edits, reconnects and renditions.
func previewKey(size snapshot.Size, fields ...string) string {
	return fmt.Sprintf("%dx%d/%x", size.Width, size.Height, sha256.Sum256([]byte(fmt.Sprintf("%q", fields))))
}

type keyframeReader interface {
	SnapshotKeyframe(appName, streamID string, maxAge time.Duration) (media.Keyframe, error)
}

func (h *Handler) keyframePreview(ctx context.Context, app, id string, size snapshot.Size) ([]byte, error) {
	reader, ok := h.mediaEngine.(keyframeReader)
	if !ok || id == "" {
		return nil, errSnapshotUnavailable
	}
	if app == "" {
		app = "live"
	}
	frame, err := reader.SnapshotKeyframe(app, id, maxKeyframeAge)
	if err != nil {
		return nil, err
	}
	ffmpeg, err := h.resolveSnapshotFFmpegPath()
	if err != nil {
		return nil, err
	}
	// Recheck the exact frame's age after queueing or encoding.
	key := previewKey(size, "frame", app, id, frame.Generation, strconv.FormatInt(frame.ReceivedAt.UnixNano(), 10))
	data, err := h.captures.Get(ctx, key, previewTTL, func(ctx context.Context) ([]byte, error) {
		return snapshot.FromKeyframe(ctx, ffmpeg, frame.Codec, frame.Data, size)
	})
	if time.Since(frame.ReceivedAt) > maxKeyframeAge {
		return nil, errSnapshotUnavailable
	}
	return data, err
}

func (h *Handler) streamPreview(ctx context.Context, app, id, revision string, size snapshot.Size) ([]byte, error) {
	if h.mediaEngine == nil || id == "" {
		return nil, errSnapshotUnavailable
	}
	ffmpeg, err := h.resolveSnapshotFFmpegPath()
	if err != nil {
		return nil, err
	}
	token := ""
	if h.config != nil {
		token = h.config.Auth.PlaybackTokens[id]
	}
	for _, proto := range []string{"rtsp", "flv"} {
		play, err := h.mediaEngine.BuildPlayURL(ctx, media.PlayURLRequest{StreamID: id, AppName: app, Protocol: proto, Token: token})
		if err != nil || play == nil || play.URL == "" {
			continue
		}
		data, err := h.capturePlayback(ctx, ffmpeg, play.URL, revision, size)
		if err == nil {
			return data, nil
		}
	}
	return nil, errSnapshotUnavailable
}

func (h *Handler) capturePlayback(ctx context.Context, ffmpeg, raw, revision string, size snapshot.Size) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errSnapshotUnavailable
	}
	if u.Scheme == "rtsp" && h.config != nil && h.config.Media.RTSPAuthEnable {
		u.User = url.UserPassword(h.config.Media.RTSPUsername, h.config.Media.RTSPPassword)
	}
	return h.captures.Get(ctx, previewKey(size, "stream", revision, u.String()), previewTTL, func(ctx context.Context) ([]byte, error) {
		return snapshot.FromStream(ctx, ffmpeg, u.String(), size)
	})
}

func (h *Handler) cameraPreview(ctx context.Context, cam config.CameraConfig, source string, size snapshot.Size) ([]byte, string, error) {
	id := strings.TrimSpace(cam.StreamID)
	if id == "" {
		id = h.cameraIngestStreamID(ctx, cam.ID)
	}
	if id == "" {
		id = config.IngestStreamID(cam)
	}
	choices := []string{source}
	if source == "" || source == "auto" {
		choices = []string{"keyframe", "url", "onvif", "stream"}
	}
	for _, choice := range choices {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		var data []byte
		var err error
		switch choice {
		case "keyframe":
			data, err = h.keyframePreview(ctx, "live", id, size)
		case "url", "onvif":
			ttl := previewTTL
			if source == "" && size == (snapshot.Size{}) {
				// Legacy clients also use this entry as a marked stale fallback.
				if cached, ok := h.getCachedSnapshot(cam.ID, snapshotCacheTTL); ok {
					return cached, "cache", nil
				}
				ttl = 0
			}
			data, err = h.devicePreview(ctx, cam, choice, size, ttl)
		case "substream":
			if h.camMgr == nil || !h.camMgr.HasSubStream(cam.ID) {
				continue
			}
			sub := media.SubStreamID(id)
			data, err = h.keyframePreview(ctx, "live", sub, size)
			if err != nil {
				if h.camMgr.EnsureSubStream(ctx, cam.ID) != nil {
					continue
				}
				data, err = h.streamPreview(ctx, "live", sub, cam.BindingRevision, size)
			}
		case "stream":
			data, err = h.streamPreview(ctx, "live", id, cam.BindingRevision, size)
		default:
			continue
		}
		if err == nil {
			return data, choice, nil
		}
	}
	return nil, "", errSnapshotUnavailable
}

func (h *Handler) devicePreview(ctx context.Context, cam config.CameraConfig, source string, size snapshot.Size, ttl time.Duration) ([]byte, error) {
	raw := cam.SnapshotURL
	if raw == "" && (cam.Protocol == "http_jpeg" || cam.Protocol == "http" && (cam.Encoding == "" || cam.Encoding == "jpeg")) {
		raw = cam.URL
	}
	if source == "url" && raw == "" || source == "onvif" && (cam.ONVIFEndpoint == "" || h.camMgr == nil) {
		return nil, errSnapshotUnavailable
	}
	key := previewKey(size, source, cam.ID, cam.BindingRevision, cam.URL, raw, cam.ONVIFEndpoint, cam.ProfileToken, cam.Username, cam.Password)
	return h.captures.Get(ctx, key, ttl, func(ctx context.Context) ([]byte, error) {
		var data []byte
		var err error
		if source == "url" {
			username, password := cam.Username, cam.Password
			if !validSnapshotURL(raw, cam.URL, cam.ONVIFEndpoint) {
				username, password = "", ""
			}
			data, err = fetchRemoteSnapshot(ctx, raw, username, password)
		} else {
			data, err = h.fetchONVIFSnapshot(ctx, cam.ID, &cam)
		}
		if err != nil {
			return nil, err
		}
		return snapshot.FromImage(data, size)
	})
}
