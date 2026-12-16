package muxer

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
	"time"

	"github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/q191201771/lal/pkg/audiopipe"
)

// defaultTimescale is the timescale used for MP4 timestamps (ticks per second).
const defaultTimescale = 1000
const opusTimescale = 48000
const opusPriming = 80 * time.Millisecond

// track holds per-track state for the MP4 muxer.
type track struct {
	id          int
	sps         []byte
	pps         []byte
	vps         []byte
	isH265      bool
	isAudio     bool
	convert     bool
	shared      bool
	reader      audiopipe.Reader
	offset      time.Duration
	converter   *audiopipe.G711ToAAC
	audioCodec  string // "aac", "g711" or "opus"
	opusPrimed  bool
	audioConfig []byte // AAC AudioSpecificConfig bytes
	g711MULaw   bool   // true=μ-law, false=A-law
	g711Rate    int    // sample rate (typically 8000)
	width       int
	height      int
	samples     []sample
}

// sample holds sample-table metadata only. Payload is written to mdat immediately.
// cts is PTS-DTS. Zero means the file can omit the ctts box.
type sample struct {
	offset   int64
	size     uint32
	pts      time.Duration
	duration time.Duration
	cts      time.Duration
	sync     bool // IDR/IRAP. Listed in stss so players seek to a decodable frame.
}

// MP4Muxer writes H.264 video data into an MP4 file using abema/go-mp4.
//
// Usage:
//
//	m := NewMP4Muxer("output.mp4")
//	trackID, _ := m.AddH264Track(sps, pps)
//	m.WriteSample(trackID, nalData, pts, duration)
//	m.Close()
type MP4Muxer struct {
	filePath      string
	file          *os.File
	mu            sync.Mutex
	tracks        []*track
	nextTrackID   int
	totalDuration time.Duration
	closed        bool
	mdatHeaderPos int64
	convertG711   bool
}

// NewMP4Muxer creates a new MP4 muxer that will write to filePath.
func NewMP4Muxer(filePath string) *MP4Muxer {
	return &MP4Muxer{
		filePath:    filePath,
		nextTrackID: 1,
	}
}

// NewRecordingMuxer freezes audio policy for this segment. Low-level callers
// of NewMP4Muxer (including exports) always retain their original codecs.
func NewRecordingMuxer(filePath string) *MP4Muxer {
	m := NewMP4Muxer(filePath)
	m.convertG711 = audiopipe.Enabled()
	return m
}

// AddH264Track adds an H.264 video track with the given SPS and PPS codec config.
// Returns the track ID (1-based) or an error.
func (m *MP4Muxer) AddH264Track(sps, pps []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return 0, errors.New("muxer is closed")
	}

	spsCopy := make([]byte, len(sps))
	copy(spsCopy, sps)
	ppsCopy := make([]byte, len(pps))
	copy(ppsCopy, pps)

	t := &track{
		id:  m.nextTrackID,
		sps: spsCopy,
		pps: ppsCopy,
	}
	t.width, t.height = parseSPSResolution(spsCopy)

	m.tracks = append(m.tracks, t)
	m.nextTrackID++
	return t.id, nil
}

// AddH265Track adds an H.265/HEVC video track with the given VPS, SPS, and PPS codec config.
// Returns the track ID (1-based) or an error.
func (m *MP4Muxer) AddH265Track(vps, sps, pps []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return 0, errors.New("muxer is closed")
	}

	vpsCopy := make([]byte, len(vps))
	copy(vpsCopy, vps)
	spsCopy := make([]byte, len(sps))
	copy(spsCopy, sps)
	ppsCopy := make([]byte, len(pps))
	copy(ppsCopy, pps)

	t := &track{
		id:     m.nextTrackID,
		sps:    spsCopy,
		pps:    ppsCopy,
		vps:    vpsCopy,
		isH265: true,
	}
	t.width, t.height = parseHEVCSPSResolution(spsCopy)

	m.tracks = append(m.tracks, t)
	m.nextTrackID++

	return t.id, nil
}

// AddAudioTrack adds an audio track for the given codec.
// Supported codecs: "aac" (AudioSpecificConfig required), "g711" and "opus".
// For G.711, muLaw=true selects μ-law (PT=0), muLaw=false selects A-law (PT=8).
// sampleRate is typically 8000 for G.711.
// Returns the track ID (1-based) or an error.
func (m *MP4Muxer) AddAudioTrack(codec string, audioConfig []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return 0, errors.New("muxer is closed")
	}

	if codec != "aac" && codec != "g711" && codec != "opus" {
		return 0, fmt.Errorf("unsupported audio codec: %s (aac, g711 and opus are supported)", codec)
	}

	t := &track{
		id:         m.nextTrackID,
		isAudio:    true,
		audioCodec: codec,
	}

	if codec == "aac" {
		configCopy := make([]byte, len(audioConfig))
		copy(configCopy, audioConfig)
		t.audioConfig = configCopy
	} else {
		// G.711: parse muLaw flag from config. config format: 1 byte (0=A-law, 1=μ-law) + 4 bytes sample rate (big-endian uint32)
		if len(audioConfig) >= 1 {
			t.g711MULaw = audioConfig[0] != 0
		}
		if len(audioConfig) >= 5 {
			t.g711Rate = int(audioConfig[1])<<24 | int(audioConfig[2])<<16 | int(audioConfig[3])<<8 | int(audioConfig[4])
		}
		if t.g711Rate == 0 {
			t.g711Rate = 8000 // default
		}
		if codec == "g711" && m.convertG711 {
			if t.g711Rate < 8000 || t.g711Rate > audiopipe.Rate || audiopipe.Rate%t.g711Rate != 0 {
				return 0, errors.New("unsupported G.711 sample rate")
			}
			t.convert = true
			t.audioCodec = "aac"
			t.audioConfig = audiopipe.AACConfig()
		}
	}

	m.tracks = append(m.tracks, t)
	m.nextTrackID++
	return t.id, nil
}

func (m *MP4Muxer) findTrackLocked(trackID int) *track {
	for _, tr := range m.tracks {
		if tr.id == trackID {
			return tr
		}
	}
	return nil
}

func (m *MP4Muxer) ensureFileLocked() error {
	if m.file != nil {
		return nil
	}
	f, err := os.Create(m.filePath)
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}
	w := mp4.NewWriter(f)
	if _, err := writeFtyp(w, m.tracks); err != nil {
		f.Close()
		return fmt.Errorf("write ftyp: %w", err)
	}
	pos, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		f.Close()
		return err
	}
	var hdr [8]byte
	copy(hdr[4:], []byte("mdat"))
	if _, err := f.Write(hdr[:]); err != nil {
		f.Close()
		return fmt.Errorf("write mdat header: %w", err)
	}
	m.file = f
	m.mdatHeaderPos = pos
	return nil
}

