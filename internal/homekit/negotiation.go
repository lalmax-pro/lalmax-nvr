package homekit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/rtp"
	"github.com/brutella/hap/service"
	"github.com/brutella/hap/tlv8"
	"github.com/lalmax-pro/lalmax-nvr/third/hap"
)

// StreamFunc sends media on the negotiated socket until cancellation or failure.
// The slot owns the socket and closes it to interrupt pending I/O on stop.
type StreamFunc func(ctx context.Context, owner string, conn *net.UDPConn, offer rtp.SetupEndpoints, answer rtp.SetupEndpointsResponse, selected rtp.StreamConfiguration) error

const setupTimeout = 15 * time.Second

type streamSlot struct {
	ctx     context.Context
	run     StreamFunc
	status  *characteristic.StreamingStatus
	mu      sync.Mutex
	current *streamSession
	senders sync.WaitGroup
}

type streamPhase uint8

const (
	streamPending streamPhase = iota
	streamRunning
	streamSuspended
)

type streamPhaseKey struct{}

type streamSession struct {
	phase    streamPhase
	changes  chan streamPhase
	owner    string
	conn     *net.UDPConn
	offer    rtp.SetupEndpoints
	answer   rtp.SetupEndpointsResponse
	response string
	selected string
	timer    *time.Timer
	cancel   context.CancelFunc // nil between SetupEndpoints and Start
}

type cameraStreams struct {
	slots []*streamSlot
	stop  func()
}

func configureStreams(ctx context.Context, cam *accessory.Camera, run StreamFunc) *cameraStreams {
	ctx, cancel := context.WithCancel(ctx)
	cam.AddS(cam.StreamManagement2.S)
	var slots []*streamSlot
	for _, svc := range []*service.CameraRTPStreamManagement{cam.StreamManagement1, cam.StreamManagement2} {
		s := &streamSlot{ctx: ctx, run: run, status: svc.StreamingStatus}
		s.configure(svc)
		slots = append(slots, s)
	}
	closeStreams := sync.OnceFunc(func() {
		cancel()
		for _, s := range slots {
			s.mu.Lock()
			s.release()
			s.mu.Unlock()
		}
		for _, s := range slots {
			s.senders.Wait()
		}
	})
	context.AfterFunc(ctx, closeStreams)
	return &cameraStreams{slots: slots, stop: closeStreams}
}

func (streams *cameraStreams) disconnect(addr string) {
	for _, s := range streams.slots {
		s.mu.Lock()
		if s.current != nil && s.current.owner == addr {
			s.release()
		}
		s.mu.Unlock()
	}
}

func (streams *cameraStreams) active() int {
	n := 0
	for _, s := range streams.slots {
		s.mu.Lock()
		if s.current != nil && s.current.phase == streamRunning {
			n++
		}
		s.mu.Unlock()
	}
	return n
}

func (s *streamSlot) configure(svc *service.CameraRTPStreamManagement) {
	opus := rtp.NewOpusAudioCodecConfiguration()
	opus.Parameters.Samplerate = rtp.AudioCodecSampleRate16Khz
	audio, _ := tlv8.Marshal(rtp.AudioStreamConfiguration{Codecs: []rtp.AudioCodecConfiguration{opus}})
	video, _ := tlv8.Marshal(rtp.DefaultVideoStreamConfiguration())
	crypto, _ := tlv8.Marshal(rtp.NewConfiguration(rtp.CryptoSuite_AES_CM_128_HMAC_SHA1_80))
	svc.SupportedVideoStreamConfiguration.SetValue(video)
	svc.SupportedAudioStreamConfiguration.SetValue(audio)
	svc.SupportedRTPConfiguration.SetValue(crypto)
	s.status.SetValue([]byte{1, 1, rtp.StreamingStatusAvailable})

	svc.SetupEndpoints.SetValueRequestFunc = s.setup
	svc.SelectedRTPStreamConfiguration.SetValueRequestFunc = s.selectStream
	for _, c := range []*characteristic.Bytes{svc.SetupEndpoints.Bytes, svc.SelectedRTPStreamConfiguration.Bytes} {
		// HAP caches the inbound value and skips equal writes. Keep key material
		// out of that cache and scope reads to the originating control connection.
		c.OnCValueUpdate(func(_ *characteristic.C, _, _ any, req *http.Request) {
			if req != nil {
				c.SetValue(nil)
			}
		})
		c.ValueRequestFunc = func(req *http.Request) (any, int) {
			s.mu.Lock()
			defer s.mu.Unlock()
			p := s.current
			if req == nil || p == nil || p.owner != req.RemoteAddr || s.ctx.Err() != nil {
				return "", 0
			}
			if c == svc.SetupEndpoints.Bytes {
				return p.response, 0
			}
			return p.selected, 0
		}
	}
}

