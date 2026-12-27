package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfubridge"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/q191201771/lal/pkg/logic"
	lalmaxserver "github.com/q191201771/lalmax/server"
	"github.com/q191201771/lalmax/sfu"
	"github.com/q191201771/lalmax/sfu/access"
	"github.com/q191201771/lalmax/sfu/bridge"
	"github.com/q191201771/lalmax/sfu/signaling"
	"github.com/q191201771/lalmax/sfu/webrtcbridge"
)

var nvrSFURoom = sfu.Key{Namespace: "nvr", ID: "default"}

func nvrSFUVideoFeedback() []webrtc.RTCPFeedback {
	return []webrtc.RTCPFeedback{{Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
}

func applyNVRSFUBandwidthEstimate(rooms *sfu.Manager, id signaling.Identity, bitrate int) error {
	room, ok := rooms.Get(id.Room)
	if !ok {
		return nil
	}
	err := room.UpdateSubscriberBandwidth(id.Participant.ID, bitrate)
	if errors.Is(err, sfu.ErrParticipantNotFound) {
		return nil
	}
	return err
}

type nvrSFURuntime struct {
	rooms       *sfu.Manager
	roomAdmin   *nvrSFURoomAdmin
	room        *sfu.Room
	registry    *nvrSFUBridgeRouter
	signal      http.Handler
	tickets     *nvrSFUTickets
	policy      *nvrSFUPolicy
	engine      *media.EmbeddedLalmax
	outputs     *nvrSFUOutputs
	idleTimeout time.Duration
}

type nvrSFUPolicy struct {
	history    *meetAttendance
	app        *App
	generation string
	rooms      *sfu.Manager
	invites    *sfuinvite.Store
}

// Only registered SFU outputs use a shared RTP sender-report clock. Other
// internal outputs, including transcodes, must keep their existing timing.
func (a *App) sfuRecordingSourceTime(ctx context.Context, streamID string) (bool, error) {
	if len(streamID) != 52 || !strings.HasPrefix(streamID, "sfu_") {
		return false, nil
	}
	if a.db == nil {
		return false, errors.New("SFU output registry unavailable")
	}
	return a.db.IsSFUBridgeOutput(ctx, streamID)
}

// A single binding is shared by all room registries. Sample the server under
// the lock so concurrent starts cannot restore an already retired binding.
type nvrSFUOutputs struct {
	mu      sync.Mutex
	current func() *lalmaxserver.LalMaxServer
	server  *lalmaxserver.LalMaxServer
	owner   context.Context
	retire  context.CancelFunc
}

func (o *nvrSFUOutputs) bind() (bridge.Publisher, context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	server := o.current()
	if o.owner == nil || o.server != server {
		if o.retire != nil {
			o.retire()
		}
		o.server = server
		o.owner, o.retire = context.WithCancel(context.Background())
	}
	return &nvrSFUPublisher{current: o.current, server: server}, o.owner
}

// The bridge is tied to the media-server instance on which it was created.
// Never register on an unready or replacement server: changing the owner while
// a custom session is alive could remove or feed the wrong Group.
type nvrSFUPublisher struct {
	current func() *lalmaxserver.LalMaxServer
	server  *lalmaxserver.LalMaxServer
}

func (p *nvrSFUPublisher) AddCustomizePubSession(stream string) (logic.ICustomizePubSessionContext, error) {
	if p.server == nil || p.current() != p.server || !p.server.Ready() {
		return nil, errors.New("SFU media server unavailable")
	}
	return p.server.AddCustomizePubSession(stream)
}
func (p *nvrSFUPublisher) DelCustomizePubSession(session logic.ICustomizePubSessionContext) {
	p.server.DelCustomizePubSession(session)
}

func (p *nvrSFUPolicy) check(ctx context.Context, principal string) error {
	switch {
	case strings.HasPrefix(principal, "user:"):
		id, err := strconv.ParseInt(strings.TrimPrefix(principal, "user:"), 10, 64)
		if err != nil || id <= 0 {
			return errors.New("unauthorized")
		}
		user, err := p.app.db.GetUserByID(ctx, id)
		if err != nil || user == nil || !user.Enabled || user.Role != model.RoleSuperAdmin {
			return errors.New("unauthorized")
		}
		return nil
	case strings.HasPrefix(principal, "legacy:"):
		count, err := p.app.db.CountUsers(ctx)
		if err != nil || count != 0 || strings.TrimPrefix(principal, "legacy:") != p.app.cfg.Auth.Username {
			return errors.New("unauthorized")
		}
		return nil
	default:
		return errors.New("unauthorized")
	}
}

const nvrSFUGuestPrefix = "guest:"

// Guest principals never inherit administrative access, even if the applicant
// is an administrator. Re-read both the grant and account on every check.
func (p *nvrSFUPolicy) guest(ctx context.Context, id string, key sfuinvite.Key) (sfuinvite.Grant, error) {
	if p.invites == nil || key.RoomID == nvrSFURoom.ID {
		return sfuinvite.Grant{}, sfuinvite.ErrDenied
	}
	grant, err := p.invites.Check(id)
	if err != nil {
		return sfuinvite.Grant{}, err
	}
	if grant.Key != key || grant.UserID <= 0 || (grant.Role != "viewer" && grant.Role != "member") {
		return sfuinvite.Grant{}, sfuinvite.ErrDenied
	}
	user, err := p.app.db.GetUserByID(ctx, grant.UserID)
	if err != nil || user == nil || !user.Enabled || !user.Role.IsValid() {
		return sfuinvite.Grant{}, sfuinvite.ErrDenied
	}
	return grant, nil
}

func (p *nvrSFUPolicy) checkIdentity(ctx context.Context, id signaling.Identity) error {
	if !strings.HasPrefix(id.Principal, nvrSFUGuestPrefix) {
		return p.check(ctx, id.Principal)
	}
	return p.Authorize(ctx, access.Request{Principal: id.Principal, Room: id.Room, RoomGeneration: id.RoomGeneration, ParticipantID: id.Participant.ID, Operation: access.Join})
}

func (p *nvrSFUPolicy) Authorize(ctx context.Context, r access.Request) error {
	validRoom := r.Room == nvrSFURoom && r.RoomGeneration == p.generation
	if p.rooms != nil {
		room, ok := p.rooms.Get(r.Room)
		validRoom = ok && r.Room.Namespace == nvrSFURoom.Namespace && room.Snapshot().Generation == r.RoomGeneration
	}
	if !validRoom || r.ParticipantID == "" {
		return errors.New("scope denied")
	}
	if id, guest := strings.CutPrefix(r.Principal, nvrSFUGuestPrefix); guest {
		if id != r.ParticipantID || r.Operation == access.ManageBridge {
			return sfuinvite.ErrDenied
		}
		grant, err := p.guest(ctx, id, sfuinvite.Key{RoomID: r.Room.ID, Generation: r.RoomGeneration})
		if err != nil {
			return err
		}
		if grant.Role == "viewer" && (r.Operation == access.Publish || r.Operation == access.Unpublish) {
			return sfuinvite.ErrDenied
		}
		if r.Operation == access.Publish && r.Source == "camera" && grant.CameraBlocked {
			return sfuinvite.ErrDenied
		}
		if r.Operation == access.Publish && r.Source == "microphone" && grant.MicBlocked {
			return sfuinvite.ErrDenied
		}
		if r.Operation == access.Publish && r.Source == "screen" && !grant.CanShare {
			return sfuinvite.ErrDenied
		}
	} else if err := p.check(ctx, r.Principal); err != nil {
		return err
	}
	switch r.Operation {
	case access.Join, access.Unpublish, access.Subscribe, access.Unsubscribe, access.Devices:
		return nil
	case access.Publish:
		if r.Kind == "audio" && (r.Source == "microphone" || r.Source == "screen") && strings.EqualFold(r.Codec, "audio/opus") {
			return nil
		}
		if r.Kind == "video" && (r.Source == "camera" || r.Source == "screen") && strings.EqualFold(r.Codec, "video/h264") {
			return nil
		}
	case access.ManageBridge:
		if len(r.TargetGroup) == 52 && strings.HasPrefix(r.TargetGroup, "sfu_") {
			if _, err := hex.DecodeString(r.TargetGroup[4:]); err == nil {
				return nil
			}
		}
	}
	return errors.New("operation denied")
}

// Only constrained baseline, packetization mode 1 and a 90 kHz clock are
// accepted. This checks negotiation, not bitstream conformance; the H264
// adapter additionally rejects B and unsupported slices while forwarding.
func nvrSFUValidateH264(ctx context.Context, p sfu.Publication) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := p.Negotiated
	if !p.RTPReady || p.Kind != "video" || !strings.EqualFold(c.MimeType, "video/H264") || c.ClockRate != 90000 || c.Channels != 0 {
		return errors.New("source codec is not ready or unsupported")
	}
	params := map[string]string{}
	for _, part := range strings.Split(c.FMTP, ";") {
		pair := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(pair) != 2 {
			return errors.New("invalid fmtp")
		}
		key := strings.ToLower(strings.TrimSpace(pair[0]))
		value := strings.TrimSpace(pair[1])
		if key == "" || value == "" {
			return errors.New("invalid fmtp")
		}
		if _, exists := params[key]; exists {
			return errors.New("duplicate fmtp")
		}
		params[key] = value
	}
	profile, err := hex.DecodeString(params["profile-level-id"])
	if params["packetization-mode"] != "1" || err != nil || len(profile) != 3 || profile[0] != 0x42 || profile[1]&0x40 == 0 {
		return errors.New("unsupported H264 profile")
	}
	return nil
}

func nvrSFUValidateBridge(ctx context.Context, p sfu.Publication) error {
	if p.Kind != "audio" {
		return nvrSFUValidateH264(ctx, p)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c := p.Negotiated
	if !p.RTPReady || !strings.EqualFold(p.Codec, "audio/opus") || !strings.EqualFold(c.MimeType, "audio/opus") || c.ClockRate != 48000 || c.Channels != 2 {
		return errors.New("source codec is not ready or unsupported")
	}
	return nil
}
func nvrSFUOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.User != nil || origin.Host == "" || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return false
	}
	if r.TLS != nil && origin.Scheme != "https" {
		return false
	}
	return (origin.Scheme == "http" || origin.Scheme == "https") && strings.EqualFold(origin.Host, r.Host)
}
func nvrSFUIdentityForUser(user *model.User) (signaling.Identity, error) {
	if user == nil || !user.Enabled || user.Role != model.RoleSuperAdmin || user.ID < 0 {
		return signaling.Identity{}, errors.New("unauthorized")
	}
	principal := ""
	if user.ID > 0 {
		principal = "user:" + strconv.FormatInt(user.ID, 10)
	} else if user.Username != "" {
		principal = "legacy:" + user.Username
	} else {
		return signaling.Identity{}, errors.New("unauthorized")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return signaling.Identity{}, err
	}
	return signaling.Identity{Principal: principal, Room: nvrSFURoom, Participant: sfu.Participant{ID: hex.EncodeToString(id[:]), Name: user.DisplayName}}, nil
}
func nvrSFUNewPeer(servers []webrtc.ICEServer) func(context.Context, signaling.Identity) (*webrtc.PeerConnection, error) {
	return nvrSFUNewPeerObservingBWE(servers, func(signaling.Identity, int) {})
}
func nvrSFUNewPeerObservingBWE(servers []webrtc.ICEServer, onEstimate func(signaling.Identity, int)) func(context.Context, signaling.Identity) (*webrtc.PeerConnection, error) {
	return nvrSFUNewPeerWithPacing(servers, onEstimate, false)
}
func nvrSFUNewPeerWithPacing(servers []webrtc.ICEServer, onEstimate func(signaling.Identity, int), enablePacing bool) func(context.Context, signaling.Identity) (*webrtc.PeerConnection, error) {
	return func(_ context.Context, identity signaling.Identity) (*webrtc.PeerConnection, error) {
		engine := &webrtc.MediaEngine{}
		if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
			return nil, err
		}
		if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f", RTCPFeedback: nvrSFUVideoFeedback()}, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
		if err := webrtc.ConfigureSimulcastExtensionHeaders(engine); err != nil {
			return nil, err
		}
		registry := &interceptor.Registry{}
		if onEstimate != nil {
			registry.Add(&sfuBWEFactory{onEstimate: func(bitrate int) { onEstimate(identity, bitrate) }, pacing: enablePacing})
		}
		if err := nvrSFUConfigureTWCC(engine, registry); err != nil {
			return nil, err
		}
		// NACK may resend one cached header concurrently; isolate it before TWCC mutates it.
		registry.Add(webrtcbridge.CopyRTPHeaderFactory{})
		if err := webrtc.RegisterDefaultInterceptors(engine, registry); err != nil {
			return nil, err
		}
		settings := webrtc.SettingEngine{}
		settings.SetIncludeLoopbackCandidate(true)
		return webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithMediaEngine(engine), webrtc.WithInterceptorRegistry(registry)).NewPeerConnection(webrtc.Configuration{ICEServers: servers})
	}
}

