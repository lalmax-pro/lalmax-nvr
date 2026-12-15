package g726

import (
	"errors"
	"io"
	"os"
)

type Timeline struct {
	Header
	FirstPTS       int64
	LastVideoDTSNS int64
	Samples        int64
}

// Export concatenates packet payloads only from a contiguous capture beginning
// at generation start. Never initialize the ADPCM decoder at a file boundary.
func Export(paths []string, w io.Writer) (Timeline, error) {
	var first Timeline
	var last Packet
	seen := false
	for i, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return first, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return first, err
		}
		a, err := Read(f, st.Size())
		f.Close()
		if err != nil {
			return first, err
		}
		h := a.Header
		if i == 0 {
			first.Header = h
		}
		if h.Generation != first.Generation || h.Bits != first.Bits || h.HighFirst != first.HighFirst || h.Gaps != 0 || int(h.Segment) != i {
			return first, errors.New("missing capture start, gap or changed G.726 generation")
		}
		first.LastVideoDTSNS = h.VideoDTSNS
		err = a.Walk(func(p Packet, b []byte) error {
			if seen && (p.Sequence != last.Sequence+1 || p.SSRC != last.SSRC || p.PTS != last.PTS+int64(last.Length)*8/int64(h.Bits)) {
				return ErrInvalid
			}
			if !seen {
				first.FirstPTS = p.PTS
			}
			first.Samples += int64(p.Length) * 8 / int64(h.Bits)
			last = p
			seen = true
			_, err := w.Write(b)
			return err
		})
		if err != nil {
			return first, err
		}
	}
	if !seen {
		return first, ErrMissing
	}
	return first, nil
}
func (h Header) Format() string {
	if h.HighFirst != 0 {
		return "g726"
	}
	return "g726le"
}