func (s *streamSlot) setup(v any, req *http.Request) (any, int) {
	var offer rtp.SetupEndpoints
	raw := requestTLV(v)
	if req == nil || !validOffer(raw) || tlv8.Unmarshal(raw, &offer) != nil ||
		!validSuite(offer.Video) || !validSuite(offer.Audio) {
		return nil, hap.JsonStatusInvalidValueInRequest
	}
	local, _ := req.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !validEndpoints(req.RemoteAddr, local, offer.ControllerAddr) {
		return nil, hap.JsonStatusInvalidValueInRequest
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, hap.JsonStatusServiceCommunicationFailure
	}
	if p := s.current; p != nil {
		if p.owner == req.RemoteAddr && bytes.Equal(p.offer.SessionId, offer.SessionId) {
			return p.response, 0
		}
		return nil, hap.JsonStatusResourceBusy
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: local.IP, Zone: local.Zone})
	if err != nil {
		return nil, hap.JsonStatusServiceCommunicationFailure
	}
	port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	answer := rtp.SetupEndpointsResponse{
		SessionId:     offer.SessionId,
		AccessoryAddr: rtp.Addr{IPVersion: offer.ControllerAddr.IPVersion, IPAddr: local.IP.String(), VideoRtpPort: port, AudioRtpPort: port},
		Video:         newSuite(),
		Audio:         newSuite(),
		SsrcVideo:     newSSRC(),
		SsrcAudio:     newSSRC(),
	}
	for answer.SsrcVideo == answer.SsrcAudio {
		answer.SsrcAudio = newSSRC()
	}
	data, err := tlv8.Marshal(answer)
	if err != nil {
		conn.Close()
		return nil, hap.JsonStatusServiceCommunicationFailure
	}
	p := &streamSession{owner: req.RemoteAddr, conn: conn, offer: offer, answer: answer, response: base64.StdEncoding.EncodeToString(data)}
	s.current = p
	s.status.SetValue([]byte{1, 1, rtp.StreamingStatusBusy})
	s.expire(p, setupTimeout)
	return p.response, 0
}

// Called under the slot lock. A stopped timer can already be waiting on
// that lock, so it must still own the session's current deadline to expire it.
func (s *streamSlot) expire(p *streamSession, after time.Duration) {
	var timer *time.Timer
	timer = time.AfterFunc(after, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.current == p && p.timer == timer {
			s.release()
		}
	})
	p.timer = timer
}

func (p *streamSession) clearDeadline() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
}

// Only the latest requested phase matters. Each resume resynchronizes
// on an IDR even if the sender never observed a very short suspension.
func (p *streamSession) changePhase(next streamPhase) {
	p.phase = next
	select {
	case <-p.changes:
	default:
	}
	p.changes <- next
}

func validEndpoints(remote string, local *net.TCPAddr, addr rtp.Addr) bool {
	peer, err := netip.ParseAddrPort(remote)
	if err != nil || local == nil || local.IP.IsUnspecified() || addr.AudioRtpPort == 0 || addr.VideoRtpPort == 0 {
		return false
	}
	ip, err := netip.ParseAddr(addr.IPAddr)
	if err != nil || ip != peer.Addr().Unmap().WithZone("") || !(ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast() || ip.IsLoopback()) {
		return false
	}
	if ip.Is4() {
		return addr.IPVersion == rtp.IPAddrVersionv4 && local.IP.To4() != nil
	}
	return addr.IPVersion == rtp.IPAddrVersionv6 && local.IP.To4() == nil && local.IP.To16() != nil
}

func validSuite(c rtp.CryptoSuite) bool {
	return c.Type == rtp.CryptoSuite_AES_CM_128_HMAC_SHA1_80 && len(c.MasterKey) == 16 && len(c.MasterSalt) == 14
}

func newSuite() rtp.CryptoSuite {
	c := rtp.CryptoSuite{Type: rtp.CryptoSuite_AES_CM_128_HMAC_SHA1_80, MasterKey: make([]byte, 16), MasterSalt: make([]byte, 14)}
	rand.Read(c.MasterKey)
	rand.Read(c.MasterSalt)
	return c
}

func newSSRC() int32 {
	var b [4]byte
	rand.Read(b[:])
	return int32(binary.LittleEndian.Uint32(b[:])&0x7fffffff) | 1
}

