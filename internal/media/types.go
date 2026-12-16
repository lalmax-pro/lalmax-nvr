package media

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/q191201771/lal/pkg/base"
)

// CustomizePubSession is a handle for feeding frames directly into lal.
type CustomizePubSession interface {
	FeedAvPacket(packet base.AvPacket) error
	FeedRtmpMsg(msg base.RtmpMsg) error
	WithOption(func(*base.AvPacketStreamOption))
	FeedAudioSpecificConfig(asc []byte) error
}

type Engine interface {
	Start(ctx context.Context) error
	Shutdown(ctx context.Context) error
	Ready(ctx context.Context) error

	StartPull(ctx context.Context, req StartPullRequest) (*StreamSession, error)
	StopPull(ctx context.Context, streamID string) error
	StartRTPReceive(ctx context.Context, req StartRTPReceiveRequest) (*StreamSession, error)
	StopRTPReceive(ctx context.Context, sessionID string) error
	KickSession(ctx context.Context, sessionID string) error

	GetStream(ctx context.Context, streamID string) (*StreamInfo, error)
	ListStreams(ctx context.Context) ([]StreamInfo, error)
	BuildPlayURL(ctx context.Context, req PlayURLRequest) (*PlayURL, error)

	// AddCustomizePubSession registers a custom publish session for feeding frames directly into lal.
	AddCustomizePubSession(ctx context.Context, streamName string) (CustomizePubSession, error)
	// DelCustomizePubSession removes a custom publish session.
	DelCustomizePubSession(ctx context.Context, session CustomizePubSession) error

	SubscribeEvents(ctx context.Context, filter EventFilter) (<-chan Event, error)

	// SubscribeRTMPEvents subscribes to RTMP-related stream events.
	// The returned channel emits events for RTMP publish start/stop and stream active/stopped.
	SubscribeRTMPEvents(ctx context.Context) (<-chan RTMPEvent, error)

	// SubscribeSRTEvents subscribes to SRT-related stream events.
	// The returned channel emits events for SRT publish start/stop and stream active/stopped.
	SubscribeSRTEvents(ctx context.Context) (<-chan SRTEvent, error)

	// SubscribeWHIPEvents subscribes to WHIP (customize/WebRTC) publish events.
	SubscribeWHIPEvents(ctx context.Context) (<-chan WHIPEvent, error)

	// SubscribeFrames attaches an in-process consumer to a live stream group.
	// Embedded lalmax delivers cloned AV frames without an RTSP loopback.
	// HTTP-mode engines return ErrFramesNotSupported.
	SubscribeFrames(ctx context.Context, req SubscribeFramesRequest) (FrameSubscription, error)
}

// PlayHandlerProvider is implemented by engines that can serve lalmax HTTP
// play routes (LL-HLS, fMP4, WHEP) in-process without TCP loopback.
type PlayHandlerProvider interface {
	PlayHTTPHandler() http.Handler
}

// Restarter is implemented by engines that support dynamic protocol reconfiguration.
type Restarter interface {
	Restart(ctx context.Context, rtmpPort, srtPort int, rtmpEnabled, srtEnabled bool) error
}

// HLSPuller starts a native HLS playlist pull into a lal custom publish session.
// MVP is embedded-mode only; HTTP-mode engines should return a clear error.
type HLSPuller interface {
	StartHLSPull(ctx context.Context, req StartHLSPullRequest) (*StreamSession, error)
	StopHLSPull(ctx context.Context, streamID string) error
	StopAllHLSPulls()
	PullingStreamIDs() []string
}

// StartHLSPullRequest pulls a standard HLS playlist into a lalmax stream.
type StartHLSPullRequest struct {
	StreamID     string
	PlaylistURL  string
	Headers      map[string]string
	PullTimeout  time.Duration
	PullRetryNum int
	// PlaylistURLProvider creates a fresh playlist/session before each attempt.
	// It is used by finite VOD sources such as Emby when looping is enabled.
	PlaylistURLProvider func(context.Context) (string, map[string]string, error)
	RepeatOnEnd         bool
	// PlaybackDuration bounds finite live-style playlists that do not publish
	// #EXT-X-ENDLIST (Emby transcoding playlists can keep polling after VOD ends).
	PlaybackDuration        time.Duration
	RestrictHeadersToOrigin bool
	OnComplete              func(error)
}

