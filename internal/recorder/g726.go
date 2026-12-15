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
	"github.com/q191201771/lalmax/recordaudio"
)

// The same RTSP session supplies audio PTS and video DTS. Preserve packets
// before the first IDR too: ADPCM requires history across segment boundaries.
type g726Source struct {
	mu      sync.Mutex
	cursor  g726.Cursor
	segment g726.Archive
	last    g726.Packet
	seen    bool
	err     error
}

func setupG726(client *gortsplib.Client, desc *description.Session, paused func() bool, alive func()) (*g726Source, error) {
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
		if src.err == nil {
			alive()
		}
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
	if err := s.cursor.Checkpoint(&a); err != nil {
		return err
	}
	return a.Append(path)
}

// Never carry pre-pause bytes or pretend that the decoder can resume without
// the missing ADPCM predictor history.
func (s *g726Source) pause() { s.resetPending(true) }

// An ordered embedded pause seals the preceding segment. With nothing
// discarded, keep last so addEmbedded can verify publisher and sample PTS.
func (s *g726Source) resetPending(unknownGap bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.segment.Header
	if unknownGap || s.err != nil || s.segment.HasPackets() {
		h.Gaps++
	}
	s.segment = g726.Archive{Header: h}
	s.err = nil
}

func (s *recSession) attachRaw(p recordaudio.Profile) {
	src := &g726Source{}
	h := &src.segment.Header
	*h = g726.Header{Version: 1, Bits: p.Bits, HighFirst: p.HighFirst, Channels: 1, SampleRate: 8000}
	rand.Read(h.Generation[:])
	s.raw = src
	var skipped bool // protected by ingress; delivered in order with the next raw packet
	s.unsubscribe = recordaudio.Subscribe(s.streamID, p, func(source uint32, ms int64, data []byte) {
		// Serialize with video and the reserved pause marker. A slow disk
		// must not let a pre-pause close consume post-resume audio.
		s.ingress.Lock()
		defer s.ingress.Unlock()
		if s.stopped() {
			return
		}
		if !s.writing.Load() {
			skipped = s.queue != nil
			return
		}
		if s.queue == nil {
			// Synchronous consumers have no pending pause or media messages.
			src.addEmbedded(&embeddedAudioPacket{source: source, ms: ms, data: data})
			return
		}
		if len(s.queue) >= cap(s.queue)-1 {
			s.mediaGap = true
			s.queueDrops.Add(1)
			return
		}
		pkt := &embeddedAudioPacket{source: source, ms: ms, data: append([]byte(nil), data...), skipped: skipped}
		skipped = false
		s.queue <- queuedMedia{rawPacket: pkt, received: time.Now(), writing: true, gapBefore: s.mediaGap}
		s.mediaGap = false
	})
}

type embeddedAudioPacket struct {
	skipped bool
	source  uint32
	ms      int64
	data    []byte
}

func (src *g726Source) addEmbedded(pkt *embeddedAudioPacket) {
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.err != nil {
		return
	}
	if pkt.skipped {
		src.segment.Header.Gaps++
	}
	source, ms, data := pkt.source, pkt.ms, pkt.data
	if src.seen && int32(source-src.last.SSRC) < 0 {
		return
	}
	if src.seen && source != src.last.SSRC {
		// Never interleave two source sessions. Retire the ambiguous segment,
		// and allow the next one to retain raw packets with a visible gap.
		src.last.SSRC = source
		src.last.PTS = ms * 8
		src.last.Length = 0
		src.err = errors.New("G.726 publisher changed")
		return
	}
	packet := g726.Packet{SSRC: source, Timestamp: uint32(ms * 8), PTS: ms * 8, Length: uint16(len(data))}
	if src.seen {
		packet.Sequence = src.last.Sequence + 1
		if packet.PTS != src.last.PTS+int64(src.last.Length)*8/int64(src.segment.Header.Bits) {
			src.segment.Header.Gaps++
		}
	}
	src.err = src.segment.Add(packet, data)
	src.seen = true
	src.last = packet
}
func (s *g726Source) hasData() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err != nil || s.segment.HasPackets()
}
