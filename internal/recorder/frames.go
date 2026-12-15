package recorder

import (
	"context"
	"strings"
	"time"
)

func runFrameWatchdog(ctx context.Context, timeout time.Duration, alive <-chan struct{}, stop <-chan struct{}, done chan struct{}, onTimeout func()) {
	defer close(done)
	if timeout <= 0 {
		timeout = defaultFrameWatchdogTimeout
	}
	watchdog := time.NewTimer(timeout)
	defer watchdog.Stop()
	for {
		select {
		case <-alive:
			if !watchdog.Stop() {
				select {
				case <-watchdog.C:
				default:
				}
			}
			watchdog.Reset(timeout)
		case <-watchdog.C:
			onTimeout()
			return
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// streamIDOrCameraID is the stream a recording belongs to.
// Camera-backed recorders fall back to the camera ID.
func streamIDOrCameraID(streamID, cameraID string) string {
	if s := strings.TrimSpace(streamID); s != "" {
		return s
	}
	return cameraID
}

// Do not let video packets keep a stalled mandatory audio track alive.
// Both timers belong to this generation; stop joins it before reconnecting.
func watchRTSP(ctx context.Context, timeout time.Duration, video, audio, stop <-chan struct{}, done chan struct{}, required bool, paused func() bool, fail func(string)) {
	defer close(done)
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var noAudio <-chan time.Time
	var timer *time.Timer
	if required {
		timer = time.NewTimer(12 * time.Second)
		defer timer.Stop()
		noAudio = timer.C
	} else {
		audio = nil
	}
	for {
		select {
		case <-audio:
			timer.Reset(3 * time.Second)
		case <-noAudio:
			if paused() {
				timer.Reset(12 * time.Second)
				continue
			}
			fail("audio_stalled")
			return
		case <-video:
			deadline.Reset(timeout)
		case <-deadline.C:
			fail("video_stalled")
			return
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
	}
}