// RTMPEvent represents an RTMP stream event for the ingest handler.
type RTMPEvent struct {
	StreamID    string
	AppName     string
	SessionID   string
	Protocol    string
	Type        string // "pub_start", "pub_stop", "stream_active", "stream_stopped"
	Traceparent string
	Tracestate  string
}

// SRTEvent represents an SRT stream event for the ingest handler.
type SRTEvent struct {
	StreamID    string
	AppName     string
	SessionID   string
	Protocol    string
	Type        string // "pub_start", "pub_stop", "stream_active", "stream_stopped"
	Traceparent string
	Tracestate  string
}

// WHIPEvent represents a WHIP / customize-session ingest event.
type WHIPEvent struct {
	StreamID    string
	AppName     string
	SessionID   string
	Protocol    string
	Type        string
	Traceparent string
	Tracestate  string
}

type StartPullRequest struct {
	StreamID       string
	AppName        string
	SourceURL      string
	Transport      string
	PullTimeout    time.Duration
	RetryForever   bool
	PullRetryNum   int // -1=forever, 0=never, >0=limited. Overrides RetryForever if set.
	AutoStopNoView time.Duration
}

type StartRTPReceiveRequest struct {
	StreamID string
	AppName  string
	SSRC     string
	Protocol string
	Port     int
	Timeout  time.Duration
}

type StreamSession struct {
	SessionID string
	StreamID  string
	AppName   string
	Protocol  string
	Port      int
	StartedAt time.Time
}

type AudioTranscodeStats = base.AudioTranscodeStats

type StreamInfo struct {
	StreamID       string
	AppName        string
	Active         bool
	Publisher      *SessionInfo
	Subscribers    []SessionInfo
	InFPS          float64
	AudioTranscode *AudioTranscodeStats
	AudioCodec     string
	VideoCodec     string
	LastFrameTime  time.Time
}

type SessionInfo struct {
	SessionID         string
	Protocol          string
	Remote            string
	StartedAt         time.Time
	BitrateKbits      int
	ReadBitrateKbits  int
	WriteBitrateKbits int
	ReadBytesSum      uint64
	WroteBytesSum     uint64
}

// IsInternalRecorderSession reports whether a subscriber is the in-process
// NVR recorder (protocol NVR-RECORD / session id nvr-record-*). These must
// not appear on public stream APIs as play viewers.
func IsInternalRecorderSession(protocol, sessionID string) bool {
	p := strings.ToLower(strings.TrimSpace(protocol))
	if p == "nvr-record" || strings.HasPrefix(p, "nvr-record") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(sessionID)), "nvr-record")
}

type PlayURLRequest struct {
	StreamID string
	AppName  string
	Protocol string
	Token    string
	TTL      time.Duration
}

type PlayURL struct {
	URL       string
	Protocol  string
	ExpiresAt time.Time
}

type EventType string

const (
	EventStreamStarted     EventType = "media.stream.started"
	EventStreamActive      EventType = "media.stream.active"
	EventStreamStopped     EventType = "media.stream.stopped"
	EventPublisherStarted  EventType = "media.publisher.started"
	EventPublisherStopped  EventType = "media.publisher.stopped"
	EventSubscriberStarted EventType = "media.subscriber.started"
	EventSubscriberStopped EventType = "media.subscriber.stopped"
	EventRelayPullStarted  EventType = "media.relay_pull.started"
	EventRelayPullStopped  EventType = "media.relay_pull.stopped"
)

type Event struct {
	ID          int64
	Type        EventType
	StreamID    string
	AppName     string
	SessionID   string
	Protocol    string
	Traceparent string
	Tracestate  string
	At          time.Time
	Raw         []byte
}

type EventFilter struct {
	StreamID string
	AppName  string
	Types    []EventType
}
