package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/stretchr/testify/require"
)

func TestExportHistory(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg")
	}
	dir := t.TempDir()
	payload, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=700:sample_rate=8000", "-t", "2", "-c:a", "g726", "-b:a", "24000", "-f", "g726", "-").Output()
	require.NoError(t, err)
	require.Len(t, payload, 6000)
	paths := []string{filepath.Join(dir, "a.mp4"), filepath.Join(dir, "b.mp4")}
	for i, path := range paths {
		require.NoError(t, exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-t", "1", "-c:v", "libx264", "-threads", "1", path).Run())
		a := g726.Archive{Header: g726.Header{Version: 1, Channels: 1, SampleRate: 8000, HighFirst: 1, Bits: 3, VideoDTSNS: int64(i) * 1e9, Segment: uint32(i)}}
		require.NoError(t, a.Add(g726.Packet{PTS: int64(i * 8000), Sequence: uint16(i)}, payload[i*3000:(i+1)*3000]))
		require.NoError(t, a.Append(path))
	}
	before, err := os.ReadFile(paths[1])
	require.NoError(t, err)
	out := filepath.Join(dir, "play.mp4")
	require.Error(t, run(out, false, true, paths[1:]))
	require.NoError(t, run(out, false, true, paths))
	require.NoError(t, exec.Command(ff, "-v", "error", "-xerror", "-i", out, "-map", "0:a", "-map", "0:v", "-f", "null", "-").Run())
	require.Error(t, run(paths[1], false, false, paths))
	after, err := os.ReadFile(paths[1])
	require.NoError(t, err)
	require.Equal(t, before, after)
}
