package vod

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abema/go-mp4"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/stretchr/testify/require"
)

func TestFragmentTracksKeepAACBoundariesAndRunOffsets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples")
	require.NoError(t, os.WriteFile(path, []byte("XYabcde"), 0o600))
	info := &merge.SegmentInfo{
		FilePath: path, Timescale: 1000,
		Samples: []merge.SampleEntry{
			{Offset: 0, Size: 1, Duration: 100, CompositionOffset: 80, IsKeyFrame: true},
			{Offset: 1, Size: 1, Duration: 100, CompositionOffset: -40, IsKeyFrame: true},
		},
		HasAudio: true, AudioTimescale: 48000, AudioConfig: []byte{0x11, 0x88},
		AudioTimelineOffset: 5 * time.Millisecond,
	}
	for i := range 5 {
		info.AudioSamples = append(info.AudioSamples, merge.SampleEntry{Offset: int64(2 + i), Size: 1, Duration: 2000})
	}
	var init bytes.Buffer
	require.NoError(t, WriteInit(&init, info))
	trex, err := mp4.ExtractBoxWithPayload(bytes.NewReader(init.Bytes()), nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeMvex(), mp4.BoxTypeTrex()})
	require.NoError(t, err)
	require.Len(t, trex, 2)
	require.Equal(t, videoTrackID, trex[0].Payload.(*mp4.Trex).TrackID)
	require.Equal(t, audioTrackID, trex[1].Payload.(*mp4.Trex).TrackID)
	for i, want := range []struct {
		payload  string
		audioDTS uint64
		version  uint8
	}{
		{"Xabc", 240, 0},
		{"Yde", 6240, 1},
	} {
		var frag bytes.Buffer
		require.NoError(t, WriteFragment(&frag, info, uint32(i+1), i, i))
		extract := func(kind mp4.BoxType) []*mp4.BoxInfoWithPayload {
			t.Helper()
			boxes, err := mp4.ExtractBoxWithPayload(bytes.NewReader(frag.Bytes()), nil, mp4.BoxPath{mp4.BoxTypeMoof(), mp4.BoxTypeTraf(), kind})
			require.NoError(t, err)
			require.Len(t, boxes, 2)
			return boxes
		}
		runs := extract(mp4.BoxTypeTrun())
		video := runs[0].Payload.(*mp4.Trun)
		audio := runs[1].Payload.(*mp4.Trun)
		require.Equal(t, want.version, video.GetVersion())
		if want.version == 0 {
			require.EqualValues(t, 80, video.Entries[0].SampleCompositionTimeOffsetV0)
		} else {
			require.EqualValues(t, -40, video.Entries[0].SampleCompositionTimeOffsetV1)
		}
		require.Equal(t, video.DataOffset+1, audio.DataOffset)
		require.Equal(t, want.payload, frag.String()[video.DataOffset:])
		require.Equal(t, uint32(len(want.payload)-1), audio.SampleCount)
		require.Zero(t, audio.GetFlags()&0x000800)
		times := extract(mp4.BoxTypeTfdt())
		require.EqualValues(t, i*100, times[0].Payload.(*mp4.Tfdt).BaseMediaDecodeTimeV1)
		require.Equal(t, want.audioDTS, times[1].Payload.(*mp4.Tfdt).BaseMediaDecodeTimeV1)
	}
}

func TestClipFragmentsPrerollsToSyncAndUpdatesDuration(t *testing.T) {
	info := &merge.SegmentInfo{Timescale: 1000}
	for i := range 20 {
		info.Samples = append(info.Samples, merge.SampleEntry{Duration: 1000, IsKeyFrame: i%3 == 0})
	}
	got := ClipFragments(info, 4, 7)
	require.Equal(t, []FragmentRange{
		{First: 3, Last: 5, DecodeTime: 3000, Duration: 3 * time.Second},
		{First: 6, Last: 8, DecodeTime: 6000, Duration: 3 * time.Second},
	}, got)
}

func TestRealAVFragmentsKeepDisplayOrderAndAAC(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
		return string(out)
	}
	if !strings.Contains(run("-hide_banner", "-encoders"), "libx264 ") {
		t.Skip("requires libx264")
	}
	for _, flags := range []string{"+faststart", "+faststart+negative_cts_offsets"} {
		t.Run(flags, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "source.mp4")
			run("-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=25",
				"-f", "lavfi", "-i", "sine=frequency=650:sample_rate=48000", "-t", "13",
				"-c:v", "libx264", "-threads", "1", "-bf", "2", "-g", "25", "-x264-params", "scenecut=0:b-adapt=0",
				"-c:a", "aac", "-use_editlist", "0", "-movflags", flags, src)
			info, err := merge.ParseSegment(src)
			require.NoError(t, err)
			require.True(t, info.HasAudio)
			ranges := SplitFragments(info)
			require.GreaterOrEqual(t, len(ranges), 3)
			write := func(name string, frags []FragmentRange) string {
				t.Helper()
				var fragmented bytes.Buffer
				require.NoError(t, WriteInit(&fragmented, info))
				for i, frag := range frags {
					require.NoError(t, WriteFragment(&fragmented, info, uint32(i+1), frag.First, frag.Last))
				}
				path := filepath.Join(dir, name)
				require.NoError(t, os.WriteFile(path, fragmented.Bytes(), 0o600))
				return path
			}
			dst := write("joined.mp4", ranges)
			frameHashes := func(path string) []string {
				t.Helper()
				out := run("-nostdin", "-v", "error", "-xerror", "-i", path, "-map", "0:v:0", "-fps_mode", "passthrough", "-threads", "1", "-f", "framemd5", "-")
				var hashes []string
				for _, line := range strings.Split(out, "\n") {
					if strings.HasPrefix(line, "0,") {
						hashes = append(hashes, strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:]))
					}
				}
				return hashes
			}
			want := frameHashes(src)
			require.Len(t, want, 325)
			require.Equal(t, want, frameHashes(dst), "display order across fragments")
			audioHash := func(path string) string {
				t.Helper()
				return run("-nostdin", "-v", "error", "-xerror", "-i", path, "-map", "0:a:0", "-c:a", "pcm_s16le", "-f", "hash", "-")
			}
			require.Equal(t, audioHash(src), audioHash(dst), "no AAC samples lost or duplicated at boundaries")
			clipped := ClipFragments(info, 58, 202)
			require.Equal(t, 50, clipped[0].First)
			require.Equal(t, 224, clipped[len(clipped)-1].Last)
			clip := write("clip.mp4", clipped)
			require.Equal(t, want[50:225], frameHashes(clip), "partial export must include full end GOP in display order")
			require.NotEmpty(t, audioHash(clip))
		})
	}
}