func (m *MP4Muxer) appendSampleLocked(t *track, data []byte, nalus [][]byte, pts, duration, cts time.Duration, audio bool) error {
	if audio && t.convert {
		if t.shared {
			return audiopipe.ErrDiscontinuity
		}
		if t.converter == nil {
			enc, err := audiopipe.NewG711ToAAC(t.g711MULaw, t.g711Rate)
			if err != nil {
				return err
			}
			t.converter = enc
		}
		packets, err := t.converter.Push(pts, data)
		if err != nil {
			return err
		}
		return m.writeConverted(t, packets)
	}
	return m.appendEncodedLocked(t, data, nalus, pts, duration, cts, audio)
}

func (m *MP4Muxer) writeConverted(t *track, packets []audiopipe.Packet) error {
	for _, p := range packets {
		if err := m.appendEncodedLocked(t, p.Data, nil, p.PTS+t.offset, max(time.Millisecond, p.DurationMS()), 0, true); err != nil {
			return err
		}
	}
	return nil
}

// OutputAudioCodec reports the codec on disk, independently of input admission.
func (m *MP4Muxer) OutputAudioCodec(input string) string {
	if input == "g711" && m.convertG711 {
		return "aac"
	}
	return input
}

func (m *MP4Muxer) appendEncodedLocked(t *track, data []byte, nalus [][]byte, pts, duration, cts time.Duration, audio bool) error {
	if audio && t.audioCodec == "opus" && !t.opusPrimed {
		// The edit list removes 80 ms of decoder priming. Supply it as silence
		// rather than discarding the first 80 ms of the live source.
		t.opusPrimed = true
		priming := []byte{0xfb, 0x04, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe}
		if err := m.appendSampleLocked(t, priming, nil, pts, opusPriming, 0, true); err != nil {
			t.opusPrimed = false
			return err
		}
		m.totalDuration -= opusPriming
	}
	if err := m.ensureFileLocked(); err != nil {
		return err
	}
	offset, err := m.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	var size uint32
	var sync bool
	if audio {
		n, err := m.file.Write(data)
		if err != nil {
			return fmt.Errorf("write audio sample: %w", err)
		}
		size = uint32(n)
	} else {
		if len(nalus) == 0 {
			return errors.New("empty access unit")
		}
		for _, nal := range nalus {
			if len(nal) == 0 {
				return errors.New("empty nal")
			}
		}
		var lenBuf [4]byte
		for _, nal := range nalus {
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(nal)))
			if _, err := m.file.Write(lenBuf[:]); err != nil {
				return fmt.Errorf("write nal length: %w", err)
			}
			if _, err := m.file.Write(nal); err != nil {
				return fmt.Errorf("write nal: %w", err)
			}
			size += uint32(4 + len(nal))
			sync = sync || isSyncNAL(nal, t.isH265)
		}
	}
	t.samples = append(t.samples, sample{
		offset:   offset,
		size:     size,
		pts:      pts,
		duration: duration,
		cts:      cts,
		sync:     sync,
	})
	m.totalDuration += duration
	return nil
}

// WriteSample writes an H.264/H.265 NAL unit as an AVCC sample.
// Annex-B start codes are stripped if present so mdat is length-prefixed NAL only.
func (m *MP4Muxer) WriteSample(trackID int, data []byte, pts time.Duration, duration time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil {
		return fmt.Errorf("track %d not found", trackID)
	}
	return m.appendSampleLocked(t, nil, [][]byte{stripAnnexBPrefix(data)}, pts, duration, 0, false)
}

// WriteVideoAccessUnit writes all NALUs of one picture as a single AVCC sample.
func (m *MP4Muxer) WriteVideoAccessUnit(trackID int, nalus [][]byte, pts, duration time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil || t.isAudio {
		return fmt.Errorf("video track %d not found", trackID)
	}
	return m.appendSampleLocked(t, nil, nalus, pts, duration, 0, false)
}

// SetLastVideoSampleDuration uses the next decode timestamp to finalize the
// previous video's duration. Sample bytes are already written; metadata is
// finalized when the muxer closes.
func (m *MP4Muxer) SetLastVideoSampleDuration(trackID int, duration time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil || t.isAudio || len(t.samples) == 0 {
		return fmt.Errorf("track %d has no video sample", trackID)
	}
	if duration < time.Millisecond {
		duration = time.Millisecond
	}
	last := &t.samples[len(t.samples)-1]
	m.totalDuration += duration - last.duration
	last.duration = duration
	return nil
}

// WriteTimedSample writes one sample in decode order.
// duration is the DTS delta used for stts. A non-zero PTS-DTS offset is written as ctts.
func (m *MP4Muxer) WriteTimedSample(trackID int, data []byte, dts, pts, duration time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil {
		return fmt.Errorf("track %d not found", trackID)
	}
	if duration < time.Millisecond {
		duration = time.Millisecond
	}
	return m.appendSampleLocked(t, data, [][]byte{stripAnnexBPrefix(data)}, dts, duration, pts-dts, t.isAudio)
}

// WriteTimedVideoAccessUnit writes one complete AVC/HEVC sample in decode
// order. A signed composition offset preserves presentation reordering.
func (m *MP4Muxer) WriteTimedVideoAccessUnit(trackID int, nalus [][]byte, dts, pts, duration time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil || t.isAudio {
		return fmt.Errorf("video track %d not found", trackID)
	}
	if duration < time.Millisecond {
		duration = time.Millisecond
	}
	return m.appendSampleLocked(t, nil, nalus, dts, duration, pts-dts, false)
}

// WriteAudioSample writes a raw AAC/G.711 frame as a sample to the specified audio track.
func (m *MP4Muxer) WriteAudioSample(trackID int, data []byte, pts time.Duration, duration time.Duration) error {
	return m.WriteSourceAudio(trackID, data, pts, duration, nil)
}

// WriteSourceAudio maps a shared source clock onto this segment's video clock.
func (m *MP4Muxer) WriteSourceAudio(trackID int, data []byte, pts, duration time.Duration, frame *audiopipe.Frame) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil {
		return fmt.Errorf("track %d not found", trackID)
	}
	if !t.isAudio {
		return fmt.Errorf("track %d is not an audio track", trackID)
	}
	if t.convert && frame != nil {
		if t.converter != nil {
			return audiopipe.ErrDiscontinuity
		}
		if !t.shared {
			t.shared = true
			t.offset = pts - frame.PTS()
		}
		packets, err := t.reader.Read(frame)
		if t.reader.Discontinuity() {
			t.reader.Close() // do not drain the new epoch into this segment
			return audiopipe.ErrDiscontinuity
		}
		if err != nil {
			return err
		}
		return m.writeConverted(t, packets)
	}
	return m.appendSampleLocked(t, data, nil, pts, duration, 0, true)
}

