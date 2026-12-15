package merge

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/abema/go-mp4"
	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
)

// SegmentInfo contains parsed metadata and sample table from an MP4 segment.
type SegmentInfo struct {
	Codec         string // "h264" or "h265"
	SPS           []byte // H.264 only
	PPS           []byte // H.264 only
	VPS           []byte // H.265 only
	Timescale     uint32
	Width         uint16 // coded video width (from the source visual sample entry)
	Height        uint16 // coded video height
	SampleCount   int
	TotalDuration time.Duration
	MdatOffset    int64 // file offset of mdat box header
	MdatSize      int64 // total mdat box size including header
	MoovOffset    int64 // file offset of the top-level moov box
	MoovSize      int64 // moov box size including header
	Samples       []SampleEntry
	FilePath      string // source file path for data reading

	// Timeline offsets map media decode zero onto movie time for players.
	// Only the common leading-empty plus unit-rate start edit is supported.
	VideoTimelineOffset time.Duration
	AudioTimelineOffset time.Duration

	// UnsupportedAudio is distinct from silence: regrouping this segment
	// with the AAC-only writer would otherwise discard existing audio.
	UnsupportedAudio bool
	// G711 indicates a sole A-law or mu-law track eligible for VOD derivation.
	G711 bool
	G726 bool // private packet archive; requires continuous predictor history
	// AudioData is playback-only derived AAC; sample offsets index this slice.
	AudioData []byte

	// Audio track fields (populated for a supported AAC track).
	HasAudio         bool
	AudioConfig      []byte // AAC AudioSpecificConfig bytes
	AudioTimescale   uint32
	AudioSampleCount int
	AudioSamples     []SampleEntry
}

// SampleEntry describes a single media sample within mdat.
type SampleEntry struct {
	Offset            int64  // absolute file offset of sample data
	Size              uint32 // size of sample data
	Duration          uint32 // in timescale units
	IsKeyFrame        bool
	CompositionOffset int64 // PTS minus DTS in track ticks; ctts v0 is unsigned.
}

// trackAccum collects per-track data during MP4 box structure walking.
type trackAccum struct {
	handlerType [4]byte // 'vide' or 'soun'
	timescale   uint32
	edit        *mp4.Elst

	// Video codec fields
	codec         string
	sps, pps      []byte
	vps           []byte
	width, height uint16

	// Audio codec fields
	audioConfig []byte
	isAAC       bool
	audioEntry  string
	entryCount  uint32

	// Sample table fields
	sttsEntries []mp4.SttsEntry
	ctts        *mp4.Ctts
	stss        *mp4.Stss
	stszSizes   []uint32 // per-sample sizes (used when SampleSize == 0)
	stszUniform uint32   // uniform size (when SampleSize != 0)
	sampleCount uint32
	hasStsz     bool
	stscEntries []mp4.StscEntry
	stcoOffsets []uint32
	co64Offsets []uint64
}

// ParseSegment reads an MP4 file and extracts codec config, sample tables,
// and mdat location. Uses file seeking — does not load the entire file.
func ParseSegment(filePath string) (*SegmentInfo, error) {
	return parseSegment(filePath, true)
}

// ParseSegmentTables reads codec config and sample tables without scanning
// the media payload for keyframes. It uses the sync sample table instead.
func ParseSegmentTables(filePath string) (*SegmentInfo, error) {
	return parseSegment(filePath, false)
}