func (s *streamSlot) selectStream(v any, req *http.Request) (any, int) {
	var selected rtp.StreamConfiguration
	raw := requestTLV(v)
	if req == nil || !decodeSelection(raw, &selected) {
		return nil, hap.JsonStatusInvalidValueInRequest
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.current
	if s.ctx.Err() != nil || p == nil || p.owner != req.RemoteAddr || !bytes.Equal(p.offer.SessionId, selected.Command.Identifier) {
		return nil, hap.JsonStatusInvalidValueInRequest
	}
	switch selected.Command.Type {
	case rtp.SessionControlCommandTypeEnd:
		s.release()
	case rtp.SessionControlCommandTypeStart:
		if p.phase != streamPending || s.run == nil {
			return nil, hap.JsonStatusResourceBusy
		}
		p.clearDeadline()
		p.phase = streamRunning
		p.changes = make(chan streamPhase, 1)
		ctx := context.WithValue(s.ctx, streamPhaseKey{}, p.changes)
		ctx, cancel := context.WithCancel(ctx)
		p.cancel = cancel
		p.selected = v.(string)
		s.senders.Go(func() {
			_ = s.run(ctx, p.owner, p.conn, p.offer, p.answer, selected)
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.current == p {
				s.release()
			}
		})
	case rtp.SessionControlCommandTypeSuspend:
		if p.phase != streamRunning {
			return nil, hap.JsonStatusInvalidValueInRequest
		}
		p.changePhase(streamSuspended)
		s.expire(p, receiverIdle)
	case rtp.SessionControlCommandTypeResume:
		if p.phase != streamSuspended {
			return nil, hap.JsonStatusInvalidValueInRequest
		}
		p.clearDeadline()
		p.changePhase(streamRunning)
	case rtp.SessionControlCommandTypeReconfigure:
		// The source is forwarded as-is. Keep the original RTP transport.
		if p.phase == streamPending {
			return nil, hap.JsonStatusInvalidValueInRequest
		}
	default:
		return nil, hap.JsonStatusInvalidValueInRequest
	}
	return nil, 0
}

// release is called with the slot locked. A late sender or timer must never
// close a newer session that has reused this slot.
func (s *streamSlot) release() {
	if p := s.current; p != nil {
		p.clearDeadline()
		if p.cancel != nil {
			p.cancel()
		}
		p.conn.Close()
		s.current = nil
	}
	state := rtp.StreamingStatusAvailable
	if s.ctx.Err() != nil {
		state = rtp.StreamingStatusUnavailable
	}
	s.status.SetValue([]byte{1, 1, state})
}

func requestTLV(v any) []byte {
	str, _ := v.(string)
	if len(str) > 4096 {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(str)
	if err != nil {
		return nil
	}
	return b
}

// Each incoming block has one value per tag. Check framing before
// handing RTCP interval fields to tlv8, whose float decoder assumes four bytes.
func fields(b []byte) map[byte][]byte {
	m := make(map[byte][]byte)
	for len(b) > 0 {
		if len(b) < 2 || int(b[1])+2 > len(b) {
			return nil
		}
		tag, n := b[0], int(b[1])+2
		if tag != 0 {
			if m[tag] != nil || n == 2 {
				return nil
			}
			m[tag] = b[2:n]
		}
		b = b[n:]
	}
	return m
}

func validOffer(raw []byte) bool {
	m := fields(raw)
	addr := fields(m[3])
	if len(m[1]) != 16 || len(addr[1]) != 1 || len(addr[3]) != 2 || len(addr[4]) != 2 {
		return false
	}
	return len(fields(m[4])[1]) == 1 && len(fields(m[5])[1]) == 1
}

func decodeSelection(raw []byte, selected *rtp.StreamConfiguration) bool {
	m := fields(raw)
	control := fields(m[1])
	if len(control[1]) != 16 || len(control[2]) != 1 {
		return false
	}
	video, audio := fields(m[2]), fields(m[3])
	if m[2] != nil && video == nil || m[3] != nil && audio == nil {
		return false
	}
	vr, ar := fields(video[4]), fields(audio[3])
	for _, params := range []map[byte][]byte{vr, ar} {
		if params == nil || params[4] != nil && len(params[4]) != 4 {
			return false
		}
	}
	if tlv8.Unmarshal(raw, selected) != nil {
		return false
	}
	if selected.Command.Type != rtp.SessionControlCommandTypeStart {
		return true
	}
	// Controllers use tag 5 for the video MTU and 6 for audio comfort
	// noise. The library assigns the tags in reverse.
	if mtu := vr[5]; len(mtu) == 2 {
		selected.Video.RTP.MTU = binary.LittleEndian.Uint16(mtu)
		selected.Video.RTP.ComfortNoisePayloadType = 0
	}
	if cn := ar[6]; len(cn) == 1 {
		selected.Audio.RTP.ComfortNoisePayloadType = cn[0]
		selected.Audio.RTP.MTU = 0
	}
	validPT := func(b []byte, pt byte) bool { return len(b) == 1 && b[0] == pt && pt >= 96 && pt <= 127 }
	return bytes.Equal(video[1], []byte{rtp.VideoCodecType_H264}) && validPT(vr[1], selected.Video.RTP.PayloadType) &&
		(m[3] == nil || bytes.Equal(audio[1], []byte{rtp.AudioCodecType_Opus}) && validPT(ar[1], selected.Audio.RTP.PayloadType))
}