// WriteOpusSampleWithGapFill inserts bounded Opus silence packets for gaps
// aligned to 2.5 ms and no longer than 60 seconds. The returned duration is
// the gap that could not be filled.
// The caller must supply timestamps from one continuous source clock.
func (m *MP4Muxer) WriteOpusSampleWithGapFill(trackID int, data []byte, pts, duration time.Duration) (time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, errors.New("muxer is closed")
	}
	t := m.findTrackLocked(trackID)
	if t == nil || !t.isAudio || t.audioCodec != "opus" || len(data) == 0 || duration < time.Millisecond {
		return 0, fmt.Errorf("track %d cannot accept Opus sample", trackID)
	}
	var unfilled time.Duration
	if len(t.samples) > 0 {
		last := t.samples[len(t.samples)-1]
		end := last.pts + last.duration
		gap := pts - end
		if gap < -time.Millisecond {
			return 0, errors.New("Opus sample timestamp regressed")
		}
		if gap > time.Millisecond {
			const quantum = 2500 * time.Microsecond
			const maxGap = 60 * time.Second
			// Bound work before rounding, also avoiding duration overflow for a corrupt clock.
			if gap > maxGap+time.Millisecond {
				return gap, m.appendSampleLocked(t, data, nil, pts, duration, 0, true)
			}
			units := (gap + quantum/2) / quantum
			fill := units * quantum
			difference := gap - fill
			if difference < 0 {
				difference = -difference
			}
			if fill == 0 || fill > maxGap || difference > time.Millisecond {
				unfilled = gap
			} else {
				// CELT-only Opus silence frames, largest first to bound packet count.
				// The 20 ms form is also used by Pion's WebRTC tests.
				frames := [...]struct {
					duration time.Duration
					packet   []byte
				}{
					// Code 3, six equal-size 20 ms CELT frames: 120 ms per packet.
					{120 * time.Millisecond, []byte{0xfb, 0x06, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe}},
					{20 * time.Millisecond, []byte{0xf8, 0xff, 0xfe}},
					{10 * time.Millisecond, []byte{0xf0, 0xff, 0xfe}},
					{5 * time.Millisecond, []byte{0xe8, 0xff, 0xfe}},
					{quantum, []byte{0xe0, 0xff, 0xfe}},
				}
				for _, frame := range frames {
					for fill >= frame.duration {
						if err := m.appendSampleLocked(t, frame.packet, nil, end, frame.duration, 0, true); err != nil {
							return 0, err
						}
						end += frame.duration
						fill -= frame.duration
					}
				}
			}
		}
	}
	return unfilled, m.appendSampleLocked(t, data, nil, pts, duration, 0, true)
}

// Duration returns the total duration of all written samples.
func (m *MP4Muxer) Duration() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.totalDuration
}

// IndexDuration follows the primary track's finalized sample table. Parallel
// audio must not be added to video; audio-only streams use their edit duration.
func (m *MP4Muxer) IndexDuration() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	var audio time.Duration
	for _, tr := range m.tracks {
		if len(tr.samples) == 0 {
			continue
		}
		d := time.Duration(movieTrackDurationMs(tr, 0)) * time.Millisecond
		if !tr.isAudio {
			return d
		}
		audio = max(audio, d)
	}
	return audio
}

// HasAudioSamples checks actual samples, not just an SDP or empty track.
func (m *MP4Muxer) HasAudioSamples() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tracks {
		if t.isAudio && len(t.samples) > 0 {
			return true
		}
	}
	return false
}

// Close finalizes the MP4 file: patch mdat size, then append moov.
func (m *MP4Muxer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil
	}
	m.closed = true
	for _, t := range m.tracks {
		if t.shared {
			defer t.reader.Close()
		}
	}
	if len(m.tracks) == 0 {
		return nil
	}
	if err := m.ensureFileLocked(); err != nil {
		return err
	}
	defer m.file.Close()
	for _, t := range m.tracks {
		if t.shared || t.converter != nil {
			var packets []audiopipe.Packet
			var err error
			if t.shared {
				packets, err = t.reader.Finish(true)
			} else {
				packets, err = t.converter.Finish()
			}
			if err != nil {
				return err
			}
			if err := m.writeConverted(t, packets); err != nil {
				return err
			}
		}
	}

	end, err := m.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	boxSize := end - m.mdatHeaderPos
	if boxSize > math.MaxUint32 {
		return fmt.Errorf("mdat too large for 32-bit box: %d", boxSize)
	}
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(boxSize))
	if _, err := m.file.WriteAt(sz[:], m.mdatHeaderPos); err != nil {
		return fmt.Errorf("patch mdat size: %w", err)
	}
	if _, err := m.file.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	w := mp4.NewWriter(m.file)
	if err := writeMoov(w, m.tracks); err != nil {
		return fmt.Errorf("write moov: %w", err)
	}
	return nil
}

// --- Box writing functions ---

func writeFtyp(w *mp4.Writer, tracks []*track) (int64, error) {
	start, _ := w.Seek(0, 1)
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("ftyp")})
	if err != nil {
		return 0, err
	}

	compatibleBrands := []mp4.CompatibleBrandElem{
		{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
		{CompatibleBrand: [4]byte{'i', 's', 'o', '2'}},
		{CompatibleBrand: [4]byte{'m', 'p', '4', '1'}},
	}
	// Add codec-specific brands
	hasH264 := false
	hasH265 := false
	for _, tr := range tracks {
		if tr.isAudio {
			continue
		}
		if tr.isH265 {
			hasH265 = true
		} else {
			hasH264 = true
		}
	}
	if hasH264 {
		compatibleBrands = append(compatibleBrands, mp4.CompatibleBrandElem{CompatibleBrand: [4]byte{'a', 'v', 'c', '1'}})
	}
	if hasH265 {
		compatibleBrands = append(compatibleBrands, mp4.CompatibleBrandElem{CompatibleBrand: [4]byte{'h', 'e', 'v', '1'}})
	}

	ftyp := &mp4.Ftyp{
		MajorBrand:       [4]byte{'i', 's', 'o', 'm'},
		MinorVersion:     0,
		CompatibleBrands: compatibleBrands,
	}
	if _, err := mp4.Marshal(w, ftyp, mp4.Context{}); err != nil {
		return 0, err
	}
	if _, err := w.EndBox(); err != nil {
		return 0, err
	}
	_ = bi

	end, _ := w.Seek(0, 1)
	return end - start, nil
}

func writeMoov(w *mp4.Writer, tracks []*track) error {
	_, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("moov")})
	if err != nil {
		return err
	}
	if err := writeMvhd(w, tracks); err != nil {
		return err
	}
	origin := earliestTrackTime(tracks)
	for _, tr := range tracks {
		if err := writeTrak(w, tr, trackOffsetMs(tr, origin)); err != nil {
			return err
		}
	}
	_, err = w.EndBox()
	return err
}