func parseSegment(filePath string, detectKeys bool) (*SegmentInfo, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer f.Close()

	// Get file size for validation against corrupted box headers.
	fileInfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	fileSize := fileInfo.Size()

	// Per-track accumulators.
	var (
		mdatOffset     int64
		mdatSize       int64
		moovOffset     int64
		moovSize       int64
		movieTimescale uint32
		tracks         []*trackAccum
		current        *trackAccum
	)

	_, err = mp4.ReadBoxStructure(f, func(h *mp4.ReadHandle) (interface{}, error) {
		boxType := h.BoxInfo.Type.String()

		// Skip mdat at any nesting level — it can be very large and must
		// never be loaded into memory. Record its offset/size for later seeking.
		if boxType == "mdat" {
			if len(h.Path) == 1 { // top-level mdat
				mdatOffset = int64(h.BoxInfo.Offset)
				mdatSize = int64(h.BoxInfo.Size)
			}
			return nil, nil
		}
		if boxType == "moov" && len(h.Path) == 1 {
			moovOffset = int64(h.BoxInfo.Offset)
			moovSize = int64(h.BoxInfo.Size)
		}

		// Track new trak boxes — creates a new accumulator per trak.
		// DFS order ensures children of trak N are processed before trak N+1.
		if boxType == "trak" && len(h.Path) == 2 && h.Path[0] == mp4.BoxTypeMoov() {
			current = &trackAccum{}
			tracks = append(tracks, current)
			return h.Expand()
		}

		// Validate box size against file size to catch corrupted headers.
		if h.BoxInfo.Size > uint64(fileSize) {
			return nil, fmt.Errorf("box %q claims size %d but file is only %d bytes",
				boxType, h.BoxInfo.Size, fileSize)
		}

		if current != nil && len(h.Path) == 7 && h.Path[0] == mp4.BoxTypeMoov() &&
			h.Path[1] == mp4.BoxTypeTrak() && h.Path[2] == mp4.BoxTypeMdia() &&
			h.Path[5] == mp4.BoxTypeStsd() {
			current.audioEntry = boxType
		}
		if !h.BoxInfo.IsSupportedType() {
			return nil, nil
		}

		box, _, err := h.ReadPayload()
		if err != nil {
			return nil, err
		}

		if len(h.Path) == 2 && h.Path[0] == mp4.BoxTypeMoov() {
			if mvhd, ok := box.(*mp4.Mvhd); ok {
				movieTimescale = mvhd.Timescale
			}
		}
		if current != nil && len(h.Path) == 4 && h.Path[0] == mp4.BoxTypeMoov() &&
			h.Path[1] == mp4.BoxTypeTrak() && h.Path[2] == mp4.BoxTypeEdts() {
			if edit, ok := box.(*mp4.Elst); ok {
				current.edit = edit
			}
		}

		// Only read track media fields from moov/trak/mdia. A file-level
		// metadata handler (moov/udta/meta/hdlr) is not a media track.
		if current == nil || len(h.Path) < 3 || h.Path[0] != mp4.BoxTypeMoov() ||
			h.Path[1] != mp4.BoxTypeTrak() || h.Path[2] != mp4.BoxTypeMdia() {
			return h.Expand()
		}

		switch b := box.(type) {
		case *mp4.Hdlr:
			current.handlerType = b.HandlerType

		case *mp4.VisualSampleEntry:
			// Coded dimensions from the avc1/hvc1 sample entry. The merged output
			// must carry these or browsers can't size the video and won't render it.
			current.width = b.Width
			current.height = b.Height

		case *mp4.Mdhd:
			current.timescale = b.Timescale

		case *mp4.Stsd:
			current.entryCount = b.EntryCount

		case *mp4.Stts:
			current.sttsEntries = b.Entries

		case *mp4.Ctts:
			current.ctts = b

		case *mp4.Stss:
			current.stss = b

		case *mp4.Stsz:
			current.hasStsz = true
			current.sampleCount = b.SampleCount
			if b.SampleSize != 0 {
				current.stszUniform = b.SampleSize
			} else {
				current.stszSizes = b.EntrySize
			}

		case *mp4.Stsc:
			current.stscEntries = b.Entries

		case *mp4.Stco:
			current.stcoOffsets = b.ChunkOffset

		case *mp4.Co64:
			current.co64Offsets = b.ChunkOffset

		case *mp4.AVCDecoderConfiguration:
			current.codec = "h264"
			if len(b.SequenceParameterSets) > 0 {
				current.sps = make([]byte, len(b.SequenceParameterSets[0].NALUnit))
				copy(current.sps, b.SequenceParameterSets[0].NALUnit)
			}
			if len(b.PictureParameterSets) > 0 {
				current.pps = make([]byte, len(b.PictureParameterSets[0].NALUnit))
				copy(current.pps, b.PictureParameterSets[0].NALUnit)
			}

		case *mp4.HvcC:
			current.codec = "h265"
			for _, arr := range b.NaluArrays {
				if len(arr.Nalus) == 0 {
					continue
				}
				nal := arr.Nalus[0].NALUnit
				switch arr.NaluType {
				case 32: // VPS
					current.vps = make([]byte, len(nal))
					copy(current.vps, nal)
				case 33: // SPS
					current.sps = make([]byte, len(nal))
					copy(current.sps, nal)
				case 34: // PPS
					current.pps = make([]byte, len(nal))
					copy(current.pps, nal)
				}
			}

		case *mp4.Esds:
			for _, d := range b.Descriptors {
				if cfg := d.DecoderConfigDescriptor; d.Tag == mp4.DecoderConfigDescrTag && cfg != nil {
					// MPEG-4 Audio and the three MPEG-2 AAC object type indications.
					oti := cfg.ObjectTypeIndication
					current.isAAC = oti == 0x40 || (oti >= 0x66 && oti <= 0x68)
				}
				if d.Tag == mp4.DecSpecificInfoTag && len(d.Data) > 0 {
					current.audioConfig = make([]byte, len(d.Data))
					copy(current.audioConfig, d.Data)
				}
			}
		}

		return h.Expand()
	})
	if err != nil {
		return nil, fmt.Errorf("parse MP4: %w", err)
	}

	// Identify video and audio tracks.
	var videoTrack, audioTrack *trackAccum
	audioTrackCount := 0
	for _, tr := range tracks {
		if bytes.Equal(tr.handlerType[:], []byte("soun")) {
			// Only an explicitly empty sample table proves there's no audio.
			if !tr.hasStsz || tr.sampleCount > 0 {
				audioTrack = tr
				audioTrackCount++
			}
		} else {
			// Default to video for 'vide' or any unrecognized handler.
			videoTrack = tr
		}
	}

	if videoTrack == nil {
		return nil, fmt.Errorf("no video track found")
	}
	if videoTrack.timescale == 0 {
		return nil, fmt.Errorf("no mdhd box found")
	}
	if videoTrack.sampleCount == 0 {
		return nil, fmt.Errorf("no samples in segment")
	}

	// Build video sample entries.
	videoSamples, err := buildTrackSamples(videoTrack)
	if err != nil {
		return nil, fmt.Errorf("build video samples: %w", err)
	}

	switch {
	case videoTrack.stss != nil:
		for _, number := range videoTrack.stss.SampleNumber {
			if number == 0 || uint64(number) > uint64(len(videoSamples)) {
				return nil, fmt.Errorf("invalid sync sample number %d", number)
			}
			videoSamples[number-1].IsKeyFrame = true
		}
	case detectKeys:
		// Older recorder files may omit stss even when not all frames are sync.
		if err := detectKeyframes(f, videoSamples, videoTrack.codec); err != nil {
			return nil, fmt.Errorf("detect keyframes: %w", err)
		}
	default:
		// ISO BMFF treats a missing sync table as all samples being sync.
		for i := range videoSamples {
			videoSamples[i].IsKeyFrame = true
		}
	}

	// Calculate total video duration from stts.
	totalDur := time.Duration(0)
	for _, e := range videoTrack.sttsEntries {
		totalDur += time.Duration(e.SampleCount) * time.Duration(e.SampleDelta) * time.Second / time.Duration(videoTrack.timescale)
	}

	rawG726 := g726.Present(f, fileSize)
	info := &SegmentInfo{
		G726: rawG726, UnsupportedAudio: rawG726,
		Codec:               videoTrack.codec,
		SPS:                 videoTrack.sps,
		PPS:                 videoTrack.pps,
		VPS:                 videoTrack.vps,
		Timescale:           videoTrack.timescale,
		Width:               videoTrack.width,
		Height:              videoTrack.height,
		SampleCount:         len(videoSamples),
		TotalDuration:       totalDur,
		MdatOffset:          mdatOffset,
		MdatSize:            mdatSize,
		MoovOffset:          moovOffset,
		MoovSize:            moovSize,
		Samples:             videoSamples,
		FilePath:            filePath,
		VideoTimelineOffset: timelineOffset(videoTrack, movieTimescale),
	}

	// Never report a populated or unrecognized audio track as silent.
	if audioTrackCount > 0 && (audioTrackCount != 1 || !audioTrack.isAAC || !audioTrack.hasStsz ||
		audioTrack.timescale == 0 || len(audioTrack.audioConfig) == 0) {
		info.UnsupportedAudio = true
		if audioTrackCount == 1 && audioTrack.hasStsz && audioTrack.sampleCount > 0 &&
			audioTrack.entryCount == 1 && audioTrack.timescale != 0 &&
			(audioTrack.audioEntry == "alaw" || audioTrack.audioEntry == "ulaw") {
			info.G711 = true
			info.AudioTimelineOffset = timelineOffset(audioTrack, movieTimescale)
		}
		return info, nil
	}
	if audioTrack != nil {
		audioSamples, err := buildTrackSamples(audioTrack)
		if err != nil {
			return nil, fmt.Errorf("build audio samples: %w", err)
		}

		if len(audioSamples) != int(audioTrack.sampleCount) {
			info.UnsupportedAudio = true
			return info, nil
		}
		info.HasAudio = true
		info.AudioConfig = audioTrack.audioConfig
		info.AudioTimescale = audioTrack.timescale
		info.AudioTimelineOffset = timelineOffset(audioTrack, movieTimescale)
		info.AudioSampleCount = len(audioSamples)
		info.AudioSamples = audioSamples
	}

	return info, nil
}

