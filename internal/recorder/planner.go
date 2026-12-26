package recorder

import (
	"context"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// RecordingPlanner holds the desired recording state for every planned stream.
// It is refreshed from recording_plans and consulted by the camera manager and
// the recording scheduler. Manual requests last until released or process exit.
type RecordingPlanner struct {
	db storage.RecordingPlanRepository

	refreshMu sync.Mutex
	mu        sync.RWMutex
	events    map[string]bool
	enabled   map[string]bool
	desired   map[string]bool
	manual    map[string]bool
	modes     map[string]string
	loaded    bool
}

func NewRecordingPlanner(db storage.RecordingPlanRepository) *RecordingPlanner {
	return &RecordingPlanner{db: db, manual: make(map[string]bool)}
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
	enabled := make(map[string]bool, len(plans))
	modes := make(map[string]string, len(plans))
	for _, plan := range plans {
		enabled[plan.StreamID] = plan.Enabled
		modes[plan.StreamID] = plan.Mode
		if !plan.Enabled {
			modes[plan.StreamID] = storage.RecordingModeOff
		} else if plan.Mode == storage.RecordingModeEvent {
			events[plan.StreamID] = true
		}
	}

	p.mu.Lock()
	p.events = events
	p.enabled = enabled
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

// SetManualRecording adds or releases a continuous recording request without
// changing the persisted plan. The scheduler still enforces local camera pauses.
func (p *RecordingPlanner) SetManualRecording(streamID string, active bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.manual[streamID] == active {
		return false
	}
	if active {
		p.manual[streamID] = true
	} else {
		delete(p.manual, streamID)
	}
	return true
}

// Mode returns the effective recording mode (off for disabled plans).
// The bool is false if neither a plan nor a manual request exists.
func (p *RecordingPlanner) Mode(streamID string) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.manual[streamID] {
		return storage.RecordingModeContinuous, true
	}
	mode, ok := p.modes[streamID]
	return mode, ok
}

// ShouldRecord reports whether the stream should be recording right now.
// Manual requests are known even before the first plan refresh.
func (p *RecordingPlanner) ShouldRecord(streamID string) (record bool, known bool) {
	if p == nil {
		return false, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.manual[streamID] {
		return true, true
	}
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
	for id := range p.manual {
		out[id] = true
	}
	return out
}

// PlanEnabled reports the saved switch independently of the active schedule.
func (p *RecordingPlanner) PlanEnabled(streamID string) (enabled, loaded bool) {
	if p == nil {
		return false, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.enabled[streamID], p.loaded
}