func writeMvhd(w *mp4.Writer, tracks []*track) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mvhd")})
	if err != nil {
		return err
	}

	nextID := uint32(1)
	maxDur := uint32(0)
	origin := earliestTrackTime(tracks)
	for _, tr := range tracks {
		if uint32(tr.id) >= nextID {
			nextID = uint32(tr.id) + 1
		}
		d := movieTrackDurationMs(tr, trackOffsetMs(tr, origin))
		if d > maxDur {
			maxDur = d
		}
	}

	mvhd := &mp4.Mvhd{
		Timescale:   defaultTimescale,
		DurationV0:  maxDur,
		Rate:        0x00010000,
		Volume:      0x0100,
		NextTrackID: nextID,
		Matrix: [9]int32{
			0x00010000, 0, 0,
			0, 0x00010000, 0,
			0, 0, 0x40000000,
		},
	}
	if _, err := mp4.Marshal(w, mvhd, mp4.Context{}); err != nil {
		return err
	}
	_, err = w.EndBox()
	_ = bi
	return err
}

func writeTrak(w *mp4.Writer, tr *track, offset uint32) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("trak")})
	if err != nil {
		return err
	}

	// tkhd
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("tkhd")})
	if err != nil {
		return err
	}
	tkhd := &mp4.Tkhd{
		TrackID:    uint32(tr.id),
		DurationV0: movieTrackDurationMs(tr, offset),
		Width:      uint32(tr.width) << 16,
		Height:     uint32(tr.height) << 16,
		Matrix: [9]int32{
			0x00010000, 0, 0,
			0, 0x00010000, 0,
			0, 0, 0x40000000,
		},
	}
	if _, err := mp4.Marshal(w, tkhd, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi2

	if offset > 0 || (tr.isAudio && tr.audioCodec == "opus") {
		if err := writeTrackEdit(w, tr, offset); err != nil {
			return err
		}
	}
	// mdia
	if err := writeMdia(w, tr); err != nil {
		return err
	}

	_, err = w.EndBox()
	_ = bi
	return err
}

func writeMdia(w *mp4.Writer, tr *track) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mdia")})
	if err != nil {
		return err
	}

	// mdhd
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mdhd")})
	if err != nil {
		return err
	}
	mdhd := &mp4.Mdhd{
		Timescale: trackTimescale(tr),
		Language:  [3]byte{0x15, 0xC0, 0x00}, // 'und' packed
	}
	duration := trackDurationTicks(tr)
	if duration > math.MaxUint32 {
		mdhd.SetVersion(1)
		mdhd.DurationV1 = duration
	} else {
		mdhd.DurationV0 = uint32(duration)
	}
	if _, err := mp4.Marshal(w, mdhd, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi2

	// hdlr
	bi3, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hdlr")})
	if err != nil {
		return err
	}
	hdlr := &mp4.Hdlr{
		HandlerType: [4]byte{'v', 'i', 'd', 'e'},
		Name:        "VideoHandler\x00",
	}
	if tr.isAudio {
		hdlr.HandlerType = [4]byte{'s', 'o', 'u', 'n'}
		hdlr.Name = "SoundHandler\x00"
	}
	if _, err := mp4.Marshal(w, hdlr, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi3

	// minf
	if err := writeMinf(w, tr); err != nil {
		return err
	}

	_, err = w.EndBox()
	_ = bi
	return err
}

func writeMinf(w *mp4.Writer, tr *track) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("minf")})
	if err != nil {
		return err
	}

	// vmhd (video) or smhd (audio)
	if tr.isAudio {
		bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("smhd")})
		if err != nil {
			return err
		}
		if _, err := mp4.Marshal(w, &mp4.Smhd{}, mp4.Context{}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil {
			return err
		}
		_ = bi2
	} else {
		bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("vmhd")})
		if err != nil {
			return err
		}
		if _, err := mp4.Marshal(w, &mp4.Vmhd{Graphicsmode: 0}, mp4.Context{}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil {
			return err
		}
		_ = bi2
	}

	// dinf > dref > url
	bi3, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("dinf")})
	if err != nil {
		return err
	}
	bi4, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("dref")})
	if err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Dref{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	bi5, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("url ")})
	if err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Url{Location: ""}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi5
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi4
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi3

	// stbl
	if err := writeStbl(w, tr); err != nil {
		return err
	}

	_, err = w.EndBox()
	_ = bi
	return err
}

