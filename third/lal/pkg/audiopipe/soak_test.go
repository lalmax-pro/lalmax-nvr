package audiopipe

import (
	"math"
	"os"
	"runtime"
	"testing"
	"time"
)

// Optional accelerated media-clock soak. It runs real codecs without sleeping.
// LAL_AUDIO_SOAK=2h go test -run TestAudioClockSoak -count=1 -v ./pkg/audiopipe
func TestAudioClockSoak(t *testing.T) {
	value := os.Getenv("LAL_AUDIO_SOAK")
	if value == "" {
		t.Skip("set LAL_AUDIO_SOAK to the source duration")
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration < time.Second || duration%time.Second != 0 {
		t.Fatal("use a duration of whole seconds")
	}
	pcm := NewG711Stream(false)
	aac := NewAACStream(AACConfig())
	var rec, window, rtc Reader
	defer rec.Close()
	defer window.Close()
	defer rtc.Close()
	defer pcm.End()
	defer aac.End()
	origin := uint32(math.MaxUint32 - 60000)
	var audioSamples, opusSamples int64
	var raw [160]byte
	for i := range raw {
		raw[i] = byte(i * 13)
	}
	check := func(packets []Packet) {
		for _, p := range packets {
			if p.PTS != time.Duration(origin)*time.Millisecond+sampleTime(audioSamples) {
				t.Fatalf("AAC clock at sample %d: %v", audioSamples, p.PTS)
			}
			audioSamples += int64(p.Samples)
			f := aac.Push(uint32(p.PTS/time.Millisecond), p.Data)
			out, err := rtc.Read(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range out {
				if q.PTS != time.Duration(origin)*time.Millisecond+sampleTime(opusSamples) || q.Samples != 960 {
					t.Fatalf("Opus clock at sample %d: %v", opusSamples, q.PTS)
				}
				opusSamples += int64(q.Samples)
			}
		}
	}
	for i := 0; i < int(duration/(20*time.Millisecond)); i++ {
		f := pcm.Push(origin+uint32(20*i), raw[:])
		packets, err := rec.Read(f)
		if err != nil {
			t.Fatal(err)
		}
		check(packets)
		if i%500 == 0 {
			window.Close()
		}
		if _, err = window.Read(f); err != nil {
			t.Fatal(err)
		}
		if (i+1)%30000 == 0 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			t.Logf("source=%s heap=%d goroutines=%d AAC_samples=%d Opus_samples=%d", time.Duration(i+1)*20*time.Millisecond, m.HeapAlloc, runtime.NumGoroutine(), audioSamples, opusSamples)
		}
	}
	pcm.End()
	tail, err := rec.Finish(false)
	if err != nil {
		t.Fatal(err)
	}
	check(tail)
	expected := int64(duration/time.Second) * Rate
	if audioSamples != expected || opusSamples < expected-960 || opusSamples > expected+1024 {
		t.Fatalf("sample drift: AAC=%d Opus=%d expected=%d", audioSamples, opusSamples, expected)
	}
	for _, s := range []*Stream{pcm, aac} {
		stats := s.Snapshot()
		if stats.Starts != 1 || stats.Errors != 0 || stats.PaddedFrames != 0 || stats.TrimmedFrames != 0 || stats.DroppedFrames != 0 {
			t.Fatalf("unexpected recovery: %+v", stats)
		}
	}
}
