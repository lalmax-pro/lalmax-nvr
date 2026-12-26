package homekit

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/third/hap"
)

type Controller struct {
	ID    string `json:"id"`
	Admin bool   `json:"admin"`
}

// Use the same opaque label in the controller list, audit log and revoke URL.
// HAP identifiers are supplied by the controller and may contain personal data.
func controllerID(name string) string {
	if name == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:8])
}

func (r record) controllers() ([]Controller, error) {
	out := make([]Controller, 0)
	for k, data := range r.Keys {
		if !strings.HasSuffix(k, ".pairing") {
			continue
		}
		var p hap.Pairing
		if json.Unmarshal(data, &p) != nil || p.Name == "" {
			return nil, ErrInvalid
		}
		out = append(out, Controller{ID: controllerID(p.Name), Admin: p.Permission == hap.PermissionAdmin})
	}
	slices.SortFunc(out, func(a, b Controller) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// Rebuild the listener from the committed record so no connection or live
// stream can outlast its authorization. Other controllers retain their keys.
func (m *Manager) Revoke(ctx context.Context, id string, confirmReset bool) error {
	var name string
	var reset bool
	err := m.update(ctx, func(r *record) error {
		var key string
		var otherAdmin bool
		for k, data := range r.Keys {
			if !strings.HasSuffix(k, ".pairing") {
				continue
			}
			var p hap.Pairing
			if json.Unmarshal(data, &p) != nil || p.Name == "" {
				return ErrInvalid
			}
			if controllerID(p.Name) == id {
				if key != "" {
					return ErrConflict
				}
				name, key = p.Name, k
				reset = p.Permission == hap.PermissionAdmin
			} else if p.Permission == hap.PermissionAdmin {
				otherAdmin = true
			}
		}
		if key == "" {
			return ErrMissing
		}
		reset = reset && !otherAdmin
		if reset {
			if !confirmReset {
				return ErrConflict
			}
			r.reset()
		} else {
			r.Keys = maps.Clone(r.Keys)
			delete(r.Keys, key)
		}
		return nil
	})
	if err != nil {
		m.audit.add("operation_failed", "", "")
		return err
	}
	m.audit.add("controller_removed", name, "")
	if reset {
		m.audit.add("reset", "", "")
	}
	return nil
}

type Event struct {
	Time       time.Time `json:"time"`
	Event      string    `json:"event"`
	Controller string    `json:"controller,omitempty"`
	StreamID   string    `json:"stream_id,omitempty"`
}

// HAP callbacks can run while the manager is waiting for a listener to stop.
// Keep their history independent of the manager and pairing store locks.
type activityLog struct {
	mu     sync.Mutex
	recent [100]Event
	next   int
	count  int
}

func (l *activityLog) add(event, controller, streamID string) {
	entry := Event{Time: time.Now().UTC(), Event: event, Controller: controllerID(controller), StreamID: streamID}
	l.mu.Lock()
	l.recent[l.next] = entry
	l.next = (l.next + 1) % len(l.recent)
	l.count = min(l.count+1, len(l.recent))
	l.mu.Unlock()
	slog.Info("HomeKit activity", "component", "homekit", "event", event, "controller", entry.Controller, "stream_id", streamID)
}

func (m *Manager) Events() []Event {
	l := &m.audit
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Event, l.count)
	for i := range out {
		out[i] = l.recent[(l.next+len(l.recent)-1-i)%len(l.recent)]
	}
	return out
}

func (l *activityLog) operation(event, streamID string, err error) error {
	if err != nil {
		l.add("operation_failed", "", "")
	} else {
		l.add(event, "", streamID)
	}
	return err
}