func writeStbl(w *mp4.Writer, tr *track) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stbl")})
	if err != nil {
		return err
	}

	// stsd > hvc1 > hvcC (HEVC) or avc1 > avcC (H.264)
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stsd")})
	if err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stsd{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	if tr.isAudio {
		if tr.audioCodec == "opus" {
			if err := writeOpusSampleEntry(w); err != nil {
				return err
			}
		} else if tr.audioCodec == "g711" {
			if err := writeG711SampleEntry(w, tr); err != nil {
				return err
			}
		} else {
			if err := writeAACSampleEntry(w, tr); err != nil {
				return err
			}
		}
	} else if tr.isH265 {
		if err := writeH265SampleEntry(w, tr); err != nil {
			return err
		}
	} else {
		if err := writeH264SampleEntry(w, tr); err != nil {
			return err
		}
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi2

	// stts
	bi6, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stts")})
	if err != nil {
		return err
	}
	sttsEntries := make([]mp4.SttsEntry, len(tr.samples))
	for i, s := range tr.samples {
		sttsEntries[i] = mp4.SttsEntry{
			SampleCount: 1,
			SampleDelta: durationTicks(s.duration, trackTimescale(tr)),
		}
	}
	if _, err := mp4.Marshal(w, &mp4.Stts{EntryCount: uint32(len(sttsEntries)), Entries: sttsEntries}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi6

	if err := writeCTTS(w, tr); err != nil {
		return err
	}
	if err := writeSTSS(w, tr); err != nil {
		return err
	}

	if tr.isAudio && tr.audioCodec == "opus" {
		if err := writeOpusRecovery(w, tr); err != nil {
			return err
		}
	}

	// stsc — one sample per chunk so audio/video can be interleaved in mdat.
	bi7, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stsc")})
	if err != nil {
		return err
	}
	stscEntries := []mp4.StscEntry{
		{FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1},
	}
	if len(tr.samples) == 0 {
		stscEntries = nil
	}
	if _, err := mp4.Marshal(w, &mp4.Stsc{EntryCount: uint32(len(stscEntries)), Entries: stscEntries}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi7

	// stsz
	bi8, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stsz")})
	if err != nil {
		return err
	}
	sizes := make([]uint32, len(tr.samples))
	for i, s := range tr.samples {
		sizes[i] = s.size
	}
	if _, err := mp4.Marshal(w, &mp4.Stsz{SampleSize: 0, SampleCount: uint32(len(sizes)), EntrySize: sizes}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi8

	needCo64 := false
	for _, s := range tr.samples {
		if s.offset > math.MaxUint32 {
			needCo64 = true
			break
		}
	}
	if needCo64 {
		bi9, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("co64")})
		if err != nil {
			return err
		}
		offsets := make([]uint64, len(tr.samples))
		for i, s := range tr.samples {
			offsets[i] = uint64(s.offset)
		}
		if _, err := mp4.Marshal(w, &mp4.Co64{EntryCount: uint32(len(offsets)), ChunkOffset: offsets}, mp4.Context{}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil {
			return err
		}
		_ = bi9
	} else {
		bi9, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stco")})
		if err != nil {
			return err
		}
		stco := &mp4.Stco{EntryCount: 0, ChunkOffset: nil}
		if len(tr.samples) > 0 {
			offsets := make([]uint32, len(tr.samples))
			for i, s := range tr.samples {
				offsets[i] = uint32(s.offset)
			}
			stco.EntryCount = uint32(len(offsets))
			stco.ChunkOffset = offsets
		}
		if _, err := mp4.Marshal(w, stco, mp4.Context{}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil {
			return err
		}
		_ = bi9
	}

	_, err = w.EndBox()
	_ = bi
	return err
}

// writeCTTS writes composition offsets when any sample has PTS != DTS.
// Tracks with a zero offset omit the box, matching files written before ctts existed.
func writeCTTS(w *mp4.Writer, tr *track) error {
	if tr == nil || tr.isAudio || len(tr.samples) == 0 {
		return nil
	}
	needed := false
	negative := false
	entries := make([]mp4.CttsEntry, len(tr.samples))
	for i, s := range tr.samples {
		ms := s.cts.Milliseconds()
		if ms != 0 {
			needed = true
		}
		if ms < 0 {
			negative = true
		}
		entries[i] = mp4.CttsEntry{
			SampleCount:    1,
			SampleOffsetV0: uint32(ms),
			SampleOffsetV1: int32(ms),
		}
	}
	if !needed {
		return nil
	}
	box := &mp4.Ctts{EntryCount: uint32(len(entries)), Entries: entries}
	if negative {
		box.SetVersion(1)
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("ctts")}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// writeSTSS lists IDR/IRAP sample numbers (1-based).
// A missing stss means every sample is a sync sample, so players seek onto P-frames.
// The box is omitted when every sample is a sync sample, which is the same meaning.
func writeSTSS(w *mp4.Writer, tr *track) error {
	if tr == nil || tr.isAudio || len(tr.samples) == 0 {
		return nil
	}
	nums := make([]uint32, 0, len(tr.samples))
	for i, s := range tr.samples {
		if s.sync {
			nums = append(nums, uint32(i+1))
		}
	}
	if len(nums) == 0 || len(nums) == len(tr.samples) {
		return nil
	}
	box := &mp4.Stss{EntryCount: uint32(len(nums)), SampleNumber: nums}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStss()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// isSyncNAL reports an H.264 IDR or an H.265 IRAP (BLA/IDR/CRA).
func isSyncNAL(nal []byte, isH265 bool) bool {
	if len(nal) == 0 {
		return false
	}
	if isH265 {
		nalType := (nal[0] >> 1) & 0x3F
		return nalType >= 16 && nalType <= 21
	}
	return nal[0]&0x1F == 5
}

// writeH264SampleEntry writes avc1 + avcC boxes for H.264 tracks.
func writeH264SampleEntry(w *mp4.Writer, tr *track) error {
	bi3, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avc1")})
	if err != nil {
		return err
	}
	avc1 := &mp4.VisualSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("avc1")},
			DataReferenceIndex: 1,
		},
		Width:           uint16(tr.width),
		Height:          uint16(tr.height),
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
	}
	if _, err := mp4.Marshal(w, avc1, mp4.Context{}); err != nil {
		return err
	}
	// avcC
	bi4, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avcC")})
	if err != nil {
		return err
	}
	avcC := &mp4.AVCDecoderConfiguration{
		AnyTypeBox:                 mp4.AnyTypeBox{Type: mp4.StrToBoxType("avcC")},
		ConfigurationVersion:       1,
		Profile:                    tr.sps[1],
		ProfileCompatibility:       tr.sps[2],
		Level:                      tr.sps[3],
		LengthSizeMinusOne:         3,
		NumOfSequenceParameterSets: 1,
		SequenceParameterSets: []mp4.AVCParameterSet{
			{Length: uint16(len(tr.sps)), NALUnit: tr.sps},
		},
		NumOfPictureParameterSets: 1,
		PictureParameterSets: []mp4.AVCParameterSet{
			{Length: uint16(len(tr.pps)), NALUnit: tr.pps},
		},
	}
	if _, err := mp4.Marshal(w, avcC, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi4
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi3
	return nil
}

// writeH265SampleEntry writes hvc1 + hvcC boxes for H.265/HEVC tracks.
func writeH265SampleEntry(w *mp4.Writer, tr *track) error {
	bi3, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hvc1")})
	if err != nil {
		return err
	}
	hvc1 := &mp4.VisualSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("hvc1")},
			DataReferenceIndex: 1,
		},
		Width:           uint16(tr.width),
		Height:          uint16(tr.height),
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
	}
	if _, err := mp4.Marshal(w, hvc1, mp4.Context{}); err != nil {
		return err
	}
	// hvcC
	bi4, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hvcC")})
	if err != nil {
		return err
	}
	hvcC := buildHvcC(tr.vps, tr.sps, tr.pps)
	if _, err := mp4.Marshal(w, hvcC, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi4
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi3
	return nil
}

// writeAACSampleEntry writes mp4a + esds boxes for AAC audio tracks.
// The esds box contains the AudioSpecificConfig from audioConfig.
func writeAACSampleEntry(w *mp4.Writer, tr *track) error {
	bi3, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mp4a")})
	if err != nil {
		return err
	}

	// Parse AudioSpecificConfig to extract channel count and sample rate.
	// For AAC-LC: 2 bytes. Format: audioObjectType(5) + samplingFreqIndex(4) + channelConfig(4) + ...
	channelCount := uint16(2) // default stereo
	sampleRate := uint32(44100)
	var asc mpeg4audio.AudioSpecificConfig
	if err := asc.Unmarshal(tr.audioConfig); err == nil {
		sampleRate = uint32(asc.SampleRate)
		if asc.ChannelCount > 0 {
			channelCount = uint16(asc.ChannelCount)
		}
	}

	mp4a := &mp4.AudioSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("mp4a")},
			DataReferenceIndex: 1,
		},
		EntryVersion: 0,
		ChannelCount: channelCount,
		SampleSize:   16,
		SampleRate:   sampleRate << 16, // fixed-point 16.16
	}
	if _, err := mp4.Marshal(w, mp4a, mp4.Context{}); err != nil {
		return err
	}

	// esds box
	bi4, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("esds")})
	if err != nil {
		return err
	}
	esds := buildEsds(tr.audioConfig)
	if _, err := mp4.Marshal(w, esds, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi4

	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi3
	return nil
}

