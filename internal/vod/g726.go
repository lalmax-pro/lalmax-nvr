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
	if h.Version == 2 && h.Gaps == 0 {
		return 1, nil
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

// Restore a verified checkpoint or decode v1 from generation start. Trim only after decoding.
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
	var h g726.Timeline
	var input []string
	if len(paths) == 1 {
		h, err = g726.DecodeSegment(paths[0], &boundedHistory{ctx, 32 << 20, f})
		if err == nil {
			input = []string{"-f", "s16le", "-ar", "8000", "-ac", "1"}
		} else if err != g726.ErrLegacy {
			return err
		}
	}
	if input == nil {
		h, err = g726.Export(paths, &boundedHistory{ctx, 32 << 20, f})
		input = []string{"-f", h.Format(), "-code_size", strconv.Itoa(int(h.Bits))}
	}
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
	args := append([]string{"-nostdin", "-loglevel", "error", "-protocol_whitelist", "pipe"}, input...)
	cmd := exec.CommandContext(ctx, ffmpeg, append(args, "-i", "pipe:0", "-af", filter, "-t", fmt.Sprintf("%.6f", info.TotalDuration.Seconds()), "-c:a", "aac", "-profile:a", "aac_low", "-ac", "1", "-ar", "48000", "-b:a", "48k", "-f", "adts", "pipe:1")...)
	cmd.Stdin = f
	return attachAAC(cmd, info)
}
