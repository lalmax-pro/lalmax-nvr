package vod

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/stretchr/testify/require"
)

func TestG711DerivativeKeepsOriginalAndVideoSamples(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	for _, law := range []byte{0, 1} {
		path := filepath.Join(t.TempDir(), "recording.mp4")
		video, err := merge.ParseSegment(createTinyH264(t, t.TempDir()))
		require.NoError(t, err)
		m := muxer.NewMP4Muxer(path)
		v, err := m.AddH264Track(video.SPS, video.PPS)
		require.NoError(t, err)
		a, err := m.AddAudioTrack("g711", []byte{law, 0, 0, 0x1f, 0x40})
		require.NoError(t, err)
		require.NoError(t, m.WriteSample(v, []byte{0x65, 0x88, 0x80, 0x40}, 0, time.Second))
		for i := range 20 {
			require.NoError(t, m.WriteAudioSample(a, make([]byte, 160), time.Duration(i)*20*time.Millisecond, 20*time.Millisecond))
		}
		require.NoError(t, m.Close())
		original, err := os.ReadFile(path)
		require.NoError(t, err)
		info, err := merge.ParseSegment(path)
		require.NoError(t, err)
		require.True(t, info.UnsupportedAudio)
		require.True(t, info.G711)
		frames := append([]merge.SampleEntry(nil), info.Samples...)
		require.NoError(t, DeriveG711Audio(context.Background(), ffmpeg, path, info))
		require.False(t, info.UnsupportedAudio)
		require.True(t, info.HasAudio)
		require.EqualValues(t, 48000, info.AudioTimescale)
		require.Equal(t, frames, info.Samples)
		require.InDelta(t, .4, float64(len(info.AudioSamples)*aacFrameTicks)/g711AACRate, .025)
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, original, after)
	}
}

func TestDerivativeRejectsMalformedOrOversizedAudio(t *testing.T) {
	_, err := aacSamples([]byte{0xff, 0xf1})
	require.Error(t, err)
	b := &limitedAudioBuffer{}
	n, err := b.Write(make([]byte, maxDerivedAudioBytes+1))
	require.Error(t, err)
	require.Zero(t, n)
}