// timelineOffset handles the unit-rate edit generated by our recorder (an
// optional delay followed by the media) and the common encoder-start edit.
// This is a timestamp translation, not a request to drop AAC priming packets.
func timelineOffset(track *trackAccum, movieTimescale uint32) time.Duration {
	edit := track.edit
	if edit == nil || movieTimescale == 0 || track.timescale == 0 {
		return 0
	}
	var leading time.Duration
	for i, entry := range edit.Entries {
		if entry.MediaRateInteger != 1 || entry.MediaRateFraction != 0 {
			return 0
		}
		mediaTime := edit.GetMediaTime(i)
		if mediaTime == -1 {
			d, ok := editDuration(edit.GetSegmentDuration(i), movieTimescale)
			if !ok || d > math.MaxInt64-leading {
				return 0
			}
			leading += d
			continue
		}
		if mediaTime < 0 || i != len(edit.Entries)-1 {
			return 0
		}
		trim, ok := editDuration(uint64(mediaTime), track.timescale)
		if !ok {
			return 0
		}
		return leading - trim
	}
	return 0
}

func editDuration(ticks uint64, timescale uint32) (time.Duration, bool) {
	scale := uint64(timescale)
	sec, rem := ticks/scale, ticks%scale
	frac := rem * uint64(time.Second) / scale
	if sec > (math.MaxInt64-frac)/uint64(time.Second) {
		return 0, false
	}
	return time.Duration(sec*uint64(time.Second) + frac), true
}

