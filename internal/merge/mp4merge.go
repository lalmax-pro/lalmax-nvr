package merge

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/abema/go-mp4"
)

const (
	mergeBufferSize = 1 << 20 // 1MB buffer for sample data copying
)

// mergedSample holds a sample's info relative to the merged output file.
type mergedSample struct {
	offset            int64
	size              uint32
	duration          uint32
	isKeyFrame        bool
	compositionOffset int64
}

func (s SampleEntry) atOffset(offset int64) mergedSample {
	return mergedSample{
		offset: offset, size: s.Size, duration: s.Duration,
		isKeyFrame: s.IsKeyFrame, compositionOffset: s.CompositionOffset,
	}
}

// MergeMP4Segments performs a streaming merge of multiple MP4 segments into a single output file.
// All segments must share the same codec and SPS/PPS (for H.264) or VPS/SPS/PPS (for H.265).
// The output file is written to outputPath directly (caller handles temp→final rename).
func MergeMP4Segments(segments []*SegmentInfo, outputPath string) error {
	if err := validateMergeSegments(segments); err != nil {
		return err
	}
	first := segments[0]
	codec, hasAudio := first.Codec, first.HasAudio

	out, err := os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("create output: %w", err)
	}
	defer out.Close()

	// Step 1: Write ftyp box.
	ftypSize, err := writeMergeFtyp(out, codec)
	if err != nil {
		return fmt.Errorf("write ftyp: %w", err)
	}

	// mdat follows ftyp. moov is written after the samples so a later append can
	// extend mdat and replace only the moov, without copying media already stored.
	mdatHeaderOffset := ftypSize
	var mdatHeader [8]byte
	copy(mdatHeader[4:8], "mdat")
	if _, err := out.Write(mdatHeader[:]); err != nil {
		return fmt.Errorf("write mdat header: %w", err)
	}
	mdatDataStart := mdatHeaderOffset + 8

	// Step 5: Stream sample data from each segment into the output.
	buf := make([]byte, mergeBufferSize)
	var currentOffset int64
	var allVideoSamples []mergedSample

	for _, seg := range segments {
		if seg.FilePath == "" {
			return fmt.Errorf("segment has empty FilePath")
		}

		src, err := os.Open(seg.FilePath)
		if err != nil {
			return fmt.Errorf("open segment %s: %w", seg.FilePath, err)
		}

		for _, s := range seg.Samples {
			sampleAbsOffset := currentOffset + mdatDataStart

			_, copyErr := copySampleData(src, out, s.Offset, int64(s.Size), buf)
			if copyErr != nil {
				src.Close()
				return fmt.Errorf("copy sample from %s at offset %d: %w", seg.FilePath, s.Offset, copyErr)
			}

			allVideoSamples = append(allVideoSamples, s.atOffset(sampleAbsOffset))
			currentOffset += int64(s.Size)
		}

		src.Close()
	}

	// Stream audio samples after video samples.
	var allAudioSamples []mergedSample
	if hasAudio {
		for _, seg := range segments {
			if len(seg.AudioSamples) == 0 {
				continue
			}
			src, err := os.Open(seg.FilePath)
			if err != nil {
				return fmt.Errorf("open segment %s for audio: %w", seg.FilePath, err)
			}

			for _, s := range seg.AudioSamples {
				sampleAbsOffset := currentOffset + mdatDataStart

				_, copyErr := copySampleData(src, out, s.Offset, int64(s.Size), buf)
				if copyErr != nil {
					src.Close()
					return fmt.Errorf("copy audio sample from %s at offset %d: %w", seg.FilePath, s.Offset, copyErr)
				}

				allAudioSamples = append(allAudioSamples, s.atOffset(sampleAbsOffset))
				currentOffset += int64(s.Size)
			}

			src.Close()
		}
	}

	// Patch mdat box size, then write moov at the end of the file.
	mdatBoxSize := uint32(8 + currentOffset)
	if _, err := out.Seek(mdatHeaderOffset, io.SeekStart); err != nil {
		return fmt.Errorf("seek to mdat header: %w", err)
	}
	var sizeBuf [4]byte
	binary.BigEndian.PutUint32(sizeBuf[:], mdatBoxSize)
	if _, err := out.Write(sizeBuf[:]); err != nil {
		return fmt.Errorf("write mdat size: %w", err)
	}
	if _, err := out.Seek(mdatDataStart+currentOffset, io.SeekStart); err != nil {
		return fmt.Errorf("seek to moov: %w", err)
	}

	var totalVideoDuration uint32
	for _, s := range allVideoSamples {
		totalVideoDuration += s.duration
	}
	videoTrack := &mergeTrack{
		isH265:    codec == "h265",
		sps:       first.SPS,
		pps:       first.PPS,
		vps:       first.VPS,
		timescale: first.Timescale,
		width:     first.Width,
		height:    first.Height,
		duration:  totalVideoDuration,
		chunks:    []mergeChunk{{offset: mdatDataStart, samples: allVideoSamples}},
	}

	var audioTrack *mergeTrack
	if hasAudio {
		var totalAudioDuration uint32
		audioOff := mdatDataStart
		for _, s := range allVideoSamples {
			audioOff += int64(s.size)
		}
		for _, s := range allAudioSamples {
			totalAudioDuration += s.duration
		}
		audioTrack = &mergeTrack{
			isAudio:     true,
			audioConfig: first.AudioConfig,
			timescale:   first.AudioTimescale,
			duration:    totalAudioDuration,
			chunks:      []mergeChunk{{offset: audioOff, samples: allAudioSamples}},
		}
	}

	moovWriter := mp4.NewWriter(out)
	if err := writeMergeMoov(moovWriter, videoTrack, audioTrack); err != nil {
		return fmt.Errorf("write moov: %w", err)
	}

	// Sync and close.
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync output: %w", err)
	}

	return nil
}