// nvrSFUConfigureTWCC both writes transport sequence numbers on outbound RTP
// and returns arrival feedback for inbound RTP. Pion exposes those as separate
// interceptors even though they share the negotiated TWCC extension.
func nvrSFUConfigureTWCC(engine *webrtc.MediaEngine, registry *interceptor.Registry) error {
	if err := webrtc.ConfigureTWCCSender(engine, registry); err != nil {
		return err
	}
	headerExtension, err := twcc.NewHeaderExtensionInterceptor()
	if err != nil {
		return err
	}
	registry.Add(headerExtension)
	return nil
}

func newNVRSFURuntime(a *App) (*nvrSFURuntime, error) {
	idleTimeout, err := a.cfg.SFU.RoomIdleTimeout()
	if err != nil {
		return nil, err
	}
	embedded, ok := a.mediaEngine.(*media.EmbeddedLalmax)
	if !ok || embedded.Server() == nil {
		return nil, errors.New("SFU requires embedded media engine")
	}
	rooms := sfu.NewManager()
	room, err := rooms.CreateWithLimits(nvrSFURoom, nvrSFURoomLimits)
	if err != nil {
		return nil, err
	}
	if a.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := a.db.RecoverMeetHistory(ctx)
		cancel()
		if err != nil {
			slog.Warn("recover Meet history", "error", err)
		}
	}
	policy := &nvrSFUPolicy{history: &meetAttendance{db: a.db}, app: a, generation: room.Snapshot().Generation, rooms: rooms, invites: sfuinvite.New()}
	roomAdmin := newNVRSFURoomAdmin(rooms, room, policy)
	outputs := &nvrSFUOutputs{current: embedded.Server}
	newRegistry := func(ctx context.Context, target *sfu.Room) (nvrRoomBridge, error) {
		service, err := sfubridge.NewPersistentWithFactory(ctx, target, policy, outputs.bind, a.mediaAuth, nvrSFUValidateBridge, 8, a.db)
		if err != nil {
			return nil, err
		}
		registry, err := sfubridge.NewRegistry(service, func(ctx context.Context, r sfubridge.ManagementRequest) error {
			if r.Principal != r.Owner {
				return errors.New("not owner")
			}
			return policy.check(ctx, r.Principal)
		}, 64)
		if err != nil {
			_ = service.Close(context.Background())
			return nil, err
		}
		return registry, nil
	}
	registry := newNVRSFUBridgeRouter(policy.check)
	registry.history = policy.history
	if a.recPlanner != nil {
		registry.record = func(id string, progress func(bool), stop func()) func() {
			a.meetRecordings.Store(id, true)
			a.recPlanner.SetManualRecording(id, true)
			if a.recSched != nil {
				a.recSched.ReconcileNow()
			}
			done := make(chan struct{})
			go func() {
				ticker := time.NewTicker(250 * time.Millisecond)
				last := time.Now()
				defer ticker.Stop()
				for {
					select {
					case <-done:
						return
					case now := <-ticker.C:
						if ms := a.recTasks.LastH264Write(id); ms > 0 && now.Sub(time.UnixMilli(ms)) < 5*time.Second {
							last = time.UnixMilli(ms)
							progress(true)
						} else if now.Sub(last) >= 30*time.Second {
							slog.Warn("Meet recording stopped after write timeout")
							stop()
							return
						} else if now.Sub(last) >= 5*time.Second {
							progress(false)
						}
					}
				}
			}()
			return func() {
				close(done)
				a.recPlanner.SetManualRecording(id, false)
				a.meetRecordings.Delete(id)
				if a.recSched != nil {
					a.recSched.ReconcileNow()
				}
			}
		}
	}
	defaultRegistry, err := newRegistry(context.Background(), room)
	if err != nil {
		return nil, err
	}
	if err = registry.add(room, defaultRegistry); err != nil {
		_ = defaultRegistry.Close(context.Background())
		return nil, err
	}
	roomAdmin.bridges, roomAdmin.newBridge = registry, newRegistry
	iceServers := make([]webrtc.ICEServer, 0, len(a.cfg.SFU.ICEServers))
	for _, server := range a.cfg.SFU.ICEServers {
		iceServers = append(iceServers, webrtc.ICEServer{URLs: append([]string(nil), server.URLs...), Username: server.Username, Credential: server.Credential, CredentialType: webrtc.ICECredentialTypePassword})
	}
	newPeer := nvrSFUNewPeerWithPacing(iceServers, func(id signaling.Identity, bitrate int) {
		if err := applyNVRSFUBandwidthEstimate(rooms, id, bitrate); err != nil {
			slog.Debug("apply sfu bandwidth estimate", "participant", id.Participant.ID, "error", err)
		}
		if a.cfg.SFU.ObserveBandwidth {
			slog.Debug("sfu bandwidth estimate", "namespace", id.Room.Namespace, "room", id.Room.ID, "participant", id.Participant.ID, "bitrate_bps", bitrate)
		}
	}, a.cfg.SFU.Pacing)
	factory := &signaling.RoomFactory{NewPeer: newPeer, MaxSubscribers: 32, QueueSize: 64, Codec: func(p sfu.Publication) (webrtc.RTPCodecCapability, error) {
		if p.Kind == "audio" && strings.EqualFold(p.Codec, "audio/opus") {
			return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, nil
		}
		if p.Kind == "video" && strings.EqualFold(p.Codec, "video/h264") {
			if err := nvrSFUValidateH264(context.Background(), p); err != nil {
				return webrtc.RTPCodecCapability{}, err
			}
			return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: p.Negotiated.FMTP, RTCPFeedback: nvrSFUVideoFeedback()}, nil
		}
		return webrtc.RTPCodecCapability{}, errors.New("unsupported codec")
	}, OnInboundPeer: func(ctx context.Context, _ signaling.Identity, pc *webrtc.PeerConnection, track *webrtc.TrackRemote, done <-chan error, err error) {
		if err != nil || track.Kind() != webrtc.RTPCodecTypeVideo {
			return
		}
		go func() {
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-done:
					return
				case <-ticker.C:
					if pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(track.SSRC())}}) != nil {
						return
					}
				}
			}
		}()
	}}
	tickets := newNVRSFUTickets(policy)
	tickets.resolveRoom = roomAdmin.resolve
	guarded := newNVRSFUSignaling(policy, tickets, factory.NewNegotiator)
	return &nvrSFURuntime{rooms: rooms, room: room, roomAdmin: roomAdmin, registry: registry, signal: guarded, tickets: tickets, policy: policy, engine: embedded, outputs: outputs, idleTimeout: idleTimeout}, nil
}