// buildTrackSamples builds per-sample file offsets, sizes, and durations
// from a track accumulator's sample tables.
func buildTrackSamples(tr *trackAccum) ([]SampleEntry, error) {
	// Build per-sample size array.
	stszSizes := tr.stszSizes
	if tr.stszUniform != 0 {
		stszSizes = make([]uint32, tr.sampleCount)
		for i := range stszSizes {
			stszSizes[i] = tr.stszUniform
		}
	}

	// Merge chunk offsets: prefer stco, fallback to co64.
	chunkOffsets := make([]int64, 0, len(tr.stcoOffsets)+len(tr.co64Offsets))
	for _, off := range tr.stcoOffsets {
		chunkOffsets = append(chunkOffsets, int64(off))
	}
	if len(tr.co64Offsets) > 0 {
		chunkOffsets = chunkOffsets[:0]
		for _, off := range tr.co64Offsets {
			chunkOffsets = append(chunkOffsets, int64(off))
		}
	}

	samples, err := buildSampleEntries(stszSizes, tr.stscEntries, chunkOffsets, tr.sttsEntries)
	if err != nil {
		return nil, err
	}
	if err := applyCompositionOffsets(samples, tr.ctts); err != nil {
		return nil, err
	}
	return samples, nil
}

// applyCompositionOffsets expands ctts runs in decode order. Reject malformed
// tables rather than writing a result with partially reset timestamps.
func applyCompositionOffsets(samples []SampleEntry, ctts *mp4.Ctts) error {
	if ctts == nil {
		return nil
	}
	if ctts.GetVersion() > 1 {
		return fmt.Errorf("unsupported ctts version %d", ctts.GetVersion())
	}
	at := 0
	for i, entry := range ctts.Entries {
		if entry.SampleCount == 0 || uint64(entry.SampleCount) > uint64(len(samples)-at) {
			return fmt.Errorf("invalid ctts run at entry %d", i)
		}
		offset := ctts.GetSampleOffset(i)
		for end := at + int(entry.SampleCount); at < end; at++ {
			samples[at].CompositionOffset = offset
		}
	}
	if at != len(samples) {
		return fmt.Errorf("ctts covers %d of %d samples", at, len(samples))
	}
	return nil
}

