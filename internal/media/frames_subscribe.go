package media

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/q191201771/lal/pkg/base"
	maxlogic "github.com/q191201771/lalmax/logic"
)

type ingressMessage struct {
	base.RtmpMsg
	received time.Time
	gap      bool
}
type embeddedFrameSub struct {
	lost   bool
	id     string
	group  *maxlogic.Group
	raw    chan ingressMessage
	frames chan MediaFrame
	errc   chan error
	mu     sync.Mutex
	closed atomic.Bool
	once   sync.Once
}

func (s *embeddedFrameSub) Frames() <-chan MediaFrame { return s.frames }
func (s *embeddedFrameSub) Err() <-chan error         { return s.errc }

func (s *embeddedFrameSub) Close() error {
	s.finish(nil)
	if s.group != nil {
		s.group.RemoveSubscriber(s.id)
	}
	return nil
}

func (s *embeddedFrameSub) OnMsg(msg base.RtmpMsg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() {
		return
	}
	cloned := msg.Clone()
	select {
	case s.raw <- ingressMessage{cloned, time.Now(), s.lost}:
		s.lost = false
	default:
		s.lost = true // Mark the next accepted message, not an older queued IDR.
	}
}

// ErrStreamStopped signals publisher EOF. The converter still drains accepted
// messages and closes Frames after delivering the final audio/video packets.
var ErrStreamStopped = errors.New("media stream stopped")

func (s *embeddedFrameSub) OnStop() {
	s.finish(ErrStreamStopped)
}

func (s *embeddedFrameSub) finish(err error) {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed.Store(true)
		close(s.raw)
		s.mu.Unlock()
		if err != nil {
			select {
			case s.errc <- err:
			default:
			}
		}
	})
}

func (s *embeddedFrameSub) convertLoop(accessUnits bool) {
	defer close(s.frames)
	lost := false
	var last time.Duration
	var clockSet bool
	for msg := range s.raw {
		lost = lost || msg.gap
		for _, frame := range rtmpMsgToFramesMode(msg.RtmpMsg, accessUnits) {
			frame.ReceivedAt, frame.GapBefore = msg.received, lost
			// Extend RTMP's 32-bit millisecond clock before passing DTS and
			// signed composition offsets to the writer, including audio near wrap.
			if accessUnits && !frame.IsSeqHeader {
				const wrap = (1 << 32) * time.Millisecond
				stamp := frame.PTS
				if frame.HasDTS {
					stamp = frame.DTS
				}
				extended := stamp
				if clockSet {
					extended += last / wrap * wrap
					if extended-last > wrap/2 {
						extended -= wrap
					} else if last-extended > wrap/2 {
						extended += wrap
					}
				}
				frame.PTS += extended - stamp
				if frame.HasDTS {
					frame.DTS = extended
				}
				if !clockSet || frame.HasDTS {
					last = extended
					clockSet = true
				}
			}
			select {
			case s.frames <- frame:
				lost = false
			default:
				lost = true
			}
		}
	}
}

func (e *EmbeddedLalmax) SubscribeFrames(ctx context.Context, req SubscribeFramesRequest) (FrameSubscription, error) {
	if req.StreamID == "" {
		return nil, fmt.Errorf("stream ID is required")
	}
	waitCtx, cancel := waitContext(ctx)
	defer cancel()

	group, err := waitLalmaxGroup(waitCtx, req.StreamID, streamAppName(req))
	if err != nil {
		return nil, err
	}

	return subscribeGroup(group, req, "NVR-RECORD")
}

// SubscribeHomeKit must never use the recorder's legacy cross-app fallback.
func (e *EmbeddedLalmax) SubscribeHomeKit(ctx context.Context, app, streamID string) (FrameSubscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := maxlogic.NewStreamKey(app, streamID)
	ok, group := maxlogic.GetGroupManagerInstance().GetGroup(key)
	if !ok || group.Key() != key {
		return nil, ErrStreamStopped
	}
	return subscribeGroup(group, SubscribeFramesRequest{AppName: app, StreamID: streamID, VideoAccessUnits: true}, "HOMEKIT")
}

func subscribeGroup(group *maxlogic.Group, req SubscribeFramesRequest, protocol string) (FrameSubscription, error) {
	id := fmt.Sprintf("%s-%s-%d", strings.ToLower(protocol), req.StreamID, time.Now().UnixNano())
	sub := &embeddedFrameSub{
		id:     id,
		group:  group,
		raw:    make(chan ingressMessage, 64),
		frames: make(chan MediaFrame, 256),
		errc:   make(chan error, 1),
	}
	go sub.convertLoop(req.VideoAccessUnits || req.H264AccessUnits)
	group.AddSubscriber(maxlogic.SubscriberInfo{
		SubscriberID: id,
		Protocol:     protocol,
		RemoteAddr:   "in-process",
	}, sub)
	return sub, nil
}

func (e *LalmaxHTTP) SubscribeFrames(_ context.Context, _ SubscribeFramesRequest) (FrameSubscription, error) {
	return nil, ErrFramesNotSupported
}

func waitLalmaxGroup(ctx context.Context, streamID, appName string) (*maxlogic.Group, error) {
	mgr := maxlogic.GetGroupManagerInstance()
	keys := []maxlogic.StreamKey{
		maxlogic.NewStreamKey(appName, streamID),
		maxlogic.StreamKeyFromStreamName(streamID),
	}
	if appName != "live" {
		keys = append(keys, maxlogic.NewStreamKey("live", streamID))
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, key := range keys {
			if ok, g := mgr.GetGroup(key); ok && g != nil {
				return g, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for stream %s: %w", streamID, ctx.Err())
		case <-ticker.C:
		}
	}
}
