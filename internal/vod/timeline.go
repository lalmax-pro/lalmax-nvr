package vod

import (
	"math"
	"time"
)

// shiftDecodeTime rounds a signed translation up in each track's clock.
// This keeps a new recording at or after the preceding track's end.
func shiftDecodeTime(decode uint64, shift time.Duration, rate uint32) (uint64, bool) {
	ns := uint64(shift)
	if shift < 0 {
		ns = -ns
	}
	sec, rem := ns/uint64(time.Second), ns%uint64(time.Second)
	frac := rem * uint64(rate)
	if shift >= 0 {
		frac += uint64(time.Second) - 1
	}
	frac /= uint64(time.Second)
	if sec > (math.MaxUint64-frac)/uint64(rate) {
		return 0, false
	}
	offset := sec*uint64(rate) + frac
	if shift < 0 {
		return decode - offset, decode >= offset
	}
	return decode + offset, decode <= math.MaxUint64-offset
}

// mediaTime converts a signed track boundary with outward rounding. Leave
// headroom for subtraction/addition when placing windows on the playlist.
func mediaTime(ticks int64, rate uint32, upper bool) (time.Duration, bool) {
	sec, rem := ticks/int64(rate), ticks%int64(rate)
	const maxSeconds = math.MaxInt64 / 4 / int64(time.Second)
	if sec < -maxSeconds || sec > maxSeconds {
		return 0, false
	}
	ns := rem * int64(time.Second)
	result := time.Duration(sec)*time.Second + time.Duration(ns/int64(rate))
	if upper && ns%int64(rate) > 0 {
		result++
	} else if !upper && ns%int64(rate) < 0 {
		result--
	}
	return result, true
}

type trackSpan struct {
	rate           uint32
	start, end     int64
	ptsMin, ptsEnd int64
}

// itemTimeline uses the selected samples (including any final AAC tail),
// not wall-clock metadata or rounded EXTINF. B-pictures can move the
// display span beyond the decode end.
func itemTimeline(it PlaylistItem) ([]trackSpan, bool) {
	info := it.Info
	// G.711 is converted on demand by the media handler. Its AAC sample
	// inventory isn't known yet, so retain its per-recording timeline.
	if info == nil || info.UnsupportedAudio {
		return nil, false
	}
	first, last := it.Frags[0].First, it.Frags[len(it.Frags)-1].Last
	if first < 0 || last < first || last >= len(info.Samples) {
		return nil, false
	}
	var spans []trackSpan
	for _, track := range fragmentTracks(info, first, last) {
		rate := videoTimescale(info)
		if track.id == audioTrackID {
			rate = info.AudioTimescale
		}
		if track.decode > math.MaxInt64 {
			return nil, false
		}
		dts := int64(track.decode)
		span := trackSpan{rate: rate, start: dts, ptsMin: math.MaxInt64, ptsEnd: math.MinInt64}
		for _, s := range track.samples {
			cts, duration := s.CompositionOffset, int64(s.Duration)
			if cts < math.MinInt32 || cts > math.MaxUint32 || dts > math.MaxInt64-duration-max(0, cts) {
				return nil, false
			}
			span.ptsMin = min(span.ptsMin, dts+cts)
			dts += duration
			span.ptsEnd = max(span.ptsEnd, dts+cts)
		}
		span.end = dts
		spans = append(spans, span)
	}
	return spans, true
}

// playlistShifts packs recordings on one media timeline without changing their
// wall-clock tags or discontinuity boundaries. The first item keeps its local
// clock for single-recording playback and exports starting inside a recording.
func playlistShifts(items []PlaylistItem) []time.Duration {
	if len(items) < 2 {
		return nil
	}
	shifts := make([]time.Duration, len(items))
	var decodeEnd, displayEnd time.Duration
	seen := false
	for i, it := range items {
		if it.Recording == nil || len(it.Frags) == 0 {
			continue
		}
		spans, ok := itemTimeline(it)
		if !ok {
			return nil
		}
		shift := time.Duration(math.MinInt64)
		for _, s := range spans {
			dts, decodeOK := mediaTime(s.start, s.rate, false)
			pts, displayOK := mediaTime(s.ptsMin, s.rate, false)
			if !decodeOK || !displayOK {
				return nil
			}
			shift = max(shift, decodeEnd-dts, displayEnd-pts)
		}
		if !seen {
			shift = 0
		}
		shifts[i] = shift
		seen = true
		for _, s := range spans {
			end, ok := shiftDecodeTime(uint64(s.end), shift, s.rate)
			if !ok || end > math.MaxInt64 {
				return nil
			}
			offset := int64(end) - s.end
			if offset > 0 && s.ptsEnd > math.MaxInt64-offset {
				return nil
			}
			dts, decodeOK := mediaTime(int64(end), s.rate, true)
			pts, displayOK := mediaTime(s.ptsEnd+offset, s.rate, true)
			if !decodeOK || !displayOK {
				return nil
			}
			decodeEnd = max(decodeEnd, dts)
			displayEnd = max(displayEnd, pts)
		}
	}
	return shifts
}
