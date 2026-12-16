package audiopipe

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestSharedReplayAndRotation(t *testing.T) {
	s := NewG711Stream(false)
	var frames []*Frame
	start := uint32(math.MaxUint32 - 499)
	for i := 0; i < 100; i++ {
		frames = append(frames, s.Push(start+uint32(20*i), make([]byte, 160)))
	}
	if s.aac != nil {
		t.Fatal("encoded with no consumer")
	}
	s.End()
	collect := func(fs []*Frame, record bool) []Packet {
		var r Reader
		defer r.Close()
		var got []Packet
		for _, f := range fs {
			p, err := r.Read(f)
			if err != nil {
				t.Error(err)
				return nil
			}
			got = append(got, p...)
		}
		tail, err := r.Finish(record)
		if err != nil {
			t.Error(err)
		}
		return append(got, tail...)
	}
	var wg sync.WaitGroup
	outputs := make([][]Packet, 8)
	for i := range outputs {
		wg.Add(1)
		go func() { defer wg.Done(); outputs[i] = collect(frames, false) }()
	}
	wg.Wait()
	all := outputs[0]
	if len(all) != 94 {
		t.Fatalf("packets %d", len(all))
	}
	outputs = append(outputs, append(collect(frames[:50], true), collect(frames[50:], true)...))
	for _, out := range outputs {
		if len(out) != len(all) {
			t.Fatalf("cut lost or duplicated a packet: %d", len(out))
		}
		for i, p := range out {
			if &p.Data[0] != &all[i].Data[0] || p.PTS != time.Duration(start)*time.Millisecond+sampleTime(int64(i)*1024) {
				t.Fatalf("packet %d re-encoded or moved", i)
			}
		}
	}
	if s.users != 0 || s.aac != nil {
		t.Fatal("encoder leaked at EOF")
	}
}

func TestSharedIdleRejoinAndJump(t *testing.T) {
	s := NewG711Stream(true)
	var r Reader
	push := func(ms uint32) *Frame { return s.Push(ms, make([]byte, 160)) }
	first := push(1000)
	r.Read(first)
	enc := s.aac
	r.Close()
	if s.idle == nil || enc == nil {
		t.Fatal("expected delayed release")
	}
	skipped := push(1020)
	r.Read(push(1040))
	if s.idle != nil || enc != s.aac || skipped.raw != nil {
		t.Fatal("failed to resume in source order")
	}
	r.Read(push(0))
	if !r.Discontinuity() || enc == s.aac {
		t.Fatal("expected new epoch")
	}
	r.Close()
	s.End()
	if s.idle != nil || s.aac != nil || s.Push(0, nil) != nil {
		t.Fatal("publisher end did not release stream")
	}
}

