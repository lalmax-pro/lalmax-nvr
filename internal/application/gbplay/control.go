package gbplay

import (
	"context"
	"errors"
	"time"
)

// Archive is the device's recording catalog, not the NVR's local index.
type Archive struct {
	DayTotal int   `json:"day_total"`
	TimeNum  int   `json:"time_num"`
	Data     []Day `json:"data"`
}
type Day struct {
	Date  string     `json:"date"`
	Items []Interval `json:"items"`
}
type Interval struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// ControlPort owns protocol-specific dialog selection and cleanup.
type ControlPort interface {
	Stop(Target) error
	Catalog(Target, time.Time, time.Time) (*Archive, error)
	Playback(Target, time.Time, time.Time) (string, error)
	Speed(Target, float32) error
	Seek(Target, int64) error
	Pause(Target, bool) error
}

// Borrow pins the current signaling generation for one operation only.
// Never retain the port or hold it while writing an HTTP response.
type Controls struct {
	Ready  func() bool
	Borrow func(func(ControlPort) error) error
}

func (c Controls) Available() bool { return c.Borrow != nil && c.Ready != nil && c.Ready() }
func (c Controls) run(ctx context.Context, fn func(ControlPort) error) error {
	if c.Borrow == nil {
		return ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Borrow(func(p ControlPort) error {
		if p == nil {
			return ErrUnavailable
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn(p)
	})
}
func (c Controls) Stop(ctx context.Context, t Target) error {
	return c.run(ctx, func(p ControlPort) error { return p.Stop(t) })
}
func (c Controls) Catalog(ctx context.Context, t Target, start, end time.Time) (*Archive, error) {
	var a *Archive
	err := c.run(ctx, func(p ControlPort) error { var e error; a, e = p.Catalog(t, start, end); return e })
	return a, err
}
func (c Controls) Playback(ctx context.Context, t Target, start, end time.Time) (Result, error) {
	if t.StreamID == "" {
		t.StreamID = t.channelKey() + "_pb"
	}
	var out Result
	err := c.run(ctx, func(p ControlPort) error {
		ssrc, e := p.Playback(t, start, end)
		if e == nil {
			out = Result{StreamID: t.StreamID, SSRC: ssrc}
		}
		return e
	})
	return out, err
}

var ErrSpeed = errors.New("speed must be 0.5, 1, 2, or 4")

func (c Controls) Speed(ctx context.Context, t Target, speed float32) error {
	switch speed {
	case 0.5, 1, 2, 4:
	default:
		return ErrSpeed
	}
	return c.run(ctx, func(p ControlPort) error { return p.Speed(t, speed) })
}
func (c Controls) Seek(ctx context.Context, t Target, offset int64) error {
	return c.run(ctx, func(p ControlPort) error { return p.Seek(t, offset) })
}
func (c Controls) Pause(ctx context.Context, t Target, resume bool) error {
	return c.run(ctx, func(p ControlPort) error { return p.Pause(t, resume) })
}