// writeG711SampleEntry writes ulaw (μ-law) or alaw (A-law) sample entry for G.711 audio.
// G.711 is raw PCM — no esds or codec config boxes needed.
// Written as raw bytes since go-mp4 only registers AudioSampleEntry for mp4a/enca.
func writeG711SampleEntry(w *mp4.Writer, tr *track) error {
	boxType := mp4.StrToBoxType("ulaw")
	if !tr.g711MULaw {
		boxType = mp4.StrToBoxType("alaw")
	}

	bi, err := w.StartBox(&mp4.BoxInfo{Type: boxType})
	if err != nil {
		return err
	}

	sampleRate := uint32(tr.g711Rate)
	if sampleRate == 0 {
		sampleRate = 8000
	}

	// Write AudioSampleEntry fields manually (same layout as mp4a without esds):
	// reserved[6] + data_reference_index[2] + entry_version[2] + reserved[6] +
	// channel_count[2] + sample_size[2] + pre_defined[2] + reserved[2] + sample_rate[4]
	buf := make([]byte, 28)
	// bytes 6-7: data_reference_index = 1
	buf[7] = 0x01
	// bytes 16-17: channel_count = 1
	buf[17] = 0x01
	// bytes 18-19: sample_size = 8
	buf[19] = 0x08
	// bytes 24-27: sample_rate = fixed-point 16.16
	rateFixed := sampleRate << 16
	buf[24] = byte(rateFixed >> 24)
	buf[25] = byte(rateFixed >> 16)
	buf[26] = byte(rateFixed >> 8)
	buf[27] = byte(rateFixed)

	if _, err := w.Write(buf); err != nil {
		return err
	}

	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi
	return nil
}

// buildEsds constructs an esds (Elementary Stream Descriptor) box for AAC.
// Structure: ES_Descriptor > DecoderConfigDescriptor > DecSpecificInfoTag(AudioSpecificConfig) + SLConfigDescriptor
func buildEsds(audioConfig []byte) *mp4.Esds {
	return &mp4.Esds{
		FullBox: mp4.FullBox{Version: 0},
		Descriptors: []mp4.Descriptor{
			{
				Tag:  mp4.ESDescrTag,
				Size: uint32(25 + len(audioConfig)),
				ESDescriptor: &mp4.ESDescriptor{
					ESID:           1,
					StreamPriority: 0,
				},
				DecoderConfigDescriptor: nil,
			},
			{
				Tag:  mp4.DecoderConfigDescrTag,
				Size: uint32(13 + len(audioConfig)),
				DecoderConfigDescriptor: &mp4.DecoderConfigDescriptor{
					ObjectTypeIndication: 0x40, // Audio ISO/IEC 14496-3 (AAC)
					StreamType:           0x05, // AudioStream
					UpStream:             false,
					Reserved:             true,
					BufferSizeDB:         0,
					MaxBitrate:           128000,
					AvgBitrate:           128000,
				},
			},
			{
				Tag:  mp4.DecSpecificInfoTag,
				Size: uint32(len(audioConfig)),
				Data: audioConfig,
			},
			{
				Tag:  mp4.SLConfigDescrTag,
				Size: 1,
				Data: []byte{0x02}, // predefined: use timestamps
			},
		},
	}
}

// buildHvcC constructs an HvcC (HEVCDecoderConfigurationRecord) from VPS, SPS, PPS.
func buildHvcC(vps, sps, pps []byte) *mp4.HvcC {
	profile := uint8(0)
	if len(sps) > 1 {
		profile = sps[1]
	}
	level := uint8(0)
	if len(sps) > 12 {
		level = sps[12]
	}
	return &mp4.HvcC{
		ConfigurationVersion:        1,
		GeneralProfileSpace:         0,
		GeneralTierFlag:             false,
		GeneralProfileIdc:           profile,
		GeneralProfileCompatibility: [32]bool{}, // zeroed
		GeneralConstraintIndicator:  [6]uint8{},
		GeneralLevelIdc:             level,
		Reserved1:                   15,
		MinSpatialSegmentationIdc:   0,
		Reserved2:                   63,
		ParallelismType:             0,
		Reserved3:                   63,
		ChromaFormatIdc:             1,
		Reserved4:                   31,
		BitDepthLumaMinus8:          0,
		Reserved5:                   31,
		BitDepthChromaMinus8:        0,
		AvgFrameRate:                0,
		ConstantFrameRate:           0,
		NumTemporalLayers:           1,
		TemporalIdNested:            1,
		LengthSizeMinusOne:          3,
		NumOfNaluArrays:             3,
		NaluArrays: []mp4.HEVCNaluArray{
			{Completeness: true, NaluType: 32, NumNalus: 1, Nalus: []mp4.HEVCNalu{{Length: uint16(len(vps)), NALUnit: vps}}},
			{Completeness: true, NaluType: 33, NumNalus: 1, Nalus: []mp4.HEVCNalu{{Length: uint16(len(sps)), NALUnit: sps}}},
			{Completeness: true, NaluType: 34, NumNalus: 1, Nalus: []mp4.HEVCNalu{{Length: uint16(len(pps)), NALUnit: pps}}},
		},
	}
}

// --- Helpers ---

func trackDurationMs(tr *track) uint32 {
	if tr.isAudio && tr.audioCodec == "opus" {
		ms := trackDurationTicks(tr) / (opusTimescale / defaultTimescale)
		if ms > math.MaxUint32 {
			return math.MaxUint32
		}
		return uint32(ms)
	}
	d := uint32(0)
	for _, s := range tr.samples {
		d += uint32(s.duration.Milliseconds())
	}
	return d
}

func trackTimescale(tr *track) uint32 {
	if tr.isAudio && tr.audioCodec == "opus" {
		return opusTimescale
	}
	return defaultTimescale
}

func durationTicks(duration time.Duration, scale uint32) uint32 {
	if duration <= 0 {
		return 0
	}
	seconds := uint64(duration / time.Second)
	remainder := uint64(duration % time.Second)
	ticks := seconds*uint64(scale) + remainder*uint64(scale)/uint64(time.Second)
	if ticks > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(ticks)
}

func trackDurationTicks(tr *track) uint64 {
	var ticks uint64
	for _, sample := range tr.samples {
		ticks += uint64(durationTicks(sample.duration, trackTimescale(tr)))
	}
	return ticks
}

// All tracks share the earliest first decode timestamp as their movie origin.
func earliestTrackTime(tracks []*track) time.Duration {
	var earliest time.Duration
	found := false
	for _, tr := range tracks {
		if len(tr.samples) > 0 && (!found || tr.samples[0].pts < earliest) {
			earliest, found = tr.samples[0].pts, true
		}
	}
	return earliest
}

func trackOffsetMs(tr *track, origin time.Duration) uint32 {
	if len(tr.samples) == 0 {
		return 0
	}
	delta := tr.samples[0].pts.Milliseconds() - origin.Milliseconds()
	if delta <= 0 {
		return 0
	}
	if delta > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(delta)
}

func movieTrackDurationMs(tr *track, offset uint32) uint32 {
	duration := uint64(trackDurationMs(tr)) + uint64(offset)
	if tr.opusPrimed {
		duration -= uint64(opusPriming.Milliseconds())
	}
	if duration > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(duration)
}

