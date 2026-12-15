package vod

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
)

var ErrInvalidFragmentShift = errors.New("invalid fragment timeline shift")
var ErrUnsupportedAudio = errors.New("recording audio is not supported by HLS; download the original recording")

const TargetFragmentDur = 6 * time.Second

// FragmentRange is an inclusive sample index range inside one recording.
type FragmentRange struct {
	First      int
	Last       int
	Duration   time.Duration
	DecodeTime uint64
}

// SplitFragments groups video samples into ~TargetFragmentDur pieces, splitting on keyframes.
func SplitFragments(info *merge.SegmentInfo) []FragmentRange {
	if info == nil || len(info.Samples) == 0 {
		return nil
	}
	timescale := videoTimescale(info)
	targetTicks := uint64(TargetFragmentDur.Seconds() * float64(timescale))
	if targetTicks == 0 {
		targetTicks = uint64(timescale) * 6
	}

	var out []FragmentRange
	start := 0
	var acc uint64
	var decode uint64
	startDecode := uint64(0)
	for i, s := range info.Samples {
		if i > start && s.IsKeyFrame && acc >= targetTicks {
			out = append(out, FragmentRange{
				First: start, Last: i - 1,
				Duration:   ticksToDuration(acc, timescale),
				DecodeTime: startDecode,
			})
			start = i
			startDecode = decode
			acc = 0
		}
		acc += uint64(s.Duration)
		decode += uint64(s.Duration)
	}
	if start < len(info.Samples) {
		out = append(out, FragmentRange{
			First: start, Last: len(info.Samples) - 1,
			Duration:   fragmentDuration(info, startDecode, acc, true),
			DecodeTime: startDecode,
		})
	}
	return out
}

func ticksToDuration(ticks uint64, timescale uint32) time.Duration {
	if timescale == 0 {
		return 0
	}
	return time.Duration(float64(ticks) / float64(timescale) * float64(time.Second))
}

// WriteInit writes a CMAF/fMP4 initialization segment (ftyp+moov, no mdat).
func WriteInit(w io.Writer, info *merge.SegmentInfo) error {
	if info == nil {
		return fmt.Errorf("nil segment")
	}
	if info.UnsupportedAudio {
		return ErrUnsupportedAudio
	}
	buf := &bytesWriter{}
	mw := mp4.NewWriter(buf)
	if err := writeFtyp(mw, info.Codec); err != nil {
		return err
	}
	if err := writeInitMoov(mw, info); err != nil {
		return err
	}
	_, err := w.Write(buf.bytes())
	return err
}

const (
	videoTrackID uint32 = 1
	audioTrackID uint32 = 2
)

type fragmentTrack struct {
	id      uint32
	decode  uint64
	samples []merge.SampleEntry
	trun    *mp4.Trun
	size    uint64
}

func hasAAC(info *merge.SegmentInfo) bool {
	return info.HasAudio && info.AudioTimescale != 0 && len(info.AudioConfig) != 0 && len(info.AudioSamples) != 0
}

func videoTimescale(info *merge.SegmentInfo) uint32 {
	if info.Timescale == 0 {
		return 1000
	}
	return info.Timescale
}

// rescaleTicks rounds down without multiplying the whole timestamp.
func rescaleTicks(ticks uint64, from, to uint32) uint64 {
	f, t := uint64(from), uint64(to)
	return ticks/f*t + ticks%f*t/f
}

func ceilRescaleTicks(ticks uint64, from, to uint32) uint64 {
	scaled := rescaleTicks(ticks, from, to)
	if ticks%uint64(from)*uint64(to)%uint64(from) != 0 {
		scaled++
	}
	return scaled
}

func decodeBases(info *merge.SegmentInfo) (video, audio uint64) {
	// An edit can move a track earlier than movie zero. Shift both by the
	// same amount so tfdt stays unsigned without changing their alignment.
	a := info.AudioTimelineOffset
	if !hasAAC(info) {
		a = 0
	}
	origin := min(0, info.VideoTimelineOffset, a)
	// Use unsigned subtraction so even a malformed large edit cannot wrap
	// the signed duration difference before unit conversion.
	video = nanosecondsToTicks(uint64(info.VideoTimelineOffset)-uint64(origin), videoTimescale(info))
	audio = nanosecondsToTicks(uint64(a)-uint64(origin), info.AudioTimescale)
	return
}