// Signaling normally joins the room before upgrading. Validate a retry first
// so an ordinary HTTP request or malformed handshake cannot evict a live guest.
func nvrSFUGuestHandshake(w http.ResponseWriter, r *http.Request) bool {
	_, ok := w.(http.Hijacker)
	key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	return ok && r.Method == http.MethodGet && r.ProtoMajor == 1 && r.ProtoMinor == 1 && r.ContentLength == 0 &&
		websocket.IsWebSocketUpgrade(r) && r.Header.Get("Sec-WebSocket-Version") == "13" && err == nil && len(key) == 16
}

func newNVRSFUSignaling(policy *nvrSFUPolicy, tickets *nvrSFUTickets, negotiate signaling.SessionNegotiatorFactory) http.Handler {
	type guestSession struct {
		cancel context.CancelFunc
		done   chan struct{}
	}
	var guests sync.Map // grant principal -> *guestSession
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !nvrSFUOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query) != 1 || len(query["ticket"]) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		identity, err := tickets.consume(r.Context(), query.Get("ticket"))
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		if strings.HasPrefix(identity.Principal, nvrSFUGuestPrefix) {
			if !nvrSFUGuestHandshake(w, r) || ctx.Err() != nil {
				http.Error(w, "invalid websocket upgrade", http.StatusBadRequest)
				return
			}
			// A lost network connection can leave the old socket open. The old
			// handler owns room membership until ServeHTTP has returned.
			next := &guestSession{cancel: cancel, done: make(chan struct{})}
			if previous, loaded := guests.LoadOrStore(identity.Principal, next); loaded {
				old := previous.(*guestSession)
				old.cancel()
				select {
				case <-old.done:
					if _, lost := guests.LoadOrStore(identity.Principal, next); lost {
						http.Error(w, "another reconnect in progress", http.StatusConflict)
						return
					}
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
					http.Error(w, "previous session closing", http.StatusServiceUnavailable)
					return
				}
			}
			defer func() {
				guests.Delete(identity.Principal)
				close(next.done)
			}()
		}
		key := sfuinvite.Key{RoomID: identity.Room.ID, Generation: identity.RoomGeneration}
		guestID, guest := strings.CutPrefix(identity.Principal, nvrSFUGuestPrefix)
		if guest {
			grant, err := policy.invites.Check(guestID)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			identity.Participant.Role, identity.Participant.CanShare = grant.Role, grant.CanShare
			identity.Participant.CaptureRevision = grant.CaptureRevision
			identity.Participant.Microphone, identity.Participant.Camera = "off", "off"
		} else {
			identity.Participant.Role, identity.Participant.CanShare = "admin", true
			if policy.invites != nil {
				if _, host := policy.invites.Describe(key, identity.Principal); host {
					identity.Participant.Role = "host"
				}
			}
		}
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					checkCtx, done := context.WithTimeout(ctx, 2*time.Second)
					err := policy.checkIdentity(checkCtx, identity)
					done()
					if err != nil {
						cancel()
						return
					}
				}
			}
		}()
		handler := signaling.Handler{
			Rooms: policy.rooms, Policy: policy, CheckOrigin: nvrSFUOrigin,
			Authenticate:         func(*http.Request) (signaling.Identity, error) { return identity, nil },
			NewSessionNegotiator: negotiate,
			CompactSnapshots:     true,
			EnableDevices:        true,
			OnConnect: func(session *access.Session) (detach func(), err error) {
				defer func() {
					if err != nil || policy.history == nil {
						return
					}
					title, _ := policy.invites.Describe(key, identity.Principal)
					leave := policy.history.join(key, title)
					cleanup := detach
					detach = func() {
						if cleanup != nil {
							cleanup()
						}
						leave()
					}
				}()
				if guest {
					return policy.invites.Attach(key, guestID, func(grant sfuinvite.Grant) {
						permissions := sfu.ParticipantAccess{
							CameraRevision: grant.CameraRevision, CameraBlocked: grant.CameraBlocked, CoHost: grant.CoHost, MicRevision: grant.MicRevision, MicBlocked: grant.MicBlocked, HandRaised: grant.HandRaised,
							Role: grant.Role, CanPublish: grant.Role == "member",
							CanShare: grant.CanShare, CaptureRevision: grant.CaptureRevision,
						}
						if grant.ID == "" || session.SetAccess(permissions) != nil {
							cancel()
							_ = session.Close()
						}
					})
				}
				if policy.invites != nil && key.RoomID != nvrSFURoom.ID {
					return policy.invites.AttachAdmin(key, identity.Participant.ID, identity.Principal, identity.Participant.Name, func(host bool) {
						role := "admin"
						if host {
							role = "host"
						}
						if session.SetAccess(sfu.ParticipantAccess{Role: role, CanPublish: true, CanShare: true}) != nil {
							cancel()
						}
					})
				}
				return nil, nil
			},
			Filter: func(ctx context.Context, id signaling.Identity, snapshot sfu.Snapshot) (sfu.Snapshot, error) {
				if err := policy.checkIdentity(ctx, id); err != nil {
					return sfu.Snapshot{}, err
				}
				for i := range snapshot.Participants {
					p := &snapshot.Participants[i]
					p.Self = p.ID == id.Participant.ID
				}
				return snapshot, nil
			},
		}
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Start monitors account revocation and embedded media server replacement.
// Room signaling and WebRTC sessions do not depend on bridge output health.
func (s *nvrSFURuntime) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.registry.PruneFinished(time.Now().Add(-5 * time.Minute))
				s.outputs.bind()
				checkCtx, done := context.WithTimeout(ctx, 3*time.Second)
				_ = s.registry.RevalidateOwners(checkCtx, s.policy.check)
				done()
				if s.idleTimeout > 0 {
					cleanupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
					if err := s.roomAdmin.collectIdle(cleanupCtx, s.idleTimeout); err != nil && ctx.Err() == nil {
						slog.Warn("SFU idle room cleanup incomplete", "error", err)
					}
					cancel()
				}
			}
		}
	}()
}
func (s *nvrSFURuntime) Close(ctx context.Context) error {
	s.tickets.Close()
	err := s.roomAdmin.closeAll()
	bridgeErr := s.registry.Close(ctx)
	if err != nil {
		return errors.Join(fmt.Errorf("close SFU rooms: %w", err), bridgeErr)
	}
	return bridgeErr
}
