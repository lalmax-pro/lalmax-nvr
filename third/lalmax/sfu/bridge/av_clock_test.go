package bridge

import (
	"errors"
	"testing"
	"time"
)

func TestAVClockTracksSenderReports(t *testing.T) {
	v := ClockReference{NTP: 100 << 32, RTP: 90000, Rate: 90000}
	a := ClockReference{NTP: 100 << 32, RTP: 48000, Rate: 48000}
	c := newAVClock(v, 90000)
	if got, err := c.video(v, 99000); err != nil || got != 100*time.Millisecond {
		t.Fatalf("video: %s %v", got, err)
	}
	if got, err := c.audio(a, 55200); err != nil || got != 150*time.Millisecond {
		t.Fatalf("audio: %s %v", got, err)
	}
	updated := ClockReference{NTP: 101 << 32, RTP: 96000, Rate: 48000}
	if got, err := c.audio(updated, 100800); err != nil || got != 1100*time.Millisecond {
		t.Fatalf("updated: %s %v", got, err)
	}
	if _, err := c.audio(updated, 100000); !errors.Is(err, ErrAVClockRegression) {
		t.Fatalf("regression: %v", err)
	}
}

func TestAVClockAcrossDaysAndRTPWraps(t *testing.T) {
	reference := func(seconds, rate uint32) ClockReference {
		return ClockReference{NTP: uint64(100+seconds) << 32, RTP: 0xffff0000 + seconds*rate, Rate: rate}
	}
	first := reference(0, 90000)
	c := newAVClock(first, first.RTP)
	for sec := uint32(0); sec <= 72*3600; sec += 60 {
		video, audio := reference(sec, 90000), reference(sec, 48000)
		want := time.Duration(sec) * time.Second
		if got, err := c.video(video, video.RTP); err != nil || got != want {
			t.Fatalf("video at %s: got %s, %v", want, got, err)
		}
		if got, err := c.audio(audio, audio.RTP-960); err != nil || got != want-20*time.Millisecond {
			t.Fatalf("audio at %s: got %s, %v", want, got, err)
		}
	}
	if _, err := c.video(reference(72*3600+90000, 90000), 0); !errors.Is(err, ErrInvalidClock) {
		t.Fatalf("unexpected jump: %v", err)
	}
}
