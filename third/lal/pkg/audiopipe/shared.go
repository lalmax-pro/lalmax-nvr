package audiopipe

import (
	"bytes"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// Stream is one publisher and one fixed conversion profile. Frames, including
// those retained by a GOP snapshot, share immutable output on the source clock.
// Ingest never waits for a decoder, encoder, subscriber or network write.
type Stream struct {
	input   sync.Mutex
	axis    Timeline
	origin  time.Duration
	count   uint64
	ended   bool
	ready   chan struct{}
	replay  weak.Pointer[Frame]
	history [512]*Frame // bounded lookahead for asynchronous readers and MP4 cuts

	codec     sync.Mutex
	asc       []byte
	muLaw     bool
	aac       *G711ToAAC
	opus      AACToOpus
	processed atomic.Uint64
	users     int
	idle      *time.Timer
	tail      []Packet
	tailErr   error
	counts    Stats // mutated under codec
	statsMu   sync.Mutex
	published Stats
}

// Stats counts source frames once regardless of the number of readers.
// Readers include recording and packaging consumers, not just players.
type Stats struct {
	OutputCodec   string `json:"output_codec"`
	Encoders      int    `json:"encoders"`
	Readers       int    `json:"readers"`
	Starts        uint64 `json:"starts"`
	Errors        uint64 `json:"errors"`
	PaddedFrames  uint64 `json:"padded_frames"`
	TrimmedFrames uint64 `json:"trimmed_frames"`
	DroppedFrames uint64 `json:"dropped_frames"`
}

// Snapshot never waits on encoding or holds up ingest during GOP replay.
func (s *Stream) Snapshot() Stats {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	return s.published
}

func (s *Stream) publishStats() {
	s.counts.Readers = s.users
	s.counts.Encoders = 0
	if s.aac != nil || s.opus.enc != nil {
		s.counts.Encoders = 1
	}
	s.counts.OutputCodec = "AAC"
	if s.asc != nil {
		s.counts.OutputCodec = "Opus"
	}
	s.statsMu.Lock()
	s.published = s.counts
	s.statsMu.Unlock()
}

func NewG711Stream(muLaw bool) *Stream { return &Stream{muLaw: muLaw} }
func NewAACStream(asc []byte) *Stream  { return &Stream{asc: bytes.Clone(asc)} }

type Frame struct {
	stream   *Stream
	seq      uint64
	previous weak.Pointer[Frame] // older frames still held by a GOP snapshot
	pts, end time.Duration
	// Protected by stream.codec. Once processed, output is never changed.
	raw     []byte
	packets []Packet
	err     error
	reset   bool
}

func (f *Frame) PTS() time.Duration { return f.pts }

// MarkReplay announces a snapshot before its subscriber can be scheduled.
// Weak links let an outstanding GOP outlive the ring without pinning old
// publishers or growing the input history when no reader needs it.
func (f *Frame) MarkReplay() {
	s := f.stream
	s.input.Lock()
	defer s.input.Unlock()
	done := s.processed.Load()
	if f.seq <= done {
		return
	}
	if first := s.replay.Value(); first == nil || first.seq <= done || first.seq > f.seq {
		s.replay = weak.Make(f)
	}
}

func (s *Stream) Push(ms uint32, raw []byte) *Frame {
	s.input.Lock()
	defer s.input.Unlock()
	if s.ended {
		return nil
	}
	if s.count == 0 {
		s.origin = time.Duration(ms) * time.Millisecond
	}
	s.count++
	pts := s.origin + s.axis.Relative(ms)
	f := &Frame{stream: s, seq: s.count, pts: pts, end: pts + time.Duration(len(raw))*time.Second/8000}
	if len(raw) == 0 || len(raw) > 8192 {
		f.err = ErrDiscontinuity
	} else {
		f.raw = bytes.Clone(raw)
	}
	slot := f.seq % uint64(len(s.history))
	if old := s.history[slot]; old != nil && old.seq > s.processed.Load() {
		// Only the oldest resident frame needs a link beyond the ring.
		s.history[(slot+1)%uint64(len(s.history))].previous = weak.Make(old)
	}
	s.history[slot] = f
	s.notify()
	return f
}

func (s *Stream) notify() {
	if s.ready != nil {
		close(s.ready)
		s.ready = nil
	}
}

func (s *Stream) End() {
	s.input.Lock()
	s.ended = true
	s.notify()
	s.input.Unlock()
	s.codec.Lock()
	if s.users == 0 {
		s.release()
		s.publishStats()
	}
	s.codec.Unlock()
}

func (s *Stream) release() {
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if s.aac != nil {
		s.aac.Close()
		s.aac = nil
	}
	s.opus.Close()
}

// Reader belongs to a single output. Closing it cannot flush other outputs.
type Reader struct {
	last          *Frame
	start         time.Duration
	discontinuity bool
	joined        bool
}

func (r *Reader) Close() {
	if r.last == nil {
		return
	}
	s := r.last.stream
	*r = Reader{}
	s.codec.Lock()
	defer s.codec.Unlock()
	s.users--
	defer s.publishStats()
	if s.users != 0 {
		return
	}
	s.input.Lock()
	ended := s.ended
	s.input.Unlock()
	if ended {
		s.release()
		return
	}
	// Absorb rapid reconnects and adjacent recording segments.
	var timer *time.Timer
	timer = time.AfterFunc(2*time.Second, func() {
		s.codec.Lock()
		defer s.codec.Unlock()
		if s.idle == timer {
			s.release()
			s.publishStats()
		}
	})
	s.idle = timer
}

func (r *Reader) Read(f *Frame) ([]Packet, error) {
	s := f.stream
	if r.last != nil && r.last.stream != s {
		r.Close()
	}
	s.codec.Lock()
	defer s.codec.Unlock()
	first := r.last == nil
	if first {
		s.users++
		if s.idle != nil {
			s.idle.Stop()
			s.idle = nil
		}
		r.start = f.pts
	} else if f.seq <= r.last.seq {
		return nil, nil
	}
	r.last = f
	if done := s.processed.Load(); f.seq > done {
		s.encodeThrough(f, done)
		s.publishStats()
	} else if first {
		s.publishStats()
	}
	r.discontinuity = f.reset && !first
	if f.reset {
		r.start = f.pts
	}
	return r.trim(f.packets), f.err
}

// Discontinuity reports a source clock jump requiring a new recording segment.
func (r *Reader) Discontinuity() bool { return r.discontinuity }

func (r *Reader) trim(p []Packet) []Packet {
	if r.joined {
		return p
	}
	for len(p) > 0 && p[0].PTS < r.start {
		p = p[1:]
	}
	r.joined = len(p) > 0
	return p
}

// encodeThrough runs under codec. Include retained predecessors on the first
// read too: another goroutine may already hold a snapshot of the previous GOP.
// Copy the pointers while holding input so a concurrent ring wrap cannot
// replace a pending frame. Never hold input while running a codec.
func (s *Stream) encodeThrough(f *Frame, done uint64) {
	if f.seq > done+1 {
		s.input.Lock()
		first := done + 1
		limit := uint64(len(s.history))
		oldest := uint64(1)
		if s.count >= limit {
			oldest = s.count - limit + 1
		}
		// On a cold start prefer the earliest announced GOP. Standalone readers
		// without a GOP cache can replay up to the retained input window.
		if anchor := s.replay.Value(); anchor != nil && anchor.seq > done && anchor.seq <= f.seq {
			if s.aac == nil && s.opus.enc == nil || first < oldest {
				first = anchor.seq
			}
		} else {
			first = max(first, oldest)
		}
		var pending []*Frame
		for prev := f; prev.seq > first; {
			if prev.seq > oldest {
				prev = s.history[(prev.seq-1)%limit]
			} else {
				prev = prev.previous.Value()
			}
			if prev == nil {
				break
			}
			pending = append(pending, prev)
		}
		s.input.Unlock()
		if f.seq-done-1 > uint64(len(pending)) {
			s.release()
		}
		for i := len(pending) - 1; i >= 0; i-- {
			s.encode(pending[i])
		}
	}
	s.encode(f)
}

func (s *Stream) encode(f *Frame) {
	s.processed.Store(f.seq)
	if f.err != nil {
		s.counts.Errors++
		return
	}
	if s.asc != nil {
		before := s.opus.enc
		f.packets, f.err = s.opus.Push(f.pts, s.asc, f.raw)
		if s.opus.enc != nil && s.opus.enc != before {
			s.counts.Starts++
		}
	} else {
		before := s.aac
		if s.aac == nil {
			s.aac, f.err = NewG711ToAAC(s.muLaw, 8000)
		}
		if f.err == nil {
			f.packets, f.err = s.aac.Push(f.pts, f.raw)
		}
		if f.err == ErrDiscontinuity {
			f.reset = true
			s.release()
			// Keep the first sample of the new clock for live consumers.
			s.aac, f.err = NewG711ToAAC(s.muLaw, 8000)
			if f.err == nil {
				f.packets, f.err = s.aac.Push(f.pts, f.raw)
			}
		}
		if s.aac != nil && s.aac != before {
			s.counts.Starts++
		}
		if f.err != nil {
			s.release()
		} else {
			if s.aac.padded {
				s.counts.PaddedFrames++
			}
			if s.aac.trimmed == len(f.raw) {
				s.counts.DroppedFrames++
			} else if s.aac.trimmed > 0 {
				s.counts.TrimmedFrames++
			}
		}
	}
	if f.err != nil {
		s.counts.Errors++
	}
	f.raw = nil
}

// Finish returns the same delayed AAC packets to all outputs at source EOF.
// At a recording cut, look ahead only until this segment's last sample is
// covered. The next segment skips packets that start before its first frame.
func (r *Reader) Finish(recording bool) ([]Packet, error) {
	if r.last == nil {
		return nil, nil
	}
	s := r.last.stream
	end := r.last.end
	var out []Packet
	deadline := time.Now().Add(150 * time.Millisecond)
	for {
		s.input.Lock()
		eof := s.ended && r.last.seq == s.count
		var next *Frame
		var ready chan struct{}
		if recording && !eof {
			if r.last.seq < s.count {
				next = s.history[(r.last.seq+1)%uint64(len(s.history))]
			} else {
				if s.ready == nil {
					s.ready = make(chan struct{})
				}
				ready = s.ready
			}
		}
		s.input.Unlock()
		var packets []Packet
		var err error
		if eof {
			s.codec.Lock()
			if s.aac != nil {
				s.tail, s.tailErr = s.aac.Finish()
				if s.tailErr != nil {
					s.counts.Errors++
				}
				s.aac = nil
				s.publishStats()
			}
			packets, err = r.trim(s.tail), s.tailErr
			s.codec.Unlock()
		} else if ready != nil {
			select {
			case <-ready:
				continue
			case <-time.After(time.Until(deadline)):
				return out, nil
			}
		} else if next != nil && next.seq == r.last.seq+1 && time.Now().Before(deadline) {
			packets, err = r.Read(next)
		} else {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		for _, p := range packets {
			if recording && p.PTS >= end {
				return out, nil
			}
			out = append(out, p)
			if recording && p.PTS+sampleTime(int64(p.Samples))+time.Nanosecond >= end {
				return out, nil
			}
		}
		if eof {
			return out, nil
		}
	}
}
