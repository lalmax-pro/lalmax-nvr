package merge

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abema/go-mp4"
	"github.com/stretchr/testify/require"
)

func TestApplyCompositionOffsets(t *testing.T) {
	unsigned := &mp4.Ctts{Entries: []mp4.CttsEntry{{SampleCount: 2, SampleOffsetV0: 0xffffffff}}}
	samples := make([]SampleEntry, 2)
	require.NoError(t, applyCompositionOffsets(samples, unsigned))
	require.EqualValues(t, 0xffffffff, samples[0].CompositionOffset)
	require.Equal(t, samples[0].CompositionOffset, samples[1].CompositionOffset)
	require.ErrorContains(t, applyCompositionOffsets(samples[:1], unsigned), "invalid ctts run")
	require.ErrorContains(t, applyCompositionOffsets(make([]SampleEntry, 3), unsigned), "ctts covers")
	require.ErrorContains(t, writeMergeCTTS(nil, []mergedSample{{compositionOffset: -1}, {compositionOffset: 0xffffffff}}), "do not fit")
}

func TestMergeAndAppendPreserveRealBFramesAndAAC(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("real B-frame test requires ffmpeg")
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
		t.Skip("real B-frame test requires libx264")
	}
	for _, test := range []struct {
		name  string
		flags string
	}{
		{"unsigned", "+faststart"},
		{"signed", "+faststart+negative_cts_offsets"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			var inputs []*SegmentInfo
			var wantSamples []SampleEntry
			var wantFrames []string
			audioCount := 0
			hashes := func(path string) []string {
				out := run("-nostdin", "-v", "error", "-xerror", "-i", path, "-map", "0:v:0", "-fps_mode", "passthrough", "-threads", "1", "-f", "framemd5", "-")
				var h []string
				for _, line := range strings.Split(out, "\n") {
					if strings.HasPrefix(line, "0,") {
						h = append(h, strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:]))
					}
				}
				return h
			}
			hasOffset, hasNegative := false, false
			for i, frequency := range []string{"440", "550", "660"} {
				src := filepath.Join(dir, frequency+".mp4")
				video := "testsrc2=size=128x96:rate=25"
				if i == 1 {
					video += ",hflip"
				}
				if i == 2 {
					video += ",vflip"
				}
				run("-nostdin", "-v", "error", "-f", "lavfi", "-i", video, "-f", "lavfi", "-i",
					"sine=frequency="+frequency+":sample_rate=48000", "-t", "1", "-c:v", "libx264",
					"-threads", "1", "-x264-params", "b-adapt=0:slices=2", "-bf", "2", "-g", "12",
					"-c:a", "aac", "-use_editlist", "0", "-movflags", test.flags, src)
				info, err := ParseSegmentTables(src) // Same path as the rolling manager.
				require.NoError(t, err)
				require.True(t, info.HasAudio)
				inputs = append(inputs, info)
				for _, s := range info.Samples {
					hasOffset = hasOffset || s.CompositionOffset != 0
					hasNegative = hasNegative || s.CompositionOffset < 0
					s.Offset = 0
					wantSamples = append(wantSamples, s)
				}
				wantFrames = append(wantFrames, hashes(src)...)
				audioCount += info.AudioSampleCount
			}
			require.True(t, hasOffset, "fixture must contain reordered video")
			require.Equal(t, test.name == "signed", hasNegative)
			merged := filepath.Join(dir, "merged.mp4")
			require.NoError(t, MergeMP4Segments(inputs[:2], merged))
			verify := func(want []SampleEntry, frames []string, nAudio int) *SegmentInfo {
				t.Helper()
				info, err := ParseSegmentTables(merged)
				require.NoError(t, err)
				require.True(t, info.HasAudio)
				require.Equal(t, nAudio, info.AudioSampleCount)
				require.Equal(t, frames, hashes(merged), "decoded display order across joins")
				require.Len(t, info.Samples, len(want))
				for i, s := range info.Samples {
					s.Offset = 0
					require.Equal(t, want[i], s, "sample %d", i)
				}
				run("-nostdin", "-v", "error", "-xerror", "-i", merged, "-map", "0:a:0", "-f", "null", "-")
				return info
			}
			n := inputs[0].SampleCount + inputs[1].SampleCount
			base := verify(wantSamples[:n], wantFrames[:n], audioCount-inputs[2].AudioSampleCount)
			require.NoError(t, AppendMP4Samples(base, inputs[2:]))
			verify(wantSamples, wantFrames, audioCount)
		})
	}
}
