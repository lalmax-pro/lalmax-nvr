package recorder

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

var eventLogger = slog.Default().With("component", "event-recording")

// EventManager holds active event-recording sessions and drives Pause/Resume.
type EventManager struct {
	resume      func(ctx context.Context, cameraID string) error
	pause       func(ctx context.Context, cameraID string) error
	isEventMode func(cameraID string) bool
	postRoll    time.Duration
	maxDur      time.Duration

	mu       sync.Mutex
	sessions map[string]*eventSession
}

type eventSession struct {
	source    string
	startedAt time.Time
	expiresAt time.Time
	timer     *time.Timer
}

// SetControls replaces the start/stop callbacks. Used once record tasks exist.
func (m *EventManager) SetControls(resume, pause func(ctx context.Context, cameraID string) error) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.resume = resume
	m.pause = pause
	m.mu.Unlock()
}

func NewEventManager(postRoll, maxDur time.Duration, resume, pause func(ctx context.Context, cameraID string) error, isEventMode func(cameraID string) bool) *EventManager {
	if postRoll <= 0 {
		postRoll = 30 * time.Second
	}
	if maxDur <= 0 {
		maxDur = 5 * time.Minute
	}
	return &EventManager{
		resume:      resume,
		pause:       pause,
		isEventMode: isEventMode,
		postRoll:    postRoll,
		maxDur:      maxDur,
		sessions:    make(map[string]*eventSession),
	}
}

// IsActive reports whether cameraID currently has an event recording window.
func (m *EventManager) IsActive(cameraID string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[cameraID]
	return ok && time.Now().Before(sess.expiresAt)
}

// Trigger starts or extends an event recording window.
func (m *EventManager) Trigger(cameraID, source string) {
	if m == nil || cameraID == "" {
		return
	}
	if m.isEventMode != nil && !m.isEventMode(cameraID) {
		return
	}
	now := time.Now()
	m.mu.Lock()
	sess := &eventSession{source: source, startedAt: now}
	if old := m.sessions[cameraID]; old != nil {
		sess.startedAt = old.startedAt
		if old.timer != nil {
			old.timer.Stop()
		}
	}
	m.sessions[cameraID] = sess
	deadline := now.Add(m.postRoll)
	maxEnd := sess.startedAt.Add(m.maxDur)
	if deadline.After(maxEnd) {
		deadline = maxEnd
	}
	sess.expiresAt = deadline
	delay := time.Until(deadline)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	// A dispatched timeout can outlive Stop. Only expire its own window.
	sess.timer = time.AfterFunc(delay, func() { m.expire(cameraID, "timeout", sess) })
	resume := m.resume
	m.mu.Unlock()

	if resume != nil {
		if err := resume(context.Background(), cameraID); err != nil {
			eventLogger.Debug("event resume failed", "camera_id", cameraID, "error", err)
		}
	}
	eventLogger.Info("event recording triggered", "camera_id", cameraID, "source", source)
}

// End closes the event window and pauses recording.
func (m *EventManager) End(cameraID, reason string) {
	m.expire(cameraID, reason, nil)
}

func (m *EventManager) expire(cameraID, reason string, expected *eventSession) {
	if m == nil || cameraID == "" {
		return
	}
	m.mu.Lock()
	sess, ok := m.sessions[cameraID]
	if expected != nil && sess != expected {
		m.mu.Unlock()
		return
	}
	pause := m.pause
	if ok {
		if sess.timer != nil {
			sess.timer.Stop()
		}
		delete(m.sessions, cameraID)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	if pause != nil {
		if err := pause(context.Background(), cameraID); err != nil {
			eventLogger.Debug("event pause failed", "camera_id", cameraID, "error", err)
		}
	}
	eventLogger.Info("event recording ended", "camera_id", cameraID, "reason", reason)
}

// Stop cancels all sessions without pausing (used on shutdown).
func (m *EventManager) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, sess := range m.sessions {
		if sess.timer != nil {
			sess.timer.Stop()
		}
		delete(m.sessions, id)
	}
}