// copySampleData copies size bytes from src at offset to dst using the provided buffer.
func copySampleData(src *os.File, dst io.Writer, offset, size int64, buf []byte) (int64, error) {
	if _, err := src.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}
	remaining := size
	var written int64
	for remaining > 0 {
		toRead := int64(len(buf))
		if toRead > remaining {
			toRead = remaining
		}
		n, err := src.Read(buf[:toRead])
		if err != nil && err != io.EOF {
			return written, err
		}
		if n == 0 {
			break
		}
		nw, err := dst.Write(buf[:n])
		if err != nil {
			return written, err
		}
		written += int64(nw)
		remaining -= int64(n)
	}
	return written, nil
}

// mergeChunk is a contiguous run of samples at one file offset.
type mergeChunk struct {
	offset  int64
	samples []mergedSample
}

// mergeTrack holds track info for building the merged moov box.
type mergeTrack struct {
	isH265        bool
	isAudio       bool
	sps           []byte
	pps           []byte
	vps           []byte
	audioConfig   []byte
	timescale     uint32
	width, height uint16
	duration      uint32
	chunks        []mergeChunk
}

func (tr *mergeTrack) sampleList() []mergedSample {
	if tr == nil {
		return nil
	}
	n := 0
	for _, c := range tr.chunks {
		n += len(c.samples)
	}
	out := make([]mergedSample, 0, n)
	for _, c := range tr.chunks {
		out = append(out, c.samples...)
	}
	return out
}

// writeMergeMoov writes a complete moov box for the merged output.
func writeMergeMoov(w *mp4.Writer, videoTrack *mergeTrack, audioTrack *mergeTrack) error {
	_, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("moov")})
	if err != nil {
		return err
	}
	if err := writeMergeMvhd(w, videoTrack, audioTrack != nil); err != nil {
		return err
	}
	if err := writeMergeTrak(w, videoTrack); err != nil {
		return err
	}
	if audioTrack != nil {
		if err := writeMergeTrak(w, audioTrack); err != nil {
			return err
		}
	}
	_, err = w.EndBox()
	return err
}

