package bridge

import (
	"errors"
	"time"
)

var ErrAVClockRegression = errors.New("bridge: synchronized timestamp regressed")

// avClock anchors the output to the first decodable video frame. Its caller
// validates the SSRCs, report freshness, shared sender clock and publication
// lifetime before supplying each report. It is used from one goroutine only.
type avClock struct {
	anchor     ClockReference
	anchorRTP  uint32
	anchorTime time.Duration
	lastVideo  time.Duration
	lastAudio  time.Duration
	audioSet   bool
}

func newAVClock(video ClockReference, rtp uint32) *avClock {
	return &avClock{anchor: video, anchorRTP: rtp}
}

func (c *avClock) video(ref ClockReference, rtp uint32) (time.Duration, error) {
	delta, err := ClockOffset(c.anchor, c.anchorRTP, ref, rtp)
	if err != nil {
		return 0, err
	}
	mapped := c.anchorTime + delta
	if mapped < c.lastVideo {
		return 0, ErrAVClockRegression
	}
	// Keep both tracks on the same timeline without comparing a fresh
	// sender report to the start of a multi-day recording.
	if delta >= time.Hour {
		c.anchor, c.anchorRTP, c.anchorTime = ref, rtp, mapped
	}
	c.lastVideo = mapped
	return mapped, nil
}

func (c *avClock) audio(ref ClockReference, rtp uint32) (time.Duration, error) {
	delta, err := ClockOffset(c.anchor, c.anchorRTP, ref, rtp)
	if err != nil {
		return 0, err
	}
	mapped := c.anchorTime + delta
	if c.audioSet && mapped < c.lastAudio {
		return 0, ErrAVClockRegression
	}
	c.audioSet = true
	c.lastAudio = mapped
	return mapped, nil
}