func TestSharedOpusLateJoin(t *testing.T) {
	enc, err := NewG711ToAAC(false, 8000)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	aus, err := enc.Push(time.Second, make([]byte, 8000))
	if err != nil {
		t.Fatal(err)
	}
	s := NewAACStream(AACConfig())
	defer s.End()
	var first, late Reader
	defer first.Close()
	defer late.Close()
	var cache []*Frame
	packets := map[time.Duration]*byte{}
	for _, p := range aus {
		f := s.Push(uint32(p.PTS/time.Millisecond), p.Data)
		cache = append(cache, f)
		out, err := first.Read(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range out {
			packets[a.PTS] = &a.Data[0]
		}
	}
	original := s.opus.enc
	var last time.Duration
	for _, f := range cache[10:] {
		out, err := late.Read(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range out {
			if packets[a.PTS] != &a.Data[0] || a.PTS < cache[10].PTS() || (last != 0 && a.PTS-last != 20*time.Millisecond) {
				t.Fatal("invalid Opus replay", a.PTS)
			}
			last = a.PTS
		}
	}
	if last == 0 || original != s.opus.enc {
		t.Fatal("lost or restarted encoder")
	}
}

func TestSharedCutDoesNotBlockPush(t *testing.T) {
	s := NewG711Stream(false)
	var r Reader
	defer r.Close()
	for i := 0; i < 10; i++ {
		if _, err := r.Read(s.Push(uint32(i*20), make([]byte, 160))); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan []Packet, 1)
	go func() { tail, _ := r.Finish(true); done <- tail }()
	for i := 10; i < 16; i++ {
		s.Push(uint32(i*20), make([]byte, 160))
	}
	s.End()
	select {
	case tail := <-done:
		if len(tail) == 0 || tail[len(tail)-1].PTS != sampleTime(9*1024) {
			t.Fatal("cut was not drained", len(tail))
		}
	case <-time.After(time.Second):
		t.Fatal("stalled recording cut")
	}
}

// Two snapshots straddle a keyframe. The later subscriber may run before
// the earlier one even though its GOP was captured second.
func TestSharedColdReplayOrder(t *testing.T) {
	for _, opus := range []bool{false, true} {
		s := NewG711Stream(false)
		var frames []*Frame
		if opus {
			enc, err := NewG711ToAAC(false, 8000)
			if err != nil {
				t.Fatal(err)
			}
			defer enc.Close()
			s = NewAACStream(AACConfig())
			for i := 0; i < 2; i++ {
				packets, err := enc.Push(time.Duration(i)*time.Second, make([]byte, 8000))
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range packets {
					frames = append(frames, s.Push(uint32(p.PTS/time.Millisecond), p.Data))
				}
			}
		} else {
			for i := 0; i < 100; i++ {
				frames = append(frames, s.Push(uint32(i*20), make([]byte, 160)))
			}
		}
		var a, b Reader
		cut := len(frames) / 2
		collect := func(r *Reader, fs []*Frame) []Packet {
			var all []Packet
			for _, f := range fs {
				ps, err := r.Read(f)
				if err != nil {
					t.Fatal(err)
				}
				all = append(all, ps...)
			}
			return all
		}
		later := collect(&b, frames[cut:])
		earlier := collect(&a, frames)
		if len(earlier) == 0 || earlier[0].PTS != 0 {
			t.Fatalf("opus=%v: missing start of earlier GOP", opus)
		}
		if len(later) == 0 || later[0].PTS < frames[cut].PTS() {
			t.Fatal("earlier audio leaked into later GOP")
		}
		for i, p := range later {
			q := earlier[len(earlier)-len(later)+i]
			if q.PTS != p.PTS || &q.Data[0] != &p.Data[0] {
				t.Fatal("shared packets were regenerated")
			}
		}
		s.End()
		a.Close()
		b.Close()
	}
}

func TestSharedSnapshotBeyondInputRing(t *testing.T) {
	s := NewG711Stream(true)
	defer s.End()
	var backlog []*Frame
	for i := 0; i < 64; i++ {
		backlog = append(backlog, s.Push(uint32(i*20), make([]byte, 160)))
	}
	// The old viewer has retained a snapshot and its following live messages.
	backlog[40].MarkReplay()
	for i := 64; i < 680; i++ {
		backlog = append(backlog, s.Push(uint32(i*20), make([]byte, 160)))
	}
	backlog[650].MarkReplay()
	var older, newer Reader
	defer older.Close()
	defer newer.Close()
	if _, err := newer.Read(backlog[650]); err != nil {
		t.Fatal(err)
	}
	if backlog[39].raw == nil {
		t.Fatal("encoded before earliest snapshot")
	}
	var first time.Duration
	count := 0
	for _, f := range backlog[40:] {
		packets, err := older.Read(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range packets {
			if count == 0 {
				first = p.PTS
			}
			count++
		}
	}
	if first != 800*time.Millisecond || count < 590 || s.Snapshot().Starts != 1 {
		t.Fatalf("lost held GOP, start=%s count=%d stats=%+v", first, count, s.Snapshot())
	}
}