func writeMergeMvhd(w *mp4.Writer, tr *mergeTrack, hasAudio bool) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mvhd")})
	if err != nil {
		return err
	}
	nextTrackID := uint32(2)
	if hasAudio {
		nextTrackID = 3
	}
	mvhd := &mp4.Mvhd{
		Timescale:   tr.timescale,
		DurationV0:  tr.duration,
		Rate:        0x00010000,
		Volume:      0x0100,
		NextTrackID: nextTrackID,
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

func writeMergeTrak(w *mp4.Writer, tr *mergeTrack) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("trak")})
	if err != nil {
		return err
	}
	// tkhd — width/height are 16.16 fixed-point; audio tracks leave them 0.
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("tkhd")})
	if err != nil {
		return err
	}
	trackID := uint32(1)
	if tr.isAudio {
		trackID = 2
	}
	tkhd := &mp4.Tkhd{
		TrackID:    trackID,
		DurationV0: tr.duration,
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
	if err := writeMergeMdia(w, tr); err != nil {
		return err
	}
	_, err = w.EndBox()
	_ = bi
	return err
}

func writeMergeMdia(w *mp4.Writer, tr *mergeTrack) error {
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
		Timescale:  tr.timescale,
		DurationV0: tr.duration,
		Language:   [3]byte{0x15, 0xC0, 0x00}, // 'und' packed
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
	var hdlr *mp4.Hdlr
	if tr.isAudio {
		hdlr = &mp4.Hdlr{
			HandlerType: [4]byte{'s', 'o', 'u', 'n'},
			Name:        "SoundHandler\x00",
		}
	} else {
		hdlr = &mp4.Hdlr{
			HandlerType: [4]byte{'v', 'i', 'd', 'e'},
			Name:        "VideoHandler\x00",
		}
	}
	if _, err := mp4.Marshal(w, hdlr, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi3
	// minf > stbl
	if err := writeMergeMinf(w, tr); err != nil {
		return err
	}
	_, err = w.EndBox()
	_ = bi
	return err
}

func writeMergeMinf(w *mp4.Writer, tr *mergeTrack) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("minf")})
	if err != nil {
		return err
	}
	// vmhd or smhd
	if tr.isAudio {
		// smhd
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
		// vmhd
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
	if err := writeMergeStbl(w, tr); err != nil {
		return err
	}
	_, err = w.EndBox()
	_ = bi
	return err
}

