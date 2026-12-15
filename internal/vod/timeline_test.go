package vod

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/abema/go-mp4"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestPlaylistShiftsFollowDecodeAndDisplayEnds(t *testing.T) {
	first := &merge.SegmentInfo{
		Timescale: 1000,
		Samples: []merge.SampleEntry{
			{Duration: 100, IsKeyFrame: true},
			{Duration: 100, CompositionOffset: 80}, // display end is 280 ms
		},
		HasAudio: true, AudioTimescale: 48000, AudioConfig: []byte{0x11, 0x88},
		AudioTimelineOffset: time.Millisecond,
		AudioSamples:        []merge.SampleEntry{{Duration: 14399}}, // ends just below 301 ms
	}
	next := &merge.SegmentInfo{
		Timescale: 1000,
		Samples: []merge.SampleEntry{
			{Duration: 1000, IsKeyFrame: true},
			{Duration: 100, CompositionOffset: -20, IsKeyFrame: true},
		},
	}
	begin := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	items := []PlaylistItem{
		{Recording: &model.Recording{ID: "one", StartedAt: begin}, Info: first, Frags: SplitFragments(first)},
		{Recording: &model.Recording{ID: "two", StartedAt: begin.Add(time.Hour)}, Info: next, Frags: ClipFragments(next, 1, 1)},
		{Recording: &model.Recording{ID: "three"}, Info: next, Frags: ClipFragments(next, 0, 0)},
	}
	// The second recording is clipped, so it needs a negative offset even
	// though it appears after the first. The third sees the rounded DTS end.
	require.Equal(t, []time.Duration{0, -679020833, 421 * time.Millisecond}, playlistShifts(items))
	body := BuildPlaylist("cam", items, "/vod/{recId}")
	require.Contains(t, body, "/vod/one/f0-1.m4s\n")
	require.Contains(t, body, "/vod/two/f1-1.m4s?shift_ns=-679020833\n")
	require.Contains(t, body, "/vod/three/f0-0.m4s?shift_ns=421000000\n")
	require.Contains(t, body, "#EXT-X-PROGRAM-DATE-TIME:2026-12-11T01:00:01Z")

	first.HasAudio = false
	require.Equal(t, []time.Duration{0, -700 * time.Millisecond, 400 * time.Millisecond}, playlistShifts(items))
	first.UnsupportedAudio = true
	require.NotContains(t, BuildPlaylist("cam", items, "/vod/{recId}"), "shift_ns=")
}

func TestWriteShiftedFragmentPreservesCompositionAndPayload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples")
	require.NoError(t, os.WriteFile(path, []byte("VA"), 0o600))
	info := &merge.SegmentInfo{
		FilePath: path, Timescale: 1000,
		Samples:  []merge.SampleEntry{{Size: 1, Duration: 100, IsKeyFrame: true, CompositionOffset: -10}},
		HasAudio: true, AudioTimescale: 48000, AudioConfig: []byte{0x11, 0x88},
		AudioTimelineOffset: 5 * time.Millisecond,
		AudioSamples:        []merge.SampleEntry{{Offset: 1, Size: 1, Duration: 1024}},
	}
	var local, shifted, invalid bytes.Buffer
	require.NoError(t, WriteFragment(&local, info, 1, 0, 0))
	require.NoError(t, WriteShiftedFragment(&shifted, info, 1, 0, 0, time.Second+time.Nanosecond))
	extract := func(buf *bytes.Buffer, kind mp4.BoxType) []*mp4.BoxInfoWithPayload {
		t.Helper()
		boxes, err := mp4.ExtractBoxWithPayload(bytes.NewReader(buf.Bytes()), nil, mp4.BoxPath{mp4.BoxTypeMoof(), mp4.BoxTypeTraf(), kind})
		require.NoError(t, err)
		require.Len(t, boxes, 2)
		return boxes
	}
	times := extract(&shifted, mp4.BoxTypeTfdt())
	require.EqualValues(t, 1001, times[0].Payload.(*mp4.Tfdt).BaseMediaDecodeTimeV1)
	require.EqualValues(t, 48241, times[1].Payload.(*mp4.Tfdt).BaseMediaDecodeTimeV1)
	localRuns, shiftedRuns := extract(&local, mp4.BoxTypeTrun()), extract(&shifted, mp4.BoxTypeTrun())
	for i := range localRuns {
		require.Equal(t, localRuns[i].Payload, shiftedRuns[i].Payload)
	}
	require.Equal(t, "VA", shifted.String()[shiftedRuns[0].Payload.(*mp4.Trun).DataOffset:])
	require.ErrorIs(t, WriteShiftedFragment(&invalid, info, 1, 0, 0, -time.Second), ErrInvalidFragmentShift)
	require.Zero(t, invalid.Len())
}

func TestPlaylistShiftsDoNotAccumulateVideoCompositionDelay(t *testing.T) {
	info := &merge.SegmentInfo{
		Timescale: 1000,
		Samples: []merge.SampleEntry{
			{Duration: 40, CompositionOffset: 80, IsKeyFrame: true},
			{Duration: 40, CompositionOffset: 120},
			{Duration: 40, CompositionOffset: 40},
		},
	}
	frags := SplitFragments(info)
	items := []PlaylistItem{
		{Recording: &model.Recording{ID: "a"}, Info: info, Frags: frags},
		{Recording: &model.Recording{ID: "b"}, Info: info, Frags: frags},
		{Recording: &model.Recording{ID: "c"}, Info: info, Frags: frags},
	}
	require.Equal(t, []time.Duration{0, 120 * time.Millisecond, 240 * time.Millisecond}, playlistShifts(items))
}