// buildSampleEntries computes per-sample file offsets, sizes, and durations
// from the stsz, stsc, stco/co64, and stts tables.
func buildSampleEntries(
	sizes []uint32,
	stsc []mp4.StscEntry,
	chunkOffsets []int64,
	stts []mp4.SttsEntry,
) ([]SampleEntry, error) {
	n := len(sizes)
	if n == 0 {
		return nil, nil
	}
	if len(stsc) == 0 {
		return nil, fmt.Errorf("no stsc entries")
	}
	if len(chunkOffsets) == 0 {
		return nil, fmt.Errorf("no chunk offsets")
	}

	samples := make([]SampleEntry, n)

	// --- Durations from stts (run-length encoded). ---
	if len(stts) > 0 {
		durIdx := 0
		durRemaining := stts[0].SampleCount
		for i := 0; i < n; i++ {
			for durRemaining == 0 && durIdx+1 < len(stts) {
				durIdx++
				durRemaining = stts[durIdx].SampleCount
			}
			if durRemaining > 0 {
				samples[i].Duration = stts[durIdx].SampleDelta
				durRemaining--
			}
		}
	}

	// --- File offsets from stsc + stco + stsz. ---
	// stsc entries are sorted by FirstChunk (1-indexed).
	sampleIdx := 0
	for i, entry := range stsc {
		firstChunk := int(entry.FirstChunk)
		samplesPerChunk := int(entry.SamplesPerChunk)

		var lastChunk int
		if i+1 < len(stsc) {
			lastChunk = int(stsc[i+1].FirstChunk) - 1
		} else {
			lastChunk = len(chunkOffsets)
		}

		for chunkNum := firstChunk; chunkNum <= lastChunk; chunkNum++ {
			if chunkNum < 1 || chunkNum-1 >= len(chunkOffsets) || sampleIdx >= n {
				break
			}
			chunkOff := chunkOffsets[chunkNum-1]
			offsetInChunk := int64(0)

			for s := 0; s < samplesPerChunk && sampleIdx < n; s++ {
				samples[sampleIdx].Offset = chunkOff + offsetInChunk
				samples[sampleIdx].Size = sizes[sampleIdx]
				offsetInChunk += int64(sizes[sampleIdx])
				sampleIdx++
			}
		}
	}

	if sampleIdx != n {
		return nil, fmt.Errorf("sample count mismatch: got %d from stsc, expected %d from stsz", sampleIdx, n)
	}

	return samples, nil
}

// detectKeyframes reads the first few bytes of each sample's NAL data
// to determine if it's a keyframe (IDR for H.264, IRAP for H.265).
func detectKeyframes(f *os.File, samples []SampleEntry, codec string) error {
	if len(samples) == 0 || codec == "" {
		return nil
	}

	// 4-byte NAL length prefix + up to 2 bytes NAL header (H.265 has 2-byte header).
	buf := make([]byte, 6)

	for i := range samples {
		if samples[i].Size < 5 {
			continue
		}

		n, err := f.ReadAt(buf, samples[i].Offset)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return fmt.Errorf("read sample %d at offset %d: %w", i, samples[i].Offset, err)
		}
		if n < 5 {
			continue
		}

		// buf[0:4] = NAL length prefix (big-endian).
		// buf[4] = first byte of NAL unit (for both H.264 and H.265).
		switch codec {
		case "h264":
			nalType := buf[4] & 0x1F
			samples[i].IsKeyFrame = (nalType == 5) // IDR slice
		case "h265":
			// H.265 NAL header: forbidden_zero_bit(1) + nal_unit_type(6) + nuh_layer_id(6) + nuh_temporal_id_plus1(3).
			// Type is in bits 1-6 of the first NAL header byte.
			nalType := (uint16(buf[4]) >> 1) & 0x3F
			samples[i].IsKeyFrame = (nalType >= 16 && nalType <= 21) // IRAP: BLA/IDR/CRA
		}
	}

	return nil
}
