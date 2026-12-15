// Command g726-export extracts original packets or produces a separate AAC file.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
)

func main() {
	out := flag.String("out", "", "new output path (never overwrite)")
	aac := flag.Bool("aac", false, "make an AAC/ADTS derivative with ffmpeg")
	play := flag.Bool("playback", false, "copy last video with AAC after decoding all preceding packets")
	flag.Parse()
	if err := run(*out, *aac, *play, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(path string, aac, play bool, inputs []string) error {
	if (play && aac) || path == "" || len(inputs) == 0 {
		return fmt.Errorf("usage: g726-export -out NEW_FILE [-aac|-playback] SEGMENT_0.mp4 [SEGMENT_1.mp4 ...]")
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), ".g726-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	raw := filepath.Join(dir, "payload")
	f, err := os.Create(raw)
	if err != nil {
		return err
	}
	h, err := g726.Export(inputs, f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	fmt.Fprintf(os.Stderr, "format=%s bits=%d rate=8000 mono\n", h.Format(), h.Bits)
	if play {
		// Decode from the beginning. Trimming the compressed stream itself would
		// destroy the predictor state. Express offsets in 8000 Hz samples.
		start := h.LastVideoDTSNS/125000 - h.FirstPTS
		if start >= h.Samples || start < -80000 {
			return fmt.Errorf("no usable G.726 overlap with last video")
		}
		filter := fmt.Sprintf("atrim=start_sample=%d,asetpts=PTS-STARTPTS", max(start, 0))
		if start < 0 {
			filter += fmt.Sprintf(",adelay=%dS:all=1", -start)
		}
		video, err := filepath.Abs(inputs[len(inputs)-1])
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, "playback.mp4")
		cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "mov", "-i", video, "-f", h.Format(), "-code_size", strconv.Itoa(int(h.Bits)), "-i", raw, "-map", "0:v:0", "-map", "1:a:0", "-af", filter, "-c:v", "copy", "-c:a", "aac", "-movflags", "+faststart", dst)
		cmd.Stderr = os.Stderr
		if err = cmd.Run(); err != nil {
			return err
		}
		raw = dst
	} else if aac {
		dst := filepath.Join(dir, "audio.aac")
		cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", h.Format(), "-code_size", strconv.Itoa(int(h.Bits)), "-i", raw, "-c:a", "aac", "-f", "adts", dst)
		cmd.Stderr = os.Stderr
		if err = cmd.Run(); err != nil {
			return err
		}
		raw = dst
	}
	return os.Link(raw, path)
}