// The edit's time.Duration may be off by a fraction of a nanosecond.
// Round to the nearest media tick rather than losing one tick to truncation.
func nanosecondsToTicks(ns uint64, rate uint32) uint64 {
	second, r := uint64(time.Second), uint64(rate)
	return ns/second*r + (ns%second*r+second/2)/second
}

func decodeAt(samples []merge.SampleEntry, at int) uint64 {
	var ticks uint64
	for _, s := range samples[:at] {
		ticks += uint64(s.Duration)
	}
	return ticks
}

// A final fragment also carries the remaining AAC tail. EXTINF includes
// that tail rather than describing a shorter video-only fragment.
func fragmentDuration(info *merge.SegmentInfo, decode, duration uint64, final bool) time.Duration {
	vts := videoTimescale(info)
	d := ticksToDuration(duration, vts)
	if final && hasAAC(info) {
		videoBase, audioBase := decodeBases(info)
		audioEnd := ticksToDuration(audioBase+decodeAt(info.AudioSamples, len(info.AudioSamples)), info.AudioTimescale)
		videoStart := ticksToDuration(videoBase+decode, vts)
		d = max(d, audioEnd-videoStart)
	}
	return d
}

func fragmentTracks(info *merge.SegmentInfo, first, last int) []fragmentTrack {
	videoBase, audioBase := decodeBases(info)
	start := videoBase + decodeAt(info.Samples, first)
	video := info.Samples[first : last+1]
	tracks := []fragmentTrack{{id: videoTrackID, decode: start, samples: video}}
	if !hasAAC(info) {
		return tracks
	}

	// Assign each whole AAC sample to the fragment containing its decode
	// start, even when that sample straddles the next video boundary.
	vts, ats := videoTimescale(info), info.AudioTimescale
	startAudio := ceilRescaleTicks(start, vts, ats)
	endAudio := ceilRescaleTicks(start+decodeAt(video, len(video)), vts, ats)
	at, end := 0, 0
	dts := audioBase
	if first != 0 {
		for at < len(info.AudioSamples) && dts < startAudio {
			dts += uint64(info.AudioSamples[at].Duration)
			at++
		}
	}
	if last == len(info.Samples)-1 {
		end = len(info.AudioSamples)
	} else {
		end = at
		for t := dts; end < len(info.AudioSamples) && t < endAudio; end++ {
			t += uint64(info.AudioSamples[end].Duration)
		}
	}
	if at < end {
		tracks = append(tracks, fragmentTrack{id: audioTrackID, decode: dts, samples: info.AudioSamples[at:end]})
	}
	return tracks
}

func (t *fragmentTrack) buildRun() error {
	var minOffset, maxOffset int64
	for _, s := range t.samples {
		minOffset = min(minOffset, s.CompositionOffset)
		maxOffset = max(maxOffset, s.CompositionOffset)
	}
	if minOffset < math.MinInt32 || maxOffset > math.MaxUint32 ||
		(minOffset < 0 && maxOffset > math.MaxInt32) {
		return fmt.Errorf("composition offsets [%d, %d] do not fit one trun version", minOffset, maxOffset)
	}
	run := &mp4.Trun{
		SampleCount: uint32(len(t.samples)),
		Entries:     make([]mp4.TrunEntry, len(t.samples)),
	}
	run.SetFlags(0x000001 | 0x000100 | 0x000200 | 0x000400) // offset + duration + size + flags
	if minOffset != 0 || maxOffset != 0 {
		run.AddFlag(0x000800)
		if minOffset < 0 {
			run.SetVersion(1)
		}
	}
	for i, s := range t.samples {
		flags := uint32(0x01010000)
		if t.id == audioTrackID || s.IsKeyFrame {
			flags = 0x02000000
		}
		run.Entries[i] = mp4.TrunEntry{
			SampleDuration: s.Duration, SampleSize: s.Size, SampleFlags: flags,
			SampleCompositionTimeOffsetV0: uint32(s.CompositionOffset),
			SampleCompositionTimeOffsetV1: int32(s.CompositionOffset),
		}
		t.size += uint64(s.Size)
	}
	t.trun = run
	return nil
}

