package g726

import (
	"errors"
	"io"
	"os"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726/predictor"
)

// Cursor is owned by the segment writer, never the network callback.
type Cursor struct {
	state      predictor.State
	next       uint32
	generation [16]byte
	lost       bool
}

func (c *Cursor) Checkpoint(a *Archive) error {
	h := a.Header
	if c.next == 0 {
		c.state = predictor.Initial()
		c.generation = h.Generation
	}
	if c.lost || h.Gaps != 0 || h.Segment != c.next || h.Generation != c.generation {
		c.lost = true
		a.Header.Version = 1
		return nil
	}
	a.Header.Version = 2
	a.State = c.state
	c.next++
	err := a.Walk(func(_ Packet, b []byte) error { c.state.Decode(h.Bits, h.HighFirst != 0, b, false); return nil })
	if err != nil || !c.state.Valid() {
		c.lost = true
		return ErrInvalid
	}
	return nil
}

var ErrLegacy = errors.New("legacy archive requires generation history")

// DecodeSegment restores the predictor before the first packet. The checksum
// covers both the checkpoint and the original codewords.
func DecodeSegment(path string, w io.Writer) (Timeline, error) {
	var t Timeline
	f, err := os.Open(path)
	if err != nil {
		return t, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return t, err
	}
	a, err := Read(f, st.Size())
	if err != nil {
		return t, err
	}
	if a.Header.Version == 1 {
		return t, ErrLegacy
	}
	if a.Header.Version != 2 || a.Header.Gaps != 0 {
		return t, ErrInvalid
	}
	t.Header = a.Header
	t.LastVideoDTSNS = t.VideoDTSNS
	var last Packet
	err = a.Walk(func(p Packet, b []byte) error {
		if t.Samples == 0 {
			t.FirstPTS = p.PTS
		} else if p.SSRC != last.SSRC || p.Sequence != last.Sequence+1 || p.PTS != t.FirstPTS+t.Samples {
			return ErrInvalid
		}
		last = p
		pcm := a.State.Decode(t.Bits, t.HighFirst != 0, b, true)
		t.Samples += int64(len(pcm) / 2)
		n, e := w.Write(pcm)
		if n != len(pcm) && e == nil {
			return io.ErrShortWrite
		}
		return e
	})
	return t, err
}
