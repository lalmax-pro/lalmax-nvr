package recorder

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"sort"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hevc"
)

// Convert a complete moof+mdat at a time. Round absolute sample positions,
// never individual durations, to the MP4 writer's millisecond timebase.
func readFragments(r io.Reader, emit emitPacket) error {
	var buf []byte
	var tracks map[int]*fmp4.InitTrack
	for {
		var h [8]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint32(h[:]))
		if n < 8 || n > maxInput-len(buf) {
			return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
		}
		start := len(buf)
		buf = append(buf, h[:]...)
		buf = append(buf, make([]byte, n-8)...)
		if _, err := io.ReadFull(r, buf[start+8:]); err != nil {
			return err
		}
		switch string(h[4:]) {
		case "ftyp", "moof":
			continue
		case "mfra", "styp", "sidx", "free", "emsg":
			buf = buf[:start]
			continue
		case "moov":
			if tracks != nil {
				return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
			}
			var init fmp4.Init
			if err := init.Unmarshal(bytes.NewReader(buf)); err != nil {
				return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
			}
			tracks = map[int]*fmp4.InitTrack{}
			var video, audio bool
			for _, t := range init.Tracks {
				if t.TimeScale == 0 || tracks[t.ID] != nil {
					return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
				}
				tracks[t.ID] = t
				var p []byte
				var err error
				kind := byte(9)
				switch c := t.Codec.(type) {
				case *codecs.H264:
					p, err = avc.BuildSeqHeaderFromSpsPps(c.SPS, c.PPS)
				case *codecs.H265:
					p, err = hevc.BuildSeqHeaderFromVpsSpsPps(c.VPS, c.SPS, c.PPS)
				case *codecs.MPEG4Audio:
					kind = 8
					p, err = c.Config.Marshal()
					p = append([]byte{0xaf, 0}, p...)
				default:
					return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
				}
				if err != nil || kind == 9 && video || kind == 8 && audio {
					return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
				}
				if kind == 9 {
					video = true
				} else {
					audio = true
				}
				if err = emit(packet(kind, 0, p)); err != nil {
					return err
				}
			}
			if !video {
				return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
			}
		case "mdat":
			var parts fmp4.Parts
			if tracks == nil || parts.Unmarshal(buf) != nil {
				return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
			}
			var batch []base.RtmpMsg
			for _, part := range parts {
				for _, pt := range part.Tracks {
					t := tracks[pt.ID]
					if t == nil {
						return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
					}
					tick := pt.BaseTime
					for _, s := range pt.Samples {
						if s.Duration == 0 || len(s.Payload) == 0 || tick > 1<<53 {
							return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
						}
						ms := tick * 1000 / uint64(t.TimeScale)
						tick += uint64(s.Duration)
						// Carry the low 32 bits through the packet adapter. The
						// shared writer extends wrap relative to the last video DTS.
						kind := byte(8)
						head := []byte{0xaf, 1}
						if t.Codec.IsVideo() {
							kind = 9
							off := int64(s.PTSOffset) * 1000 / int64(t.TimeScale)
							if off < -8388608 || off > 8388607 {
								return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
							}
							typ := byte(0x17)
							if _, ok := t.Codec.(*codecs.H265); ok {
								typ = 0x1c
							}
							if s.IsNonSyncSample {
								typ += 16
							}
							head = []byte{typ, 1, byte(off >> 16), byte(off >> 8), byte(off)}
						}
						batch = append(batch, packet(kind, uint32(ms), append(head, s.Payload...)))
					}
				}
			}
			sort.SliceStable(batch, func(i, j int) bool { return batch[i].Dts() < batch[j].Dts() })
			for _, m := range batch {
				if err := emit(m); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("fragment %q: %w", string(h[4:]), errInput)
		}
		buf = nil
	}
}
