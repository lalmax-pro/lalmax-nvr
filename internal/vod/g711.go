package vod

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
)

const (
	g711AACRate          = 48000
	aacFrameTicks        = 1024
	maxDerivedAudioBytes = 8 << 20
)

var audioWorkers = make(chan struct{}, 2)

// DeriveG711Audio attaches a browser-compatible AAC track to this request's
// parsed recording. Video sample bytes and the original file are untouched.
func DeriveG711Audio(ctx context.Context, ffmpeg, path string, info *merge.SegmentInfo) error {
	if !info.G711 || !info.UnsupportedAudio {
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

	// Restrict the demuxer and protocols; never hand FFmpeg an input URL.
	// ADTS carries fixed-size AAC-LC frames and lets video stay in the source.
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-protocol_whitelist", "file", "-f", "mov", "-ignore_editlist", "1", "-i", path,
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-c:a", "aac", "-profile:a", "aac_low",
		"-ac", "1", "-ar", "48000", "-b:a", "48k", "-f", "adts", "pipe:1")
	return attachAAC(cmd, info)
}

func attachAAC(cmd *exec.Cmd, info *merge.SegmentInfo) error {
	data := &limitedAudioBuffer{}
	cmd.Stdout = data
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("derive AAC: %w", err)
	}
	samples, err := aacSamples(data.buf.Bytes())
	if err != nil {
		return err
	}
	info.HasAudio = true
	info.UnsupportedAudio = false
	info.AudioConfig = []byte{0x11, 0x88} // AAC-LC, 48 kHz, mono.
	info.AudioTimescale = g711AACRate
	info.AudioSampleCount = len(samples)
	info.AudioSamples = samples
	info.AudioData = data.buf.Bytes()
	return nil
}

type limitedAudioBuffer struct{ buf bytes.Buffer }

func (b *limitedAudioBuffer) Write(p []byte) (int, error) {
	if len(p) > maxDerivedAudioBytes-b.buf.Len() {
		return 0, fmt.Errorf("AAC derivative exceeds output limit")
	}
	return b.buf.Write(p)
}

// Native FFmpeg AAC has one priming frame. Drop it so the first retained
// frame represents source time zero, independent of the requested HLS range.
func aacSamples(data []byte) ([]merge.SampleEntry, error) {
	var samples []merge.SampleEntry
	for at := 0; at < len(data); {
		p := data[at:]
		if len(p) < 7 || p[0] != 0xff || p[1]&0xf7 != 0xf1 || p[2]>>6 != 1 ||
			(p[2]>>2)&15 != 3 || (p[2]&1)<<2|p[3]>>6 != 1 || p[6]&3 != 0 {
			return nil, fmt.Errorf("unexpected AAC transport frame")
		}
		size := int(p[3]&3)<<11 | int(p[4])<<3 | int(p[5]>>5)
		if size <= 7 || size > len(p) {
			return nil, fmt.Errorf("truncated AAC transport frame")
		}
		if at != 0 {
			samples = append(samples, merge.SampleEntry{Offset: int64(at + 7), Size: uint32(size - 7), Duration: aacFrameTicks})
		}
		at += size
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("AAC derivative has no media frames")
	}
	return samples, nil
}