// --- SPS Resolution Parser ---

// bitReader reads bits from a byte slice, MSB first.
type bitReader struct {
	data   []byte
	offset int
}

func (r *bitReader) readBit() int {
	if r.offset >= len(r.data)*8 {
		return 0
	}
	byteIdx := r.offset / 8
	bitIdx := 7 - (r.offset % 8)
	r.offset++
	return int((r.data[byteIdx] >> bitIdx) & 1)
}

func (r *bitReader) readBits(n int) int {
	var val int
	for i := 0; i < n; i++ {
		val = (val << 1) | r.readBit()
	}
	return val
}

// readUE reads an unsigned Exp-Golomb coded value.
func (r *bitReader) readUE() int {
	leadingZeros := 0
	for r.readBit() == 0 {
		leadingZeros++
		if leadingZeros > 32 {
			return 0
		}
	}
	if leadingZeros == 0 {
		return 0
	}
	return (1 << leadingZeros) - 1 + r.readBits(leadingZeros)
}

// readSE reads a signed Exp-Golomb coded value.
func (r *bitReader) readSE() int {
	val := r.readUE()
	if val%2 == 0 {
		return -(val / 2)
	}
	return (val + 1) / 2
}

// removeEmulationPrevention removes H.264 emulation prevention bytes (0x00 0x00 0x03).
func removeEmulationPrevention(data []byte) []byte {
	var result []byte
	i := 0
	for i < len(data) {
		if i+2 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 3 {
			result = append(result, 0, 0)
			i += 3
		} else {
			result = append(result, data[i])
			i++
		}
	}
	return result
}

// parseSPSResolution extracts width and height from an H.264 SPS NAL unit.
// Returns (0, 0) if parsing fails.
func parseSPSResolution(sps []byte) (width, height int) {
	if len(sps) < 8 {
		return 0, 0
	}

	// Remove emulation prevention bytes, skip NAL header byte.
	rbsp := removeEmulationPrevention(sps[1:])
	if len(rbsp) < 4 {
		return 0, 0
	}

	r := &bitReader{data: rbsp}

	// profile_idc (8 bits)
	profileIDC := r.readBits(8)
	// constraint_set_flags (8 bits)
	r.readBits(8)
	// level_idc (8 bits)
	r.readBits(8)

	// seq_parameter_set_id
	r.readUE()

	// High profile and extensions require additional fields.
	highProfile := profileIDC == 100 || profileIDC == 110 || profileIDC == 122 ||
		profileIDC == 244 || profileIDC == 44 || profileIDC == 83 ||
		profileIDC == 86 || profileIDC == 118 || profileIDC == 128 ||
		profileIDC == 138 || profileIDC == 139 || profileIDC == 134

	chromaFormatIDC := 1
	if highProfile {
		chromaFormatIDC = r.readUE()
		if chromaFormatIDC == 3 {
			r.readBit() // separate_colour_plane_flag
		}
		r.readUE()  // bit_depth_luma_minus8
		r.readUE()  // bit_depth_chroma_minus8
		r.readBit() // qpprime_y_zero_transform_bypass_flag
		scalingPresent := r.readBit()
		if scalingPresent == 1 {
			count := 8
			if chromaFormatIDC == 3 {
				count = 12
			}
			for i := 0; i < count; i++ {
				present := r.readBit()
				if present == 1 {
					size := 16
					if i >= 6 {
						size = 64
					}
					lastScale := 8
					for j := 0; j < size; j++ {
						delta := r.readSE()
						nextScale := (lastScale + delta + 256) % 256
						if nextScale == 0 {
							nextScale = 256
						}
						lastScale = nextScale
					}
				}
			}
		}
	}

	// log2_max_frame_num_minus4
	r.readUE()

	// pic_order_cnt_type
	picOrderCntType := r.readUE()
	if picOrderCntType == 0 {
		r.readUE() // log2_max_pic_order_cnt_lsb_minus4
	} else if picOrderCntType == 1 {
		r.readBit() // delta_pic_order_always_zero_flag
		r.readSE()  // offset_for_non_ref_pic
		r.readSE()  // offset_for_top_to_bottom_field
		numRefFrames := r.readUE()
		for i := 0; i < numRefFrames; i++ {
			r.readSE()
		}
	}

	// max_num_ref_frames
	r.readUE()
	// gaps_in_frame_num_value_allowed_flag
	r.readBit()

	// pic_width_in_mbs_minus1
	picWidthInMbs := r.readUE() + 1
	// pic_height_in_map_units_minus1
	picHeightInMapUnits := r.readUE() + 1
	// frame_mbs_only_flag
	frameMbsOnly := r.readBit()
	if frameMbsOnly == 0 {
		r.readBit() // mb_adaptive_frame_field_flag
	}
	// direct_8x8_inference_flag
	r.readBit()
	// frame_cropping_flag
	frameCropping := r.readBit()

	var cropLeft, cropRight, cropTop, cropBottom int
	if frameCropping == 1 {
		cropLeftMinus1 := r.readUE()
		cropRightMinus1 := r.readUE()
		cropTopMinus1 := r.readUE()
		cropBottomMinus1 := r.readUE()

		var cropUnitX, cropUnitY int
		if chromaFormatIDC == 0 {
			cropUnitX, cropUnitY = 1, 1
		} else if chromaFormatIDC == 1 {
			cropUnitX, cropUnitY = 2, 2
		} else if chromaFormatIDC == 2 {
			cropUnitX, cropUnitY = 2, 1
		} else {
			cropUnitX, cropUnitY = 1, 1
		}
		cropLeft = cropUnitX * cropLeftMinus1
		cropRight = cropUnitX * cropRightMinus1
		cropTop = cropUnitY * cropTopMinus1
		cropBottom = cropUnitY * cropBottomMinus1
	}

	width = picWidthInMbs*16 - cropLeft - cropRight
	height = (2-frameMbsOnly)*picHeightInMapUnits*16 - cropTop - cropBottom

	if width <= 0 || height <= 0 || width > 8192 || height > 8192 {
		return 0, 0
	}
	return width, height
}

