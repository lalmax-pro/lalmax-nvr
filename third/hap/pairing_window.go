package hap

import (
	"sync"
	"time"
)

const (
	pairingDuration = 5 * time.Minute
	maxFailures     = 5
)

// PairingWindow belongs to the bridge, not to a connection or listener.
// Its zero value is closed. Opening an active window never extends it.
type PairingWindow struct {
	mu                 sync.Mutex
	until, lockedUntil time.Time
	generation         uint64
	failures           []time.Time
}

func (w *PairingWindow) Open() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if now.Before(w.lockedUntil) {
		return time.Time{}, false
	}
	if !now.Before(w.until) {
		w.generation++
		w.until = now.Add(pairingDuration)
	}
	return w.until, true
}

func (w *PairingWindow) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.until = time.Time{}
}

func (w *PairingWindow) Status() (until, lockedUntil time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if now.Before(w.until) {
		until = w.until
	}
	if now.Before(w.lockedUntil) {
		lockedUntil = w.lockedUntil
	}
	return
}

// Called under the window lock. Keep failures across close/open cycles.
func (w *PairingWindow) failed(now time.Time) bool {
	for len(w.failures) > 0 && !w.failures[0].After(now.Add(-pairingDuration)) {
		w.failures = w.failures[1:]
	}
	w.failures = append(w.failures, now)
	if len(w.failures) < maxFailures {
		return false
	}
	w.failures = nil
	w.until = time.Time{}
	w.lockedUntil = now.Add(pairingDuration)
	return true
}
