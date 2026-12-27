package main

import (
	"context"
	"crypto/rand"
	"log/slog"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// A session spans the first real client joining until the last client leaves.
// Bridge workers never traverse the authenticated websocket join hook.
type meetAttendance struct {
	mu     sync.Mutex
	active map[string]*attendance
	db     *storage.DB
}
type attendance struct {
	storage.MeetHistory
	online            int
	write             sync.Mutex
	revision, written uint64
}

func (h *meetAttendance) join(key sfuinvite.Key, title string) func() {
	if h == nil || h.db == nil {
		return func() {}
	}
	h.mu.Lock()
	if h.active == nil {
		h.active = make(map[string]*attendance)
	}
	meeting := h.active[key.Generation]
	if meeting == nil {
		meeting = &attendance{MeetHistory: storage.MeetHistory{ID: rand.Text(), Title: title, RoomID: key.RoomID, StartedAt: time.Now().UnixMilli()}}
		h.active[key.Generation] = meeting
	}
	meeting.online++
	if meeting.online > meeting.Peak {
		meeting.Peak = meeting.online
		h.saveAndUnlock(meeting, true)
	} else {
		h.mu.Unlock()
	}
	return sync.OnceFunc(func() {
		h.mu.Lock()
		meeting.online--
		if meeting.online > 0 {
			h.mu.Unlock()
			return
		}
		delete(h.active, key.Generation)
		h.saveAndUnlock(meeting, false)
	})
}

// Serialize only writes for this attendance. A delayed checkpoint must never
// overwrite the final summary, even if goroutines acquire write out of order.
func (h *meetAttendance) saveAndUnlock(m *attendance, interrupted bool) {
	m.revision++
	rev, entry := m.revision, m.MeetHistory
	entry.Recordings = append([]storage.MeetSource(nil), entry.Recordings...)
	entry.Interrupted = interrupted
	entry.EndedAt = time.Now().UnixMilli()
	h.mu.Unlock()
	m.write.Lock()
	defer m.write.Unlock()
	if rev <= m.written {
		return
	}
	m.written = rev
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := h.db.SaveMeetHistory(ctx, entry); err != nil {
		slog.Warn("save Meet history", "error", err)
	}
}
func (h *meetAttendance) record(generation, stream, source string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if m := h.active[generation]; m != nil {
		m.Recordings = append(m.Recordings, storage.MeetSource{StreamID: stream, Source: source})
		h.saveAndUnlock(m, true)
		return
	}
	h.mu.Unlock()
}
func (a *nvrSFURoomAdmin) MeetHistoryPage(ctx context.Context, principal string, offset int) ([]storage.MeetHistory, error) {
	if err := a.authorize(ctx, principal); err != nil {
		return nil, err
	}
	return a.policy.app.db.MeetHistoryPage(ctx, offset)
}

func (a *nvrSFURoomAdmin) DeleteMeetHistory(ctx context.Context, principal, id string) error {
	if err := a.authorize(ctx, principal); err != nil {
		return err
	}
	return a.policy.app.db.DeleteMeetHistory(ctx, id)
}
