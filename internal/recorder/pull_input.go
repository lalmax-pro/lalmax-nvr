package recorder

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/rtmp"
)

const maxInput = 16 << 20

var errInput = errors.New("invalid or unsupported recording input")

type emitPacket func(base.RtmpMsg) error

// HTTP and RTMP share packet semantics, not the transport or its lifetime.
// Do not forward playback credentials across redirects or log raw URLs.
func pullInput(ctx context.Context, protocol, endpoint string, emit emitPacket) error {
	if protocol == "rtmp" {
		fail := make(chan error, 1)
		var failed bool
		var mu sync.Mutex
		defer func() { mu.Lock(); failed = true; mu.Unlock() }()
		session := rtmp.NewPullSession(func(o *rtmp.PullSessionOption) {
			o.PullTimeoutMs = 3000
			o.ReadAvTimeoutMs = 6000
		}).WithOnReadRtmpAvMsg(func(m base.RtmpMsg) {
			mu.Lock()
			defer mu.Unlock()
			if !failed {
				if len(m.Payload) > maxInput {
					failed = true
					fail <- errInput
					return
				}
				if err := emit(m.Clone()); err != nil {
					failed = true
					fail <- err
				}
			}
		})
		if err := session.Pull(endpoint); err != nil {
			return errors.New("rtmp connect failed")
		}
		defer session.Dispose()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-fail:
			return err
		case <-session.WaitChan():
			return io.EOF
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errInput
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("http connect failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("http playback unavailable")
	}
	if protocol == "fmp4" {
		return readFragments(resp.Body, emit)
	}
	return readFLV(resp.Body, emit)
}

func packet(kind byte, ms uint32, data []byte) base.RtmpMsg {
	return base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: kind, TimestampAbs: ms, MsgLen: uint32(len(data))}, Payload: data}
}
func readFLV(r io.Reader, emit emitPacket) error {
	var h [13]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	if string(h[:4]) != "FLV\x01" || binary.BigEndian.Uint32(h[5:]) != 9 || binary.BigEndian.Uint32(h[9:]) != 0 {
		return errInput
	}
	for {
		if _, err := io.ReadFull(r, h[:11]); err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint32(h[:]) & 0xffffff)
		if n == 0 {
			return errInput
		}
		buf := make([]byte, n+4)
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		if binary.BigEndian.Uint32(buf[n:]) != uint32(n+11) {
			return errInput
		}
		ms := binary.BigEndian.Uint32(h[4:])
		ms = ms>>8 | ms<<24
		if h[0] == 8 || h[0] == 9 {
			if err := emit(packet(h[0], ms, buf[:n])); err != nil {
				return err
			}
		}
	}
}

// Timestamp before queueing. Slow segment commits and verification must
// not be mistaken for a source outage or shift the first sample's index.
type pullSample struct {
	msg      base.RtmpMsg
	received time.Time
}

// Bound both the number and total size of queued packets. Losing even one
// reference frame invalidates this generation; never skip ahead silently.
func consumeInput(ctx context.Context, protocol, endpoint string, accept func(base.RtmpMsg, time.Time) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var buffered atomic.Int64
	queue := make(chan pullSample, 512)
	result := make(chan error, 1)
	go func() {
		defer close(queue)
		result <- pullInput(ctx, protocol, endpoint, func(msg base.RtmpMsg) error {
			if len(msg.Payload) > maxInput || buffered.Add(int64(len(msg.Payload))) > 2*maxInput {
				return errInput
			}
			select {
			case queue <- pullSample{msg, time.Now()}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			default:
				return errors.New("recording input overflow")
			}
		})
	}()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("recording input stalled")
		case sample, ok := <-queue:
			if !ok {
				return <-result
			}
			msg := sample.msg
			buffered.Add(-int64(len(msg.Payload)))
			if err := accept(msg, sample.received); err != nil {
				return err
			}
			if msg.Header.MsgTypeId == 9 {
				timer.Reset(8 * time.Second)
			}
		}
	}
}
