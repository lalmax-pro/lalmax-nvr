// Package snapshot captures bounded JPEG previews from cameras and encoded video.
package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/url"
	"os/exec"
	"strconv"
	"time"
)

const (
	maxPixels      = 16 << 20
	maxImageBytes  = 10 << 20
	maxCaptureTime = 12 * time.Second
)

// Size is a bounding box. A zero dimension is unconstrained. Images are never upscaled.
type Size struct{ Width, Height int }

func (s Size) valid() bool {
	return s.Width >= 0 && s.Height >= 0 && s.Width <= 65535 && s.Height <= 65535
}

// FromImage normalizes HTTP and ONVIF images without starting an external process.
func FromImage(data []byte, size Size) ([]byte, error) {
	if !size.valid() || len(data) > maxImageBytes {
		return nil, errors.New("invalid snapshot size")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png") || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width > maxPixels/cfg.Height {
		return nil, errors.New("invalid snapshot image")
	}
	scale := 1.0
	if size.Width > 0 {
		scale = min(scale, float64(size.Width)/float64(cfg.Width))
	}
	if size.Height > 0 {
		scale = min(scale, float64(size.Height)/float64(cfg.Height))
	}
	if format == "jpeg" && scale == 1 && bytes.HasSuffix(data, []byte{0xff, 0xd9}) {
		return data, nil
	}
	pic, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("cannot decode snapshot")
	}
	if scale < 1 {
		w := max(1, int(math.Round(float64(cfg.Width)*scale)))
		h := max(1, int(math.Round(float64(cfg.Height)*scale)))
		pic = downsample(pic, w, h)
	}
	var out jpegBuffer
	if err := jpeg.Encode(&out, pic, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return out.buf.Bytes(), nil
}

// Average source blocks rather than dropping thin details when reducing a large frame.
func downsample(pic image.Image, w, h int) image.Image {
	src := image.NewRGBA(pic.Bounds())
	draw.Draw(src, src.Bounds(), pic, pic.Bounds().Min, draw.Src)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := y*src.Rect.Dy()/h, (y+1)*src.Rect.Dy()/h
		for x := range w {
			x0, x1 := x*src.Rect.Dx()/w, (x+1)*src.Rect.Dx()/w
			var r, g, b uint32
			for j := y0; j < y1; j++ {
				row := src.Pix[j*src.Stride+x0*4 : j*src.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					r += uint32(row[i])
					g += uint32(row[i+1])
					b += uint32(row[i+2])
				}
			}
			n := uint32((x1 - x0) * (y1 - y0))
			dst.SetRGBA(x, y, color.RGBA{uint8(r / n), uint8(g / n), uint8(b / n), 255})
		}
	}
	return dst
}

type jpegBuffer struct{ buf bytes.Buffer }

func (b *jpegBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > maxImageBytes {
		return 0, errors.New("snapshot exceeds size limit")
	}
	return b.buf.Write(p)
}

// FromKeyframe expects an Annex B access unit with its parameter sets.
func FromKeyframe(ctx context.Context, ffmpeg, codec string, data []byte, size Size) ([]byte, error) {
	if codec == "h265" {
		codec = "hevc"
	}
	if (codec != "h264" && codec != "hevc") || len(data) == 0 || len(data) > 16<<20 {
		return nil, errors.New("invalid snapshot keyframe")
	}
	return capture(ctx, ffmpeg, []string{"-f", codec, "-i", "pipe:0"}, bytes.NewReader(data), size)
}

func FromStream(ctx context.Context, ffmpeg, rawURL string, size Size) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("invalid snapshot stream URL")
	}
	input := []string{"-protocol_whitelist", "tcp,tls,http,https,rtmp,rtmps,rtsp,rtsps,rtp,udp"}
	switch u.Scheme {
	case "rtsp", "rtsps":
		input = append(input, "-rtsp_transport", "tcp")
	case "http", "https", "rtmp", "rtmps":
	default:
		return nil, errors.New("unsupported snapshot stream protocol")
	}
	return capture(ctx, ffmpeg, append(input, "-i", rawURL), nil, size)
}

func capture(ctx context.Context, ffmpeg string, input []string, stdin io.Reader, size Size) ([]byte, error) {
	if !size.valid() {
		return nil, errors.New("invalid snapshot size")
	}
	ctx, cancel := context.WithTimeout(ctx, maxCaptureTime)
	defer cancel()
	args := append([]string{"-nostdin", "-loglevel", "error", "-threads", "1", "-max_pixels", strconv.Itoa(maxPixels)}, input...)
	if size != (Size{}) {
		w, h := "iw", "ih"
		if size.Width > 0 {
			w = fmt.Sprintf("'min(iw,%d)'", size.Width)
		}
		if size.Height > 0 {
			h = fmt.Sprintf("'min(ih,%d)'", size.Height)
		}
		args = append(args, "-vf", "scale="+w+":"+h+":force_original_aspect_ratio=decrease,setsar=1")
	}
	args = append(args, "-an", "-frames:v", "1", "-threads", "1", "-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "pipe:1")
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	var out jpegBuffer
	cmd.Stdin, cmd.Stdout = stdin, &out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("snapshot capture failed")
	}
	data := out.buf.Bytes()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Height <= 0 || cfg.Width <= 0 || cfg.Width > maxPixels/cfg.Height || !bytes.HasSuffix(data, []byte{0xff, 0xd9}) {
		return nil, errors.New("invalid snapshot output")
	}
	return data, nil
}
