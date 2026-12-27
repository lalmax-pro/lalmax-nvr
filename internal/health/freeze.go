package health

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// cameraFreezeState tracks per-camera freeze detection state.
type cameraFreezeState struct {
	lastFrameTime atomic.Value // stores time.Time
	isRecording   atomic.Bool
	frozen        atomic.Bool
	freezeSince   time.Time
}

// FreezeDetector detects frozen video streams by monitoring frame timestamps.
// It operates in Layer 2.5 of the health monitoring system.
type FreezeDetector struct {
	mu              sync.Mutex
	freezeTimeout   time.Duration
	cameraOverrides map[string]time.Duration // per-camera freeze timeout overrides
	cameras         map[string]*cameraFreezeState
	resumed         chan struct{}
	eventHandler    func(cameraID string, event model.HealthEvent)
}

// NewFreezeDetector creates a new freeze detector.
func NewFreezeDetector(freezeTimeout time.Duration, handler func(string, model.HealthEvent)) *FreezeDetector {
	return &FreezeDetector{
		freezeTimeout:   freezeTimeout,
		cameraOverrides: make(map[string]time.Duration),
		cameras:         make(map[string]*cameraFreezeState),
		resumed:         make(chan struct{}, 1),
		eventHandler:    handler,
	}
}

// OnFrame returns a callback for the camera's StreamHub subscription.
// Keep storage and MQTT work off the frame delivery goroutine.
func (f *FreezeDetector) OnFrame(cameraID string) func(pts int64, au [][]byte) {
	f.mu.Lock()
	state := f.getOrCreateStateLocked(cameraID)
	f.mu.Unlock()
	return func(pts int64, au [][]byte) {
		state.lastFrameTime.Store(time.Now())
		if state.frozen.Load() {
			// One wakeup covers all cameras. Check reads their latest timestamps.
			select {
			case f.resumed <- struct{}{}:
			default:
			}
		}
	}
}

func (f *FreezeDetector) getOrCreateStateLocked(cameraID string) *cameraFreezeState {
	if _, ok := f.cameras[cameraID]; !ok {
		s := &cameraFreezeState{}
		s.lastFrameTime.Store(time.Now())
		f.cameras[cameraID] = s
	}
	return f.cameras[cameraID]
}

// SetRecording updates the recording state for a camera.
// When recording starts, the frame timer is reset to prevent false positives.
func (f *FreezeDetector) SetRecording(cameraID string, recording bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.getOrCreateStateLocked(cameraID)
	if state.isRecording.Swap(recording) != recording {
		state.frozen.Store(false)
		if recording {
			state.lastFrameTime.Store(time.Now())
		}
	}
}

// Check runs periodically to detect stalls and recoveries.
func (f *FreezeDetector) Check() {
	f.check(false)
}

// A recovery wakeup must not change the detection cadence of other cameras.
func (f *FreezeDetector) check(recoveryOnly bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := time.Now()
	for cameraID, state := range f.cameras {
		frozen := state.frozen.Load()
		if !state.isRecording.Load() || (recoveryOnly && !frozen) {
			continue
		}

		lastFrame, ok := state.lastFrameTime.Load().(time.Time)
		if !ok {
			continue
		}

		if frozen {
			if lastFrame.After(state.freezeSince) {
				f.recoverLocked(cameraID, state, lastFrame)
			}
			continue
		}

		elapsed := now.Sub(lastFrame)
		timeout := f.freezeTimeout
		if t, ok := f.cameraOverrides[cameraID]; ok && t > 0 {
			timeout = t
		}

		if elapsed > timeout {
			state.frozen.Store(true)
			// A frame could have arrived between the timestamp read and arming
			// the wakeup. In that case there is no longer a stall to report.
			if state.lastFrameTime.Load().(time.Time).After(lastFrame) {
				state.frozen.Store(false)
				continue
			}
			state.freezeSince = lastFrame
			meta, _ := json.Marshal(map[string]any{"frozen_for": elapsed.String()})
			f.eventHandler(cameraID, model.HealthEvent{
				CameraID:  cameraID,
				EventType: string(model.HealthEventFreezeDetected),
				Status:    string(model.HealthStatusError),
				Message:   "Video freeze detected",
				Metadata:  string(meta),
			})
		}
	}
}

// OnFrameReceived is called when a frame arrives after a freeze.
// It triggers a recovery event if the camera was in frozen state.
func (f *FreezeDetector) OnFrameReceived(cameraID string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	state, ok := f.cameras[cameraID]
	if !ok || !state.isRecording.Load() || !state.frozen.Load() {
		return
	}

	now := time.Now()
	state.lastFrameTime.Store(now)
	f.recoverLocked(cameraID, state, now)
}

func (f *FreezeDetector) recoverLocked(cameraID string, state *cameraFreezeState, receivedAt time.Time) {
	frozenDuration := receivedAt.Sub(state.freezeSince)
	state.frozen.Store(false)
	meta, _ := json.Marshal(map[string]any{"frozen_duration": frozenDuration.String()})
	f.eventHandler(cameraID, model.HealthEvent{
		CameraID:  cameraID,
		EventType: string(model.HealthEventFreezeRecovered),
		Status:    string(model.HealthStatusHealthy),
		Message:   "Video recovered from freeze",
		Metadata:  string(meta),
	})
}

// RemoveCamera removes tracking for a camera.
func (f *FreezeDetector) RemoveCamera(cameraID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.cameras, cameraID)
	delete(f.cameraOverrides, cameraID)
}

// SetCameraOverride sets the per-camera freeze timeout override.
func (f *FreezeDetector) SetCameraOverride(cameraID string, timeout time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cameraOverrides[cameraID] = timeout
}