// WriteFragment writes one CMAF media segment (moof+mdat) covering video samples [first, last].
func WriteFragment(w io.Writer, info *merge.SegmentInfo, seq uint32, first, last int) error {
	return WriteShiftedFragment(w, info, seq, first, last, 0)
}

// WriteShiftedFragment translates both track clocks without changing the
// sample selection, composition offsets or media bytes.
func WriteShiftedFragment(w io.Writer, info *merge.SegmentInfo, seq uint32, first, last int, shift time.Duration) error {
	if info == nil || first < 0 || last < first || last >= len(info.Samples) {
		return fmt.Errorf("invalid fragment range")
	}
	if info.UnsupportedAudio {
		return ErrUnsupportedAudio
	}
	tracks := fragmentTracks(info, first, last)
	var dataSize uint64
	for i := range tracks {
		rate := videoTimescale(info)
		if tracks[i].id == audioTrackID {
			rate = info.AudioTimescale
		}
		var ok bool
		tracks[i].decode, ok = shiftDecodeTime(tracks[i].decode, shift, rate)
		if !ok {
			return ErrInvalidFragmentShift
		}
		if err := tracks[i].buildRun(); err != nil {
			return err
		}
		dataSize += tracks[i].size
	}
	if dataSize > math.MaxUint32-8 {
		return fmt.Errorf("fragment too large")
	}
	moof, err := buildMoof(seq, tracks)
	if err != nil {
		return err
	}
	// Each traf's base is the same moof. mdat contains video then audio;
	// moving to the next track therefore advances by the prior payload size.
	offset := uint64(len(moof)) + 8
	for i := range tracks {
		if offset > math.MaxInt32 {
			return fmt.Errorf("fragment data offset too large")
		}
		tracks[i].trun.DataOffset = int32(offset)
		offset += tracks[i].size
	}
	moof, err = buildMoof(seq, tracks)
	if err != nil {
		return err
	}
	if _, err := w.Write(moof); err != nil {
		return err
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(8+dataSize))
	copy(hdr[4:], "mdat")
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	src, err := os.Open(info.FilePath)
	if err != nil {
		return err
	}
	defer src.Close()
	buf := make([]byte, 64*1024)
	for _, track := range tracks {
		var source io.ReaderAt = src
		if track.id == audioTrackID && info.AudioData != nil {
			source = bytes.NewReader(info.AudioData)
		}
		for _, s := range track.samples {
			if s.Offset < 0 {
				return fmt.Errorf("negative sample offset")
			}
			n, err := io.CopyBuffer(w, io.NewSectionReader(source, s.Offset, int64(s.Size)), buf)
			if err != nil {
				return err
			}
			if n != int64(s.Size) {
				return io.ErrUnexpectedEOF
			}
		}
	}
	return nil
}

func buildMoof(seq uint32, tracks []fragmentTrack) ([]byte, error) {
	buf := &bytesWriter{}
	w := mp4.NewWriter(buf)
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoof()}); err != nil {
		return nil, err
	}
	if err := writeBox(w, &mp4.Mfhd{SequenceNumber: seq}); err != nil {
		return nil, err
	}
	for _, t := range tracks {
		if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTraf()}); err != nil {
			return nil, err
		}
		tfhd := &mp4.Tfhd{TrackID: t.id}
		tfhd.SetFlags(mp4.TfhdDefaultBaseIsMoof)
		if err := writeBox(w, tfhd); err != nil {
			return nil, err
		}
		tfdt := &mp4.Tfdt{BaseMediaDecodeTimeV1: t.decode}
		tfdt.SetVersion(1)
		if err := writeBox(w, tfdt); err != nil {
			return nil, err
		}
		if err := writeBox(w, t.trun); err != nil {
			return nil, err
		}
		if _, err := w.EndBox(); err != nil {
			return nil, err
		}
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}
	return buf.bytes(), nil
}

