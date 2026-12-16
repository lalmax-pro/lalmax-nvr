// Package audiopipe owns codec state and media clocks. Callers supply complete
// access units with source timestamps, independent of transport and container.
// Each stream is driven serially. Returned packets own their data.
package audiopipe

import "time"

// Timeline unwraps a shared millisecond clock across 32-bit wrap. Observe only
// media, never codec headers. Interleaved audio and video may arrive out of order.
type Timeline struct {
	started bool
	last    uint32
	elapsed int64
}

func (t *Timeline) Relative(ms uint32) time.Duration {
	if !t.started {
		t.started = true
		t.last = ms
	}
	t.elapsed += int64(int32(ms - t.last))
	t.last = ms
	return time.Duration(t.elapsed) * time.Millisecond
}

// Ticks rounds once at the destination time base. Split seconds first so
// the product cannot overflow during long recordings.
func Ticks(d time.Duration, rate int) int64 {
	round := int64(time.Second / 2)
	if d < 0 {
		round = -round
	}
	return int64(d/time.Second)*int64(rate) + (int64(d%time.Second)*int64(rate)+round)/int64(time.Second)
}

// SampleClock keeps exact durations between packet boundaries, while allowing
// real gaps to re-anchor the clock. Input timestamp resolution is milliseconds.
type SampleClock struct {
	next int64
	rate int
}

func (c *SampleClock) Advance(pts time.Duration, rate, samples int) int64 {
	n := Ticks(pts, rate)
	if c.rate != rate || n-c.next > int64(rate/100) || c.next-n > int64(rate/100) {
		c.rate = rate
		c.next = n
	}
	at := c.next
	c.next += int64(samples)
	return at
}

const Rate = 48000

// Packet is a raw AAC-LC access unit or Opus packet. Samples is per channel.
// On flush the final AAC packet may have fewer valid samples than its frame size.
type Packet struct {
	Data    []byte
	PTS     time.Duration
	Samples int
}

func sampleTime(n int64) time.Duration {
	return time.Duration(n/Rate)*time.Second + time.Duration(n%Rate)*time.Second/Rate
}

// DurationMS preserves fractional milliseconds across consecutive packets.
func (p Packet) DurationMS() time.Duration {
	// Each sampleTime rounds down by less than a nanosecond.
	end := p.PTS + sampleTime(int64(p.Samples)) + time.Nanosecond
	return end.Truncate(time.Millisecond) - p.PTS.Truncate(time.Millisecond)
}
