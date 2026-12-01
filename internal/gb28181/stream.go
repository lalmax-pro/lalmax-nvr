package gb28181

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo/sip"
)

// Streams represents an active GB28181 media stream.
type Streams struct {
	LocalIdentity, RemoteIdentity sip.Uri
	cleanupMu                     sync.Mutex
	dialogClosed                  atomic.Bool
	stopStage                     atomic.Uint32
	mediaStopped                  atomic.Bool
	// Reuse checks this without waiting on a camera database write.
	configPending atomic.Bool
	// The following dialog fields are protected by cleanupMu.
	cameraSyncs    map[context.Context]context.CancelCauseFunc
	stopDone       chan struct{}
	cleanupExpired bool
	localCSeq      uint32
	byeReplies     [2]byeReply
	stopCancel     context.CancelFunc

	DeviceID   string
	ChannelID  string
	InternalID string
	SSRC       string
	SessionID  string
	CallID     string
	FromTag    string
	ToTag      string
	RemoteURI  string
	InviteCSeq uint32
	Transport  string
	StartedAt  time.Time
}

// streamsManager manages active streams.
type streamsManager struct {
	streams sync.Map // map[string]*Streams (key = "play:deviceID:channelID")
	ssrc    uint32
}

var globalStreams = &streamsManager{}

func (m *streamsManager) getSSRC(domain string) string {
	prefix := "0" + domain[3:8]
	for {
		v := atomic.AddUint32(&m.ssrc, 1) % 9000
		// The sequence may wrap to zero, but an all-zero SSRC is invalid.
		if v != 0 || prefix != "000000" {
			return fmt.Sprintf("%s%04d", prefix, v)
		}
	}
}

func (m *streamsManager) loadStream(key string) (*Streams, bool) {
	v, ok := m.streams.Load(key)
	if !ok {
		return nil, false
	}
	return v.(*Streams), true
}

func (m *streamsManager) storeStream(key string, stream *Streams) {
	m.streams.Store(key, stream)
}

func (m *streamsManager) deleteStream(key string) (*Streams, bool) {
	v, loaded := m.streams.LoadAndDelete(key)
	if !loaded {
		return nil, false
	}
	return v.(*Streams), true
}

// StreamID returns the internal lalmax stream ID for a GB28181 channel.
func StreamID(deviceID, channelID string) string {
	return deviceID + ":" + channelID
}

func playStreamKey(deviceID, channelID string) string {
	return "play:" + deviceID + ":" + channelID
}

func (m *streamsManager) hasTrackedSession(deviceID, channelID string) bool {
	// Keep offline-device removal blocked while receiver cleanup is pending.
	_, ok := m.loadStream(playStreamKey(deviceID, channelID))
	return ok
}

// IsStreamPlaying reports whether a lalmax stream ID has an active GB28181 play session.
func (m *streamsManager) IsStreamPlaying(streamID string) bool {
	found := false
	m.streams.Range(func(_, value any) bool {
		stream := value.(*Streams)
		if stream.isPlaying() && (StreamID(stream.DeviceID, stream.ChannelID) == streamID || stream.InternalID == streamID) {
			found = true
			return false
		}
		return true
	})
	return found
}
