package vod

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
)

const maxHistorySegments = 128

func G726HistoryLength(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	h, err := g726.Peek(f, st.Size())
	if err != nil {
		return 0, err
	}
	if h.Segment >= maxHistorySegments || h.Gaps != 0 {
		return 0, ErrUnsupportedAudio
	}
	return int(h.Segment) + 1, nil
}

type boundedHistory struct {
	ctx       context.Context
	remaining int
	f         *os.File
}

func (w *boundedHistory) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(b) > w.remaining {
		return 0, ErrUnsupportedAudio
	}
	w.remaining -= len(b)
	return w.f.Write(b)
}

// Decode from generation start and trim only after decoding. Do not treat
// a standalone continuation of an ADPCM stream as an independent audio file.
func DeriveG726Audio(ctx context.Context, ffmpeg string, paths []string, info *merge.SegmentInfo) error {
	if !info.G726 || !info.UnsupportedAudio || len(paths) == 0 || len(paths) > maxHistorySegments || info.TotalDuration <= 0 {
		return ErrUnsupportedAudio
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case audioWorkers <- struct{}{}:
		defer func() { <-audioWorkers }()
	case <-ctx.Done():
		return ctx.Err()
	}
	f, err := os.CreateTemp("", "nvr-g726-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h, err := g726.Export(paths, &boundedHistory{ctx, 32 << 20, f})
	if err != nil {
		return err
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	start := h.LastVideoDTSNS/125000 - h.FirstPTS
	if start >= h.Samples || start < -80000 {
		return ErrUnsupportedAudio
	}
	filter := fmt.Sprintf("atrim=start_sample=%d,asetpts=PTS-STARTPTS", max(start, 0))
	if start < 0 {
		filter += fmt.Sprintf(",adelay=%dS:all=1", -start)
	}
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-loglevel", "error", "-protocol_whitelist", "pipe", "-f", h.Format(), "-code_size", strconv.Itoa(int(h.Bits)), "-i", "pipe:0", "-af", filter, "-t", fmt.Sprintf("%.6f", info.TotalDuration.Seconds()), "-c:a", "aac", "-profile:a", "aac_low", "-ac", "1", "-ar", "48000", "-b:a", "48k", "-f", "adts", "pipe:1")
	cmd.Stdin = f
	return attachAAC(cmd, info)
}
