package media

import (
	"context"
	"errors"
	"time"

	"github.com/q191201771/lal/pkg/audiopipe"
)

// ErrFramesNotSupported is returned when the engine cannot deliver in-process frames
// (for example HTTP-mode lalmax). Recorders should fall back to RTSP loopback.
var ErrFramesNotSupported = errors.New("in-process frame subscription is not supported")

type FrameKind int

const (
	FrameVideo FrameKind = iota
	FrameAudio
)

// MediaFrame is one annex-b NALU (video) or one raw audio access unit from the
// media engine. Video Data includes a 4-byte start code. H.264/H.265 access-unit
// subscribers receive NALUs instead of Data for coded video.
type MediaFrame struct {
	Audio       *audiopipe.Frame // shared conversion for embedded G.711
	ReceivedAt  time.Time        // Captured before either embedded queue.
	GapBefore   bool
	Kind        FrameKind
	Codec       string // h264, h265, aac, g711
	IsKey       bool
	IsSeqHeader bool
	PTS         time.Duration
	DTS         time.Duration // valid when HasDTS, including zero
	HasDTS      bool
	Data        []byte
	NALUs       [][]byte
}

type FrameSubscription interface {
	Frames() <-chan MediaFrame
	Err() <-chan error
	Close() error
}

type SubscribeFramesRequest struct {
	StreamID         string
	AppName          string
	H264AccessUnits  bool // legacy alias
	VideoAccessUnits bool
}

// FrameWaitTimeout is how long SubscribeFrames waits for the lalmax group to appear.
// GB28181 RTP often arrives after the recorder has already started.
const FrameWaitTimeout = 15 * time.Second

func streamAppName(req SubscribeFramesRequest) string {
	if req.AppName != "" {
		return req.AppName
	}
	return "live"
}

var (
	_ Engine              = (*LalmaxHTTP)(nil)
	_ Engine              = (*EmbeddedLalmax)(nil)
	_ PlayHandlerProvider = (*EmbeddedLalmax)(nil)
)

func waitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, FrameWaitTimeout)
}