func writeMergeStbl(w *mp4.Writer, tr *mergeTrack) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stbl")})
	if err != nil {
		return err
	}
	samples := tr.sampleList()
	n := len(samples)

	// stsd
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stsd")})
	if err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stsd{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	if tr.isAudio {
		if err := writeMergeAudioSampleEntry(w, tr); err != nil {
			return err
		}
	} else if tr.isH265 {
		if err := writeMergeH265SampleEntry(w, tr); err != nil {
			return err
		}
	} else {
		if err := writeMergeH264SampleEntry(w, tr); err != nil {
			return err
		}
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi2

	// stts — one entry per sample.
	bi6, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stts")})
	if err != nil {
		return err
	}
	sttsEntries := make([]mp4.SttsEntry, n)
	for i, s := range samples {
		sttsEntries[i] = mp4.SttsEntry{
			SampleCount: 1,
			SampleDelta: s.duration,
		}
	}
	if _, err := mp4.Marshal(w, &mp4.Stts{EntryCount: uint32(n), Entries: sttsEntries}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi6

	if err := writeMergeCTTS(w, samples); err != nil {
		return err
	}
	if err := writeMergeSTSS(w, tr, samples); err != nil {
		return err
	}

	// stsc — one entry per chunk. SampleDescriptionIndex MUST be 1.
	bi7, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stsc")})
	if err != nil {
		return err
	}
	var stscEntries []mp4.StscEntry
	var chunkOffsets []uint32
	var chunkIndex uint32 = 1
	for _, c := range tr.chunks {
		if len(c.samples) == 0 {
			continue
		}
		if c.offset < 0 || c.offset > 0xFFFFFFFF {
			return fmt.Errorf("chunk offset %d overflows stco", c.offset)
		}
		stscEntries = append(stscEntries, mp4.StscEntry{
			FirstChunk:             chunkIndex,
			SamplesPerChunk:        uint32(len(c.samples)),
			SampleDescriptionIndex: 1,
		})
		chunkOffsets = append(chunkOffsets, uint32(c.offset))
		chunkIndex++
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
	sizes := make([]uint32, n)
	for i, s := range samples {
		sizes[i] = s.size
	}
	if _, err := mp4.Marshal(w, &mp4.Stsz{SampleSize: 0, SampleCount: uint32(n), EntrySize: sizes}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi8

	bi9, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stco")})
	if err != nil {
		return err
	}
	stco := &mp4.Stco{EntryCount: uint32(len(chunkOffsets)), ChunkOffset: chunkOffsets}
	if _, err := mp4.Marshal(w, stco, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi9

	_, err = w.EndBox()
	_ = bi
	return err
}

// writeMergeCTTS keeps offsets in track ticks. Use v1 only if signed
// offsets are needed; v0 can represent larger positive offsets.
func writeMergeCTTS(w *mp4.Writer, samples []mergedSample) error {
	var minOffset, maxOffset int64
	for _, sample := range samples {
		minOffset = min(minOffset, sample.compositionOffset)
		maxOffset = max(maxOffset, sample.compositionOffset)
	}
	if minOffset == 0 && maxOffset == 0 {
		return nil
	}
	if minOffset < math.MinInt32 || maxOffset > math.MaxUint32 ||
		(minOffset < 0 && maxOffset > math.MaxInt32) {
		return fmt.Errorf("composition offsets [%d, %d] do not fit a single ctts version", minOffset, maxOffset)
	}
	box := &mp4.Ctts{}
	if minOffset < 0 {
		box.SetVersion(1)
	}
	for i, s := range samples {
		if i > 0 && s.compositionOffset == samples[i-1].compositionOffset {
			box.Entries[len(box.Entries)-1].SampleCount++
			continue
		}
		box.Entries = append(box.Entries, mp4.CttsEntry{
			SampleCount: 1, SampleOffsetV0: uint32(s.compositionOffset), SampleOffsetV1: int32(s.compositionOffset),
		})
	}
	box.EntryCount = uint32(len(box.Entries))
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeCtts()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// writeMergeSTSS copies keyframe indexes into the merged file.
// Without it, players treat every sample as a sync sample and seek onto P-frames.
func writeMergeSTSS(w *mp4.Writer, tr *mergeTrack, samples []mergedSample) error {
	if tr == nil || tr.isAudio || len(samples) == 0 {
		return nil
	}
	nums := make([]uint32, 0, len(samples))
	for i, s := range samples {
		if s.isKeyFrame {
			nums = append(nums, uint32(i+1))
		}
	}
	if len(nums) == 0 || len(nums) == len(samples) {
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

// writeMergeAudioSampleEntry writes mp4a + esds boxes for AAC audio.
func writeMergeAudioSampleEntry(w *mp4.Writer, tr *mergeTrack) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mp4a")})
	if err != nil {
		return err
	}

	// Parse AudioSpecificConfig for channel count and sample rate.
	channelCount, sampleRate := parseAudioConfig(tr.audioConfig)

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
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("esds")})
	if err != nil {
		return err
	}
	esds := buildMergeEsds(tr.audioConfig)
	if _, err := mp4.Marshal(w, esds, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi2

	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi
	return nil
}

// parseAudioConfig extracts channel count and sample rate from an AAC AudioSpecificConfig.
func parseAudioConfig(config []byte) (uint16, uint32) {
	channelCount := uint16(2)
	sampleRate := uint32(44100)

	if len(config) >= 2 {
		sampleRateIndex := (config[0] >> 3) & 0x0F
		if sampleRateIndex == 0x0F && len(config) >= 4 {
			sampleRate = uint32(config[1])<<16 | uint32(config[2])<<8 | uint32(config[3]&0xFC)<<4>>4
		} else if sampleRateIndex < 15 {
			sampleRates := [...]uint32{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
			if int(sampleRateIndex) < len(sampleRates) {
				sampleRate = sampleRates[sampleRateIndex]
			}
		}
		channelConfig := ((config[0] & 0x01) << 2) | ((config[1] >> 6) & 0x03)
		if channelConfig > 0 {
			channelCount = uint16(channelConfig)
		}
	}

	return channelCount, sampleRate
}

// buildMergeEsds constructs an esds (Elementary Stream Descriptor) box for AAC.
// Same structure as internal/muxer buildEsds.
func buildMergeEsds(audioConfig []byte) *mp4.Esds {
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

// writeMergeH264SampleEntry writes avc1 + avcC boxes for H.264.
func writeMergeH264SampleEntry(w *mp4.Writer, tr *mergeTrack) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avc1")})
	if err != nil {
		return err
	}
	avc1 := &mp4.VisualSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("avc1")},
			DataReferenceIndex: 1,
		},
		Width:           tr.width,
		Height:          tr.height,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
	}
	if _, err := mp4.Marshal(w, avc1, mp4.Context{}); err != nil {
		return err
	}
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avcC")})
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
	_ = bi2
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi
	return nil
}

// writeMergeH265SampleEntry writes hvc1 + hvcC boxes for H.265.
func writeMergeH265SampleEntry(w *mp4.Writer, tr *mergeTrack) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hvc1")})
	if err != nil {
		return err
	}
	hvc1 := &mp4.VisualSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("hvc1")},
			DataReferenceIndex: 1,
		},
		Width:           tr.width,
		Height:          tr.height,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
	}
	if _, err := mp4.Marshal(w, hvc1, mp4.Context{}); err != nil {
		return err
	}
	bi2, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hvcC")})
	if err != nil {
		return err
	}
	hvcC := buildMergeHvcC(tr.vps, tr.sps, tr.pps)
	if _, err := mp4.Marshal(w, hvcC, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi2
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_ = bi
	return nil
}

// buildMergeHvcC constructs an HvcC from VPS, SPS, PPS.
func buildMergeHvcC(vps, sps, pps []byte) *mp4.HvcC {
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
		GeneralProfileCompatibility: [32]bool{},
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

// writeMergeFtyp writes a minimal ftyp box to the output file.
func writeMergeFtyp(w io.Writer, codec string) (int64, error) {
	brands := [][4]byte{
		{'i', 's', 'o', 'm'},
		{'i', 's', 'o', '2'},
		{'m', 'p', '4', '1'},
	}
	if codec == "h264" {
		brands = append(brands, [4]byte{'a', 'v', 'c', '1'})
	} else if codec == "h265" {
		brands = append(brands, [4]byte{'h', 'e', 'v', '1'})
	}

	boxSize := uint32(8 + 4 + 4 + 4*len(brands))
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], boxSize)
	if _, err := w.Write(buf[:]); err != nil {
		return 0, err
	}
	if _, err := w.Write([]byte("ftyp")); err != nil {
		return 0, err
	}
	if _, err := w.Write([]byte("isom")); err != nil {
		return 0, err
	}
	binary.BigEndian.PutUint32(buf[:], 0)
	if _, err := w.Write(buf[:]); err != nil {
		return 0, err
	}
	for _, b := range brands {
		if _, err := w.Write(b[:]); err != nil {
			return 0, err
		}
	}
	return int64(boxSize), nil
}

// --- Helper types ---

// bytesWriter implements io.WriteSeeker backed by a byte buffer.
// Used to pre-calculate moov box size.
type bytesWriter struct {
	data []byte
	pos  int64
}

func (b *bytesWriter) Write(p []byte) (int, error) {
	if b.pos+int64(len(p)) > int64(len(b.data)) {
		grow := b.pos + int64(len(p)) - int64(len(b.data))
		b.data = append(b.data, make([]byte, grow)...)
	}
	copy(b.data[b.pos:], p)
	b.pos += int64(len(p))
	return len(p), nil
}

func (b *bytesWriter) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case 0:
		b.pos = offset
	case 1:
		b.pos += offset
	case 2:
		b.pos = int64(len(b.data)) + offset
	}
	if b.pos < 0 {
		b.pos = 0
	}
	return b.pos, nil
}

func (b *bytesWriter) len() int64 {
	return int64(len(b.data))
}

func (b *bytesWriter) Bytes() []byte {
	return b.data
}
