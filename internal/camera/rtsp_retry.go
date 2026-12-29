package camera

import (
	"context"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
)

func managedRTSPRetry(cam config.CameraConfig) bool {
	return cam.PullRetryNum < 0 && (cam.Protocol == "rtsp" || cam.Protocol == "onvif")
}

// A relay may disappear without a usable stop hook (the upstream path can
// differ from the local stream name). Only retry sessions we actually started.
func (cm *CameraManager) reconcileRTSPPulls(parent context.Context) {
	cm.mu.RLock()
	engine := cm.mediaEngine
	var candidates []config.CameraConfig
	for _, cam := range cm.cfg.Cameras {
		if cam.Enabled && managedRTSPRetry(cam) {
			candidates = append(candidates, cam)
		}
	}
	cm.mu.RUnlock()
	if engine == nil || len(candidates) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	streams, err := engine.ListStreams(ctx)
	if err != nil {
		return // Unknown publisher state must not initiate a second pull.
	}
	active := make(map[string]bool, len(streams))
	for _, s := range streams {
		if s.Active || s.Publisher != nil {
			active[s.StreamID] = true
		}
	}
	for _, cam := range candidates {
		if ctx.Err() != nil {
			return
		}
		stream := cm.ingestStreamID(cam)
		if active[stream] {
			continue
		}
		lk := cm.cameraLock(cam.ID)
		if !lk.TryLock() {
			continue
		}
		cm.retryRTSPHeld(ctx, cam, stream)
		lk.Unlock()
	}
}

func (cm *CameraManager) retryRTSPHeld(ctx context.Context, observed config.CameraConfig, stream string) {
	cam := cm.GetCameraConfig(observed.ID)
	if cam == nil || !cam.Enabled || !managedRTSPRetry(*cam) ||
		cam.BindingRevision != observed.BindingRevision || cm.ingestStreamID(*cam) != stream {
		return
	}
	// StopCamera removes this entry even when the publisher already vanished.
	if _, owned := cm.pullSessions.Load([2]string{cam.ID, stream}); !owned {
		return
	}
	current, err := cm.mediaEngine.GetStream(ctx, stream)
	if err != nil || (current != nil && (current.Active || current.Publisher != nil)) || ctx.Err() != nil {
		return
	}
	if cm.metrics != nil {
		cm.metrics.CameraReconnectAttemptsTotal.WithLabelValues(cam.ID).Inc()
	}
	if err := cm.startMediaPullLocked(ctx, *cam); err != nil {
		logger.Warn("camera pull retry failed", "camera_id", cam.ID, "stream_id", stream)
	}
}