func writeBox(w *mp4.Writer, box mp4.IImmutableBox) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: box.GetType()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeFtyp(w *mp4.Writer, codec string) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeFtyp()}); err != nil {
		return err
	}
	compatible := []mp4.CompatibleBrandElem{
		{CompatibleBrand: [4]byte{'i', 's', 'o', '6'}},
		{CompatibleBrand: [4]byte{'m', 'p', '4', '1'}},
		{CompatibleBrand: [4]byte{'i', 's', 'o', '5'}},
	}
	if codec == "h265" {
		compatible = append(compatible, mp4.CompatibleBrandElem{CompatibleBrand: [4]byte{'h', 'v', 'c', '1'}})
	} else {
		compatible = append(compatible, mp4.CompatibleBrandElem{CompatibleBrand: [4]byte{'a', 'v', 'c', '1'}})
	}
	ftyp := &mp4.Ftyp{
		MajorBrand:       [4]byte{'i', 's', 'o', '5'},
		MinorVersion:     0x200,
		CompatibleBrands: compatible,
	}
	if _, err := mp4.Marshal(w, ftyp, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeInitMoov(w *mp4.Writer, info *merge.SegmentInfo) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoov()}); err != nil {
		return err
	}
	audio := hasAAC(info)
	nextTrack := audioTrackID
	if audio {
		nextTrack++
	}
	if err := writeInitMvhd(w, nextTrack); err != nil {
		return err
	}
	if err := writeInitTrak(w, info, videoTrackID); err != nil {
		return err
	}
	if audio {
		if err := writeInitTrak(w, info, audioTrackID); err != nil {
			return err
		}
	}
	if err := writeMvex(w, audio); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeInitMvhd(w *mp4.Writer, nextTrack uint32) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMvhd()}); err != nil {
		return err
	}
	mvhd := &mp4.Mvhd{
		Timescale:   1000,
		Rate:        0x00010000,
		Volume:      0x0100,
		NextTrackID: nextTrack,
		Matrix: [9]int32{
			0x00010000, 0, 0,
			0, 0x00010000, 0,
			0, 0, 0x40000000,
		},
	}
	if _, err := mp4.Marshal(w, mvhd, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeInitTrak(w *mp4.Writer, info *merge.SegmentInfo, trackID uint32) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTrak()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTkhd()}); err != nil {
		return err
	}
	tkhd := &mp4.Tkhd{
		TrackID: trackID,
		Width:   uint32(info.Width) << 16,
		Height:  uint32(info.Height) << 16,
		Volume:  0,
		Matrix: [9]int32{
			0x00010000, 0, 0,
			0, 0x00010000, 0,
			0, 0, 0x40000000,
		},
	}
	if trackID == audioTrackID {
		tkhd.Width, tkhd.Height = 0, 0
		tkhd.Volume = 0x0100
	}
	tkhd.SetFlags(0x000007)
	if _, err := mp4.Marshal(w, tkhd, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if err := writeInitMdia(w, info, trackID); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeInitMdia(w *mp4.Writer, info *merge.SegmentInfo, trackID uint32) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdia()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdhd()}); err != nil {
		return err
	}
	ts := videoTimescale(info)
	if trackID == audioTrackID {
		ts = info.AudioTimescale
	}
	if _, err := mp4.Marshal(w, &mp4.Mdhd{Timescale: ts, Language: [3]byte{0x15, 0xC0, 0x00}}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeHdlr()}); err != nil {
		return err
	}
	handler := &mp4.Hdlr{HandlerType: [4]byte{'v', 'i', 'd', 'e'}, Name: "VideoHandler"}
	if trackID == audioTrackID {
		handler.HandlerType = [4]byte{'s', 'o', 'u', 'n'}
		handler.Name = "SoundHandler"
	}
	if _, err := mp4.Marshal(w, handler, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if err := writeInitMinf(w, info, trackID); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeInitMinf(w *mp4.Writer, info *merge.SegmentInfo, trackID uint32) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMinf()}); err != nil {
		return err
	}
	if trackID == audioTrackID {
		if err := writeBox(w, &mp4.Smhd{}); err != nil {
			return err
		}
	} else {
		vmhd := &mp4.Vmhd{}
		vmhd.SetFlags(1)
		if err := writeBox(w, vmhd); err != nil {
			return err
		}
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeDinf()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeDref()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Dref{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("url ")}); err != nil {
		return err
	}
	urlBox := &mp4.Url{}
	urlBox.SetFlags(0x000001)
	if _, err := mp4.Marshal(w, urlBox, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if err := writeInitStbl(w, info, trackID); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeInitStbl(w *mp4.Writer, info *merge.SegmentInfo, trackID uint32) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStbl()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStsd()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stsd{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	if trackID == audioTrackID {
		if err := writeAACEntry(w, info.AudioConfig); err != nil {
			return err
		}
	} else if info.Codec == "h265" {
		if err := writeH265Entry(w, info); err != nil {
			return err
		}
	} else {
		if err := writeH264Entry(w, info); err != nil {
			return err
		}
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	empties := []mp4.IImmutableBox{&mp4.Stts{}, &mp4.Stsc{}, &mp4.Stsz{}, &mp4.Stco{}}
	for _, box := range empties {
		if _, err := w.StartBox(&mp4.BoxInfo{Type: box.GetType()}); err != nil {
			return err
		}
		if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil {
			return err
		}
	}
	_, err := w.EndBox()
	return err
}

func writeH264Entry(w *mp4.Writer, info *merge.SegmentInfo) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avc1")}); err != nil {
		return err
	}
	avc1 := &mp4.VisualSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("avc1")},
			DataReferenceIndex: 1,
		},
		Width:           info.Width,
		Height:          info.Height,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
	}
	if _, err := mp4.Marshal(w, avc1, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avcC")}); err != nil {
		return err
	}
	profile, compat, level := byte(0x42), byte(0), byte(0x1e)
	if len(info.SPS) >= 4 {
		profile, compat, level = info.SPS[1], info.SPS[2], info.SPS[3]
	}
	avcC := &mp4.AVCDecoderConfiguration{
		AnyTypeBox:                 mp4.AnyTypeBox{Type: mp4.StrToBoxType("avcC")},
		ConfigurationVersion:       1,
		Profile:                    profile,
		ProfileCompatibility:       compat,
		Level:                      level,
		LengthSizeMinusOne:         3,
		NumOfSequenceParameterSets: 1,
		SequenceParameterSets:      []mp4.AVCParameterSet{{Length: uint16(len(info.SPS)), NALUnit: info.SPS}},
		NumOfPictureParameterSets:  1,
		PictureParameterSets:       []mp4.AVCParameterSet{{Length: uint16(len(info.PPS)), NALUnit: info.PPS}},
	}
	if _, err := mp4.Marshal(w, avcC, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeH265Entry(w *mp4.Writer, info *merge.SegmentInfo) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hvc1")}); err != nil {
		return err
	}
	hvc1 := &mp4.VisualSampleEntry{
		SampleEntry: mp4.SampleEntry{
			AnyTypeBox:         mp4.AnyTypeBox{Type: mp4.StrToBoxType("hvc1")},
			DataReferenceIndex: 1,
		},
		Width:           info.Width,
		Height:          info.Height,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
	}
	if _, err := mp4.Marshal(w, hvc1, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("hvcC")}); err != nil {
		return err
	}
	hvcC := &mp4.HvcC{
		ConfigurationVersion: 1,
		GeneralProfileIdc:    1,
		GeneralLevelIdc:      93,
		ChromaFormatIdc:      1,
		NumTemporalLayers:    1,
		LengthSizeMinusOne:   3,
		NumOfNaluArrays:      3,
		NaluArrays: []mp4.HEVCNaluArray{
			{Completeness: true, NaluType: 32, NumNalus: 1, Nalus: []mp4.HEVCNalu{{Length: uint16(len(info.VPS)), NALUnit: info.VPS}}},
			{Completeness: true, NaluType: 33, NumNalus: 1, Nalus: []mp4.HEVCNalu{{Length: uint16(len(info.SPS)), NALUnit: info.SPS}}},
			{Completeness: true, NaluType: 34, NumNalus: 1, Nalus: []mp4.HEVCNalu{{Length: uint16(len(info.PPS)), NALUnit: info.PPS}}},
		},
	}
	if _, err := mp4.Marshal(w, hvcC, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeAACEntry(w *mp4.Writer, asc []byte) error {
	var cfg mpeg4audio.AudioSpecificConfig
	if err := cfg.Unmarshal(asc); err != nil {
		return fmt.Errorf("invalid AAC decoder configuration: %w", err)
	}
	rate := cfg.SampleRate
	if cfg.ExtensionSampleRate != 0 {
		rate = cfg.ExtensionSampleRate
	}
	channels := cfg.ChannelCount
	if channels == 0 || cfg.ExtensionType == mpeg4audio.ObjectTypePS {
		channels = 2 // The decoder can resolve a PCE from the retained ASC/AU.
	}
	boxType := mp4.StrToBoxType("mp4a")
	if _, err := w.StartBox(&mp4.BoxInfo{Type: boxType}); err != nil {
		return err
	}
	entry := &mp4.AudioSampleEntry{
		SampleEntry:  mp4.SampleEntry{AnyTypeBox: mp4.AnyTypeBox{Type: boxType}, DataReferenceIndex: 1},
		ChannelCount: uint16(channels), SampleSize: 16,
	}
	// Rates above 65535 do not fit the legacy 16.16 field. mdhd and ASC
	// still contain the exact clock and decoder rate.
	if rate <= math.MaxUint16 {
		entry.SampleRate = uint32(rate) << 16
	}
	if _, err := mp4.Marshal(w, entry, mp4.Context{}); err != nil {
		return err
	}
	// ES_Descriptor + DecoderConfig + original AudioSpecificConfig + SLConfig.
	esds := &mp4.Esds{Descriptors: []mp4.Descriptor{
		{Tag: mp4.ESDescrTag, Size: uint32(25 + len(asc)), ESDescriptor: &mp4.ESDescriptor{ESID: uint16(audioTrackID)}},
		{Tag: mp4.DecoderConfigDescrTag, Size: uint32(13 + len(asc)), DecoderConfigDescriptor: &mp4.DecoderConfigDescriptor{
			ObjectTypeIndication: 0x40, StreamType: 0x05, Reserved: true,
		}},
		{Tag: mp4.DecSpecificInfoTag, Size: uint32(len(asc)), Data: asc},
		{Tag: mp4.SLConfigDescrTag, Size: 1, Data: []byte{2}},
	}}
	if err := writeBox(w, esds); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

func writeMvex(w *mp4.Writer, audio bool) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMvex()}); err != nil {
		return err
	}
	if err := writeBox(w, &mp4.Trex{TrackID: videoTrackID, DefaultSampleDescriptionIndex: 1}); err != nil {
		return err
	}
	if audio {
		if err := writeBox(w, &mp4.Trex{TrackID: audioTrackID, DefaultSampleDescriptionIndex: 1}); err != nil {
			return err
		}
	}
	_, err := w.EndBox()
	return err
}

// bytesWriter is an io.WriteSeeker backed by a growable buffer.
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
	case io.SeekStart:
		b.pos = offset
	case io.SeekCurrent:
		b.pos += offset
	case io.SeekEnd:
		b.pos = int64(len(b.data)) + offset
	}
	if b.pos < 0 {
		b.pos = 0
	}
	return b.pos, nil
}

func (b *bytesWriter) bytes() []byte {
	return b.data
}
