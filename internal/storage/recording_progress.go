package storage

import (
	"sync"
	"time"
)

// RecordingProgress records observations, not a second source of binding truth.
// A stale generation may finish committing its own file but not overwrite a successor.
type RecordingProgress struct {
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
	next uint64
	rows map[recordingKey]RecordingProgress
}
type WriterObservation struct {
	book       *progressBook
	key        recordingKey
	generation uint64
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
	b.rows[k] = RecordingProgress{Generation: b.next, Route: route, Phase: "probing", Since: time.Now(), LastGap: prev.LastGap, GapAt: prev.GapAt, LastIndexedAt: prev.LastIndexedAt}
	return &WriterObservation{b, k, b.next}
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
