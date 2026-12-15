package recorder

import (
	"context"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// RecordingPlanner holds the desired recording state for every planned stream.
// It is refreshed from recording_plans and consulted by the camera manager and
// the recording scheduler, so a stream is recorded only when a plan says so.
type RecordingPlanner struct {
	db storage.RecordingPlanRepository

	refreshMu sync.Mutex
	mu        sync.RWMutex
	events    map[string]bool
	desired   map[string]bool
	modes     map[string]string
	loaded    bool
}

func NewRecordingPlanner(db storage.RecordingPlanRepository) *RecordingPlanner {
	return &RecordingPlanner{db: db, desired: make(map[string]bool), modes: make(map[string]string)}
}

// Refresh reloads the desired recording state from recording plans.
func (p *RecordingPlanner) Refresh(ctx context.Context) error {
	if p == nil || p.db == nil {
		return nil
	}
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	plans, err := p.db.ListRecordingPlans(ctx)
	if err != nil {
		return err
	}
	desired := storage.EvaluateRecordingPlans(plans, time.Now())
	events := make(map[string]bool)
	modes := make(map[string]string, len(plans))
	for _, plan := range plans {
		modes[plan.StreamID] = plan.Mode
		if !plan.Enabled {
			modes[plan.StreamID] = storage.RecordingModeOff
		} else if plan.Mode == storage.RecordingModeEvent {
			events[plan.StreamID] = true
		}
	}

	p.mu.Lock()
	p.events = events
	p.desired = desired
	p.modes = modes
	p.loaded = true
	p.mu.Unlock()
	return nil
}

// EventAllowed distinguishes an unloaded planner from a disabled or deleted plan.
func (p *RecordingPlanner) EventAllowed(id string) (allowed, loaded bool) {
	if p == nil {
		return false, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.events[id], p.loaded
}

// Mode returns the effective recording mode (off for disabled plans).
// The bool is false when no plan exists for it.
func (p *RecordingPlanner) Mode(streamID string) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	mode, ok := p.modes[streamID]
	return mode, ok
}

// ShouldRecord reports whether the stream should be recording right now.
// The second result is false when no plan state has been loaded yet.
func (p *RecordingPlanner) ShouldRecord(streamID string) (record bool, known bool) {
	if p == nil {
		return false, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.loaded {
		return false, false
	}
	return p.desired[streamID], true
}

// Desired returns a copy of the current desired state.
func (p *RecordingPlanner) Desired() map[string]bool {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]bool, len(p.desired))
	for k, v := range p.desired {
		out[k] = v
	}
	return out
}
