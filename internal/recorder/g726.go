package recorder

import (
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/pion/rtp"
)

// The same RTSP session supplies audio PTS and video DTS. Preserve packets
// before the first IDR too: ADPCM requires history across segment boundaries.
type g726Source struct {
	mu      sync.Mutex
	segment g726.Archive
	last    g726.Packet
	seen    bool
	err     error
}

func setupG726(client *gortsplib.Client, desc *description.Session, paused func() bool) (*g726Source, error) {
	var f *format.G726
	m := desc.FindFormat(&f)
	if m == nil {
		return nil, nil
	}
	if f.BitRate < 16 || f.BitRate > 40 || f.BitRate%8 != 0 {
		return nil, g726.ErrInvalid
	}
	if _, err := client.Setup(desc.BaseURL, m, 0, 1); err != nil {
		return nil, err
	}
	src := &g726Source{}
	h := &src.segment.Header
	h.Version = 1
	h.Bits = uint8(f.BitRate / 8)
	h.SampleRate = 8000
	h.Channels = 1
	if f.BigEndian {
		h.HighFirst = 1
	}
	if _, err := rand.Read(h.Generation[:]); err != nil {
		return nil, err
	}
	client.OnPacketRTP(m, f, func(pkt *rtp.Packet) {
		pts, ok := client.PacketPTS(m, pkt)
		src.mu.Lock()
		defer src.mu.Unlock()
		if paused() {
			return
		}
		if src.err != nil {
			return
		}
		if !ok {
			src.segment.Header.Gaps++
			return
		}
		p := g726.Packet{PTS: pts, SSRC: pkt.SSRC, Sequence: pkt.SequenceNumber, Timestamp: pkt.Timestamp}
		if src.seen && (p.SSRC != src.last.SSRC || p.Sequence != src.last.Sequence+1 || p.PTS != src.last.PTS+int64(src.last.Length)*8/int64(src.segment.Header.Bits)) {
			src.segment.Header.Gaps++
		}
		src.err = src.segment.Add(p, pkt.Payload)
		p.Length = uint16(len(pkt.Payload))
		src.last = p
		src.seen = true
	})
	return src, nil
}
func (s *g726Source) commit(path string, start time.Duration, timed bool) error {
	if s == nil {
		return nil
	}
	if !timed {
		return errors.New("G.726 requires synchronized video clock")
	}
	s.mu.Lock()
	a, err := s.segment, s.err
	h := a.Header
	h.Segment++
	h.Gaps = 0
	s.segment = g726.Archive{Header: h}
	s.err = nil
	s.mu.Unlock()
	if err != nil {
		return err
	}
	a.Header.VideoDTSNS = int64(start)
	return a.Append(path)
}

// Never carry pre-pause bytes or pretend that the decoder can resume without
// the missing ADPCM predictor history.
func (s *g726Source) pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.segment.Header
	h.Gaps++
	s.segment = g726.Archive{Header: h}
	s.err = nil
}
