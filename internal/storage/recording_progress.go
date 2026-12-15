package storage

import (
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// RecordingProgress records observations, not a second source of binding truth.
// A stale generation may finish committing its own file but not overwrite a successor.
type RecordingProgress struct {
	SessionID     string     `json:"session_id"`
	MediaReady    bool       `json:"media_ready"`
	Generation    uint64     `json:"generation"`
	Route         string     `json:"route"`
	Phase         string     `json:"phase"`
	Audio         string     `json:"audio,omitempty"`
	Since         time.Time  `json:"since"`
	FirstIndexed  string     `json:"first_indexed,omitempty"`
	LastIndexedAt *time.Time `json:"last_indexed_at,omitempty"`
	LastGap       string     `json:"last_gap,omitempty"`
	GapAt         *time.Time `json:"gap_at,omitempty"`
}
type recordingKey struct{ camera, stream string }
type progressBook struct {
	sync.Mutex
	next    uint64
	writers map[string]*WriterObservation
	pending map[string]map[*WriterObservation]struct{}
	rows    map[recordingKey]RecordingProgress
}
type WriterObservation struct {
	session, route string
	book           *progressBook
	key            recordingKey
	generation     uint64
	retired        bool
	revision       string
	pinned         bool
}

func (m *Manager) BeginWriter(camera, stream, route string) *WriterObservation {
	if m == nil {
		return nil
	}
	b := &m.progress
	b.Lock()
	defer b.Unlock()
	if b.rows == nil {
		b.rows = make(map[recordingKey]RecordingProgress)
	}
	k := recordingKey{camera, stream}
	prev, ok := b.rows[k]
	if !ok && len(b.rows) >= 4096 {
		var oldest recordingKey
		var id uint64
		for key, r := range b.rows {
			if id == 0 || r.Generation < id {
				oldest, id = key, r.Generation
			}
		}
		delete(b.rows, oldest)
	}
	b.next++
	session := uuid.NewString()
	b.rows[k] = RecordingProgress{SessionID: session, Generation: b.next, Route: route, Phase: "probing", Since: time.Now(), LastGap: prev.LastGap, GapAt: prev.GapAt, LastIndexedAt: prev.LastIndexedAt}
	o := &WriterObservation{session: session, route: route, book: b, key: k, generation: b.next}
	if b.pending == nil {
		b.pending = make(map[string]map[*WriterObservation]struct{})
	}
	if b.pending[stream] == nil {
		b.pending[stream] = make(map[*WriterObservation]struct{})
	}
	b.pending[stream][o] = struct{}{}
	return o
}

// ExpectRevision pins the scheduled owner before any media arrives.
func (o *WriterObservation) ExpectRevision(revision string) *WriterObservation {
	if revision != "" {
		o.CheckRevision(revision)
	}
	return o
}

// CheckRevision pins legacy callers on first open, including an unbound stream.
// Subsequent opens must never silently adopt another binding generation.
func (o *WriterObservation) CheckRevision(revision string) bool {
	if o == nil {
		return true
	}
	o.book.Lock()
	defer o.book.Unlock()
	if !o.pinned {
		o.revision = revision
		o.pinned = true
	}
	return o.revision == revision
}

// Admit is the packet acceptance point shared by group, pull and RTSP
// writers. No filesystem or subscriber calls run under the registry lock.
// An older session may finish an accepted packet but cannot reclaim a lease.
func (o *WriterObservation) Admit() bool {
	if o == nil {
		return true
	}
	b := o.book
	b.Lock()
	defer b.Unlock()
	if o.retired {
		return false
	}
	if b.writers == nil {
		b.writers = make(map[string]*WriterObservation)
	}
	current := b.writers[o.key.stream]
	if current == o {
		return true
	}
	if current != nil {
		if current.generation > o.generation {
			o.retired = true
			return false
		}
		current.retired = true
	}
	// Fence even a delayed probe which has not yet seen its first keyframe.
	for candidate := range b.pending[o.key.stream] {
		if candidate.generation < o.generation {
			candidate.retired = true
			delete(b.pending[o.key.stream], candidate)
		}
	}
	b.writers[o.key.stream] = o
	return true
}

// Retired distinguishes permanently revoked leases from pending first frames.
func (o *WriterObservation) Retired() bool {
	if o == nil {
		return false
	}
	o.book.Lock()
	defer o.book.Unlock()
	return o.retired
}

func (o *WriterObservation) Owns() bool {
	if o == nil {
		return true
	}
	b := o.book
	b.Lock()
	defer b.Unlock()
	return !o.retired && b.writers[o.key.stream] == o
}

func (o *WriterObservation) Release() {
	if o == nil {
		return
	}
	b := o.book
	b.Lock()
	defer b.Unlock()
	o.retired = true
	delete(b.pending[o.key.stream], o)
	if len(b.pending[o.key.stream]) == 0 {
		delete(b.pending, o.key.stream)
	}
	if b.writers[o.key.stream] == o {
		delete(b.writers, o.key.stream)
	}
}

func (o *WriterObservation) Mark(phase, detail string) {
	if o == nil {
		return
	}
	b := o.book
	b.Lock()
	defer b.Unlock()
	r := b.rows[o.key]
	if r.Generation != o.generation {
		return
	}
	if phase == "gap" && detail == "input_ended" && (r.Phase == "gap" || r.Phase == "pending_index") {
		return
	}
	now := time.Now()
	switch phase {
	case "media_ready":
		r.MediaReady = true
	case "audio":
		r.Audio = detail
	case "indexed":
		if r.FirstIndexed == "" {
			r.FirstIndexed = detail
		}
		r.LastIndexedAt = &now
	default:
		if phase == "gap" || phase == "pending_index" {
			r.LastGap = detail
			r.GapAt = &now
		}
		if phase == "stopped" {
			r.MediaReady = false
		}
		r.Phase = phase
		r.Since = now
	}
	b.rows[o.key] = r
}
func (m *Manager) RecordingProgress(camera, stream string) *RecordingProgress {
	if m == nil {
		return nil
	}
	b := &m.progress
	b.Lock()
	defer b.Unlock()
	r, ok := b.rows[recordingKey{camera, stream}]
	if !ok {
		return nil
	}
	return &r
}

func (o *WriterObservation) Snapshot() *model.RecordingSource {
	if o == nil {
		return nil
	}
	return &model.RecordingSource{SessionID: o.session, WriterGeneration: o.generation, Route: o.route, Purpose: "original", Clock: "capture+sample_table", TailEstimated: true}
}