// parseHEVCSPSResolution extracts width and height from an HEVC SPS NAL unit.
// HEVC SPS has a 2-byte NAL header, then: sps_video_parameter_set_id(4),
// sps_max_sub_layers_minus1(3), sps_temporal_id_nesting_flag(1),
// profile_tier_level(88+ bits for max_sub_layers=1),
// sps_seq_parameter_set_id(UE), chroma_format_idc(UE),
// pic_width_in_luma_samples(UE), pic_height_in_luma_samples(UE).
// Returns (0, 0) if parsing fails.
func parseHEVCSPSResolution(sps []byte) (width, height int) {
	if len(sps) < 8 {
		return 0, 0
	}
	rbsp := removeEmulationPrevention(sps[2:]) // skip 2-byte NAL header
	if len(rbsp) < 13 {
		return 0, 0
	}
	r := &bitReader{data: rbsp}
	// sps_video_parameter_set_id (4 bits)
	r.readBits(4)
	// sps_max_sub_layers_minus1 (3 bits)
	maxSubLayersMinus1 := r.readBits(3)
	// sps_temporal_id_nesting_flag (1 bit)
	r.readBit()
	// profile_tier_level: skip general_profile_space(2) + general_tier_flag(1) + general_profile_idc(5)
	r.readBits(8)
	// general_profile_compatibility_flag[32]: 32 bits
	r.readBits(32)
	// general constraint indicator flags: 48 bits
	r.readBits(48)
	// general_level_idc: 8 bits
	r.readBits(8)
	// sub-layer profile_present/level_present flags: 2 bits per sub-layer (skip)
	for i := 0; i < maxSubLayersMinus1; i++ {
		r.readBits(2)
	}
	if maxSubLayersMinus1 > 0 {
		// sub_layer_level_present_flag: 1 bit per sub-layer
		for i := 0; i < maxSubLayersMinus1; i++ {
			r.readBit()
		}
	}
	// sps_seq_parameter_set_id (UE)
	r.readUE()
	// chroma_format_idc (UE)
	chromaFormatIDC := r.readUE()
	if chromaFormatIDC == 3 {
		r.readBit() // separate_colour_plane_flag
	}
	// pic_width_in_luma_samples (UE)
	width = r.readUE()
	// pic_height_in_luma_samples (UE)
	height = r.readUE()
	if width <= 0 || height <= 0 || width > 8192 || height > 8192 {
		return 0, 0
	}
	return width, height
}

// stripAnnexBPrefix removes a 3- or 4-byte Annex-B start code if present.
// Recorders typically pass a raw NAL; tests and some callers pass Annex-B.
func stripAnnexBPrefix(data []byte) []byte {
	switch {
	case len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1:
		return data[4:]
	case len(data) >= 3 && data[0] == 0 && data[1] == 0 && data[2] == 1:
		return data[3:]
	default:
		return data
	}
}

// Opus-in-ISOBMFF uses an Opus sample entry and a dOps configuration box.
// RTP Opus has a 48 kHz clock. The first 80 ms primes the decoder. Mapping family 0
// covers mono/stereo streams; the receiver exposes a stereo output track.
func writeOpusSampleEntry(w *mp4.Writer) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("Opus")}); err != nil {
		return err
	}
	data := make([]byte, 28)
	data[7] = 1
	data[17] = 2
	data[19] = 16
	binary.BigEndian.PutUint32(data[24:], 48000<<16)
	if _, err := w.Write(data); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("dOps")}); err != nil {
		return err
	}
	cfg := make([]byte, 11)
	cfg[1] = 2
	binary.BigEndian.PutUint16(cfg[2:], 3840) // 80 ms decoder pre-roll
	binary.BigEndian.PutUint32(cfg[4:], 48000)
	if _, err := w.Write(cfg); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// Opus requires 80 ms recovery after seeking. Distances are sample counts,
// calculated from packet durations rather than assuming 20 ms packets.
func writeOpusRecovery(w *mp4.Writer, tr *track) error {
	distances := []int16{}
	indices := make([]uint32, len(tr.samples))
	for i := range tr.samples {
		duration := time.Duration(0)
		count := 0
		for j := i - 1; j >= 0 && duration < 80*time.Millisecond; j-- {
			duration += tr.samples[j].duration
			count++
		}
		if count == 0 {
			count = 1
		}
		distance := int16(-count)
		index := 0
		for j, d := range distances {
			if d == distance {
				index = j + 1
				break
			}
		}
		if index == 0 {
			distances = append(distances, distance)
			index = len(distances)
		}
		indices[i] = uint32(index)
	}
	description := make([]byte, 16+2*len(distances))
	description[0] = 1
	copy(description[4:8], "roll")
	binary.BigEndian.PutUint32(description[8:], 2)
	binary.BigEndian.PutUint32(description[12:], uint32(len(distances)))
	for i, d := range distances {
		binary.BigEndian.PutUint16(description[16+2*i:], uint16(d))
	}
	if err := writeRawBox(w, "sgpd", description); err != nil {
		return err
	}
	type run struct{ count, index uint32 }
	runs := []run{}
	for _, index := range indices {
		if len(runs) > 0 && runs[len(runs)-1].index == index {
			runs[len(runs)-1].count++
		} else {
			runs = append(runs, run{1, index})
		}
	}
	groups := make([]byte, 12+8*len(runs))
	copy(groups[4:8], "roll")
	binary.BigEndian.PutUint32(groups[8:], uint32(len(runs)))
	for i, r := range runs {
		binary.BigEndian.PutUint32(groups[12+8*i:], r.count)
		binary.BigEndian.PutUint32(groups[16+8*i:], r.index)
	}
	return writeRawBox(w, "sbgp", groups)
}
func writeRawBox(w *mp4.Writer, kind string, data []byte) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType(kind)}); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// An empty edit preserves the track offset; Opus media starts after the synthetic priming.
func writeTrackEdit(w *mp4.Writer, tr *track, offset uint32) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("edts")}); err != nil {
		return err
	}
	duration := trackDurationMs(tr)
	skip := uint32(0)
	if tr.isAudio && tr.audioCodec == "opus" {
		skip = 80
		if duration < skip {
			skip = duration
		}
	}
	gap := uint64(offset)
	if gap > math.MaxUint32 {
		gap = math.MaxUint32
	}
	data := make([]byte, 32)
	binary.BigEndian.PutUint32(data[4:], 2)
	binary.BigEndian.PutUint32(data[8:], uint32(gap))
	binary.BigEndian.PutUint32(data[12:], math.MaxUint32)
	binary.BigEndian.PutUint16(data[16:], 1)
	binary.BigEndian.PutUint32(data[20:], duration-skip)
	mediaSkip := uint32(uint64(skip) * uint64(trackTimescale(tr)) / defaultTimescale)
	binary.BigEndian.PutUint32(data[24:], mediaSkip)
	binary.BigEndian.PutUint16(data[28:], 1)
	if err := writeRawBox(w, "elst", data); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// SampleTimescales reports the actual mdhd time bases for populated tracks.
// A configured track without samples is not evidence of recorded media.
func (m *MP4Muxer) SampleTimescales() (video, audio uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tracks {
		if len(t.samples) == 0 {
			continue
		}
		if t.isAudio {
			audio = trackTimescale(t)
		} else {
			video = trackTimescale(t)
		}
	}
	return
}

// TrackHash fingerprints codec initialization, not packet data or segment length.
func (m *MP4Muxer) TrackHash() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := sha256.New()
	for _, t := range m.tracks {
		fmt.Fprintf(h, "%t:%x:%x:%x:%t:%s:%x:%t:%d:%d;", t.isH265, t.vps, t.sps, t.pps, t.isAudio, t.audioCodec, t.audioConfig, t.g711MULaw, t.g711Rate, trackTimescale(t))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
