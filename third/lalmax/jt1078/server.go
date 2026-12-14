package jt1078

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/logic"
	"github.com/q191201771/lalmax/recordaudio"
	"github.com/q191201771/naza/pkg/nazalog"
)

const (
	defaultListenAddr = ":1078"
	readBufSize       = 4096
	udpReadBufSize    = 64 * 1024
	maxHistoryBytes   = 256 * 1024
	maxFrameBytes     = 4 * 1024 * 1024
	packetChanSize    = 256
	defaultUDPIdle    = 15 * time.Second
)

type customizePubHost interface {
	AddCustomizePubSession(streamName string) (logic.ICustomizePubSessionContext, error)
	DelCustomizePubSession(logic.ICustomizePubSessionContext)
}

type ServerOption func(*Server)

func WithUDP(addr string, idle time.Duration) ServerOption {
	return func(s *Server) {
		s.udpEnabled = true
		s.udpAddr = addr
		if idle > 0 {
			s.udpIdle = idle
		}
	}
}

// WithPhoneLen forces the JT1078 terminal phone width. 6 is 2016, 10 is 2019.
// Zero keeps auto-detect, which is required when 2016 and 2019 devices share one port.
func WithPhoneLen(n int) ServerOption {
	return func(s *Server) {
		if n == simBCDLen || n == simBCDLen2019 {
			s.phoneLen = n
		}
	}
}

// StreamAuthorizer decides whether a {sim}_{channel} name may publish.
// A nil authorizer allows every stream, which is how standalone lalmax behaves.
type StreamAuthorizer interface {
	AllowStream(name string) bool
}

// StreamAuthorizerFunc adapts a function to StreamAuthorizer.
type StreamAuthorizerFunc func(name string) bool

func (f StreamAuthorizerFunc) AllowStream(name string) bool { return f(name) }

// NewAllowlistAuthorizer creates an exact-match stream allowlist. An empty
// list denies every stream.
func NewAllowlistAuthorizer(names []string) StreamAuthorizer {
	allowed := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name != "" {
			allowed[name] = struct{}{}
		}
	}
	return StreamAuthorizerFunc(func(name string) bool {
		_, ok := allowed[name]
		return ok
	})
}

type authorizerList []StreamAuthorizer

// A terminal playback grant takes priority over a generic live allowlist.
func publicationFor(a StreamAuthorizer, name string) string {
	if p, ok := a.(interface{ Publication(string) string }); ok {
		return p.Publication(name)
	}
	if a == nil || a.AllowStream(name) {
		return name
	}
	return ""
}
func publicationGrant(a StreamAuthorizer, name string) (string, int) {
	if v, ok := a.(interface{ PublicationGrant(string) (string, int) }); ok {
		return v.PublicationGrant(name)
	}
	return publicationFor(a, name), 0
}
func (a authorizerList) Publication(name string) string {
	dst, _ := a.PublicationGrant(name)
	return dst
}
func (a authorizerList) PublicationGrant(name string) (string, int) {
	var result string
	var serial int
	for _, v := range a {
		if v == nil {
			continue
		}
		n, id := publicationGrant(v, name)
		if n == "" {
			continue
		}
		if n != name {
			return n, id
		}
		if result == "" || id != 0 {
			result, serial = n, id
		}
	}
	return result, serial
}

// AnyAuthorizer permits a stream when at least one configured authorizer
// permits it. With no authorizers, it denies all streams.
func AnyAuthorizer(authorizers ...StreamAuthorizer) StreamAuthorizer {
	return authorizerList(authorizers)
}
func (authorizers authorizerList) AllowStream(name string) bool {
	for _, authorizer := range authorizers {
		if authorizer != nil && authorizer.AllowStream(name) {
			return true
		}
	}
	return false
}

type Server struct {
	addr       string
	udpAddr    string
	udpEnabled bool
	udpIdle    time.Duration
	phoneLen   int
	host       customizePubHost
	hub        *streamHub

	mu               sync.Mutex
	listener         net.Listener
	udpConn          net.PacketConn
	conns            map[net.Conn]struct{}
	authorizer       StreamAuthorizer
	authorityVersion uint64
	denied           map[string]struct{}
	udpFlows         map[udpFlowKey]*udpFlow
}

func NewServer(addr string, host customizePubHost, opts ...ServerOption) *Server {
	if addr == "" {
		addr = defaultListenAddr
	}
	s := &Server{
		addr:    addr,
		host:    host,
		hub:     newStreamHub(host),
		conns:   make(map[net.Conn]struct{}),
		udpIdle: defaultUDPIdle,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.udpEnabled && s.udpAddr == "" {
		s.udpAddr = s.addr
	}
	return s
}

// SetAuthorizer installs the live/playback allowlist. Nil allows every stream.
func (s *Server) SetAuthorizer(a StreamAuthorizer) {
	s.mu.Lock()
	s.authorityVersion++
	s.authorizer = a
	s.mu.Unlock()
}

func (s *Server) allow(name string) bool { return s.publication(name) != "" }
func (s *Server) publication(name string) string {
	dst, _ := s.destination(name)
	return dst
}

type udpGrant struct {
	version uint64
	serial  int
}

func (s *Server) destination(name string) (string, udpGrant) {
	s.mu.Lock()
	a, version := s.authorizer, s.authorityVersion
	s.mu.Unlock()
	if dst, id := publicationGrant(a, name); dst != "" {
		s.mu.Lock()
		delete(s.denied, name)
		s.mu.Unlock()
		return dst, udpGrant{version, id}
	}
	s.mu.Lock()
	if s.denied == nil {
		s.denied = map[string]struct{}{}
	}
	_, seen := s.denied[name]
	if !seen && len(s.denied) < 1024 {
		s.denied[name] = struct{}{}
	}
	s.mu.Unlock()
	if !seen {
		nazalog.Warnf("jt1078 reject unauthorized stream. stream=%s", name)
	}
	return "", udpGrant{}
}

// Push writes one JT1078 packet to the terminal TCP connection for that stream.
// UDP ingest has no return path.
func (s *Server) Push(pkt Packet) error {
	if pkt.Sim == "" || pkt.LogicChannel == 0 {
		return errors.New("jt1078 downlink needs sim and channel")
	}
	if pkt.PhoneLen == 0 {
		if s.phoneLen == simBCDLen || s.phoneLen == simBCDLen2019 {
			pkt.PhoneLen = s.phoneLen
		} else if n := s.hub.phoneLenOf(pkt.Sim); n != 0 {
			pkt.PhoneLen = n
		}
	}
	return s.hub.writeDownlink(pkt.StreamName(), pkt)
}

func (s *Server) Run(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		nazalog.Errorf("jt1078 tcp listen failed. addr=%s err=%v", s.addr, err)
		return
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()
	defer func() {
		_ = ln.Close()
		s.mu.Lock()
		if s.listener == ln {
			s.listener = nil
		}
		s.mu.Unlock()
	}()

	tcpDone := make(chan struct{})
	defer close(tcpDone)
	go func() {
		select {
		case <-ctx.Done():
			s.Shutdown()
		case <-tcpDone:
		}
	}()

	if s.udpEnabled {
		go s.runUDP(ctx)
	}

	nazalog.Infof("jt1078 tcp listen. addr=%s", ln.Addr().String())
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			nazalog.Warnf("jt1078 accept failed: %v", err)
			continue
		}
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		go func() {
			defer func() {
				s.mu.Lock()
				delete(s.conns, conn)
				s.mu.Unlock()
			}()
			s.handleConn(ctx, conn)
		}()
	}
}

// Addrs reports the bound TCP listener and UDP socket. Either may be nil
// until Run has finished binding that socket.
func (s *Server) Addrs() (tcp, udp net.Addr) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		tcp = s.listener.Addr()
	}
	if s.udpConn != nil {
		udp = s.udpConn.LocalAddr()
	}
	return tcp, udp
}

func (s *Server) Shutdown() {
	s.mu.Lock()
	ln := s.listener
	pc := s.udpConn
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	if pc != nil {
		_ = pc.Close()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
	if s.hub != nil {
		s.hub.closeAll()
	}
}

func (s *Server) runUDP(ctx context.Context) {
	lc := net.ListenConfig{}
	pc, err := lc.ListenPacket(ctx, "udp", s.udpAddr)
	if err != nil {
		nazalog.Errorf("jt1078 udp listen failed. addr=%s err=%v", s.udpAddr, err)
		return
	}
	s.mu.Lock()
	s.udpConn = pc
	s.mu.Unlock()
	udpDone := make(chan struct{})
	defer close(udpDone)
	defer func() {
		_ = pc.Close()
		s.mu.Lock()
		if s.udpConn == pc {
			s.udpConn = nil
		}
		s.mu.Unlock()
	}()

	go func() {
		select {
		case <-ctx.Done():
			_ = pc.Close()
		case <-udpDone:
		}
	}()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.hub.reapUDP(s.udpIdle)
				s.expireUDPFlows(time.Now())
			}
		}
	}()

	nazalog.Infof("jt1078 udp listen. addr=%s idle=%s", pc.LocalAddr().String(), s.udpIdle)
	buf := make([]byte, udpReadBufSize)
	for {
		if ctx.Err() != nil {
			return
		}
		n, peer, err := pc.ReadFrom(buf)
		if n > 0 {
			s.handleDatagramFrom(peer.String(), append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			nazalog.Warnf("jt1078 udp read failed: %v", err)
			continue
		}
	}
}

type packetSource struct {
	tcp  *byte
	peer string
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	source := packetSource{tcp: new(byte)}
	history := make([]byte, 0, readBufSize)
	buf := make([]byte, readBufSize)
	type channelBinding struct {
		name    string
		serial  int
		packets chan Packet
	}
	active := make(map[string]channelBinding)
	blocked := make(map[string]bool)
	var lockedPhone int
	defer func() {
		for _, binding := range active {
			name := binding.name
			s.hub.clearDownlink(name, conn)
			s.hub.releaseTCP(name)
		}
	}()

	for {
		if ctx.Err() != nil {
			return
		}
		n, err := conn.Read(buf)
		if n > 0 {
			history = append(history, buf[:n]...)
			if len(history) > maxHistoryBytes {
				nazalog.Warnf("jt1078 history overflow, dropping conn. remote=%s", conn.RemoteAddr())
				return
			}
			for {
				pkt, remain, decErr := s.readPacket(history, lockedPhone)
				if decErr != nil {
					if errors.Is(decErr, ErrHeaderLengthShort) || errors.Is(decErr, ErrBodyLengthShort) {
						break
					}
					if errors.Is(decErr, ErrUnqualifiedData) {
						idx := findMagic(history[1:])
						if idx < 0 {
							history = history[:0]
							break
						}
						history = history[idx+1:]
						continue
					}
					nazalog.Warnf("jt1078 decode failed: %v", decErr)
					return
				}
				history = remain
				if lockedPhone == 0 && s.phoneLen == 0 && pkt.PhoneLenConfident {
					lockedPhone = pkt.PhoneLen
					s.hub.setPhoneLen(pkt.Sim, pkt.PhoneLen)
				}
				wire := pkt.StreamName()
				if blocked[wire] {
					continue
				}
				name, grant := s.destination(wire)
				binding, ok := active[wire]
				// Pin the channel grant, not the server-wide authorizer version:
				// reconfiguring a sibling must not invalidate this channel.
				if ok && (binding.name != name || binding.serial != grant.serial) {
					blocked[wire] = true
					delete(active, wire)
					s.hub.clearDownlink(binding.name, conn)
					s.hub.releaseTCP(binding.name)
					continue
				}
				if name == "" {
					continue
				}
				if !ok {
					streamCh, acqErr := s.hub.acquire(name, true)
					if acqErr != nil {
						nazalog.Errorf("jt1078 acquire stream failed. stream=%s err=%v", name, acqErr)
						return
					}
					binding = channelBinding{name: name, serial: grant.serial, packets: streamCh}
					active[wire] = binding
					s.hub.bindDownlink(name, conn)
				}
				pkt.server, pkt.grant, pkt.source = s, grant, source
				s.hub.send(name, binding.packets, pkt)
				if len(history) == 0 {
					break
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
					nazalog.Infof("jt1078 conn closed. remote=%s err=%v", conn.RemoteAddr(), err)
				}
			}
			return
		}
	}
}

type udpFlowKey struct{ peer, channel string }
type udpFlow struct {
	publication string
	grant       udpGrant
	last        time.Time
	tracks      [2]struct {
		seen      bool
		seq       uint16
		timestamp uint64
	}
}

func (s *Server) expireUDPFlows(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, f := range s.udpFlows {
		if now.Sub(f.last) >= s.udpIdle {
			delete(s.udpFlows, key)
		}
	}
}

// UDP carries no purpose identifier. Pin a sender/channel to its original
// publication until quiet. A new source port can start immediately.
func (s *Server) acceptUDP(peer, name string, pkt Packet, now time.Time, grant udpGrant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant.version != s.authorityVersion {
		return false
	}
	key := udpFlowKey{peer, pkt.StreamName()}
	f := s.udpFlows[key]
	if f == nil || now.Sub(f.last) >= s.udpIdle {
		if name == "" {
			return false
		}
		if s.udpFlows == nil {
			s.udpFlows = make(map[udpFlowKey]*udpFlow)
		}
		if f == nil && len(s.udpFlows) >= 16384 {
			return false
		}
		f = &udpFlow{publication: name, grant: grant}
		s.udpFlows[key] = f
	}
	f.last = now
	if name != f.publication || grant != f.grant {
		return false
	}
	// Track audio and video separately. Some devices send zero for every
	// atomic packet; accept advancing timestamps from those senders.
	track := &f.tracks[0]
	if pkt.DataType == DataTypeA {
		track = &f.tracks[1]
	}
	if track.seen && int16(pkt.Seq-track.seq) <= 0 && !(pkt.Seq == 0 && track.seq == 0 && pkt.Timestamp > track.timestamp && pkt.SubcontractType == SubcontractTypeAtomic) {
		return false
	}
	track.seen, track.seq, track.timestamp = true, pkt.Seq, pkt.Timestamp
	return true
}

func (s *Server) handleDatagram(data []byte) { s.handleDatagramFrom("", data) }
func (s *Server) handleDatagramFrom(peer string, data []byte) {
	remain := data
	for len(remain) > 0 {
		pkt, next, err := s.readPacket(remain, 0)
		if err != nil {
			if errors.Is(err, ErrUnqualifiedData) && len(remain) > 1 {
				idx := findMagic(remain[1:])
				if idx < 0 {
					return
				}
				remain = remain[idx+1:]
				continue
			}
			return
		}
		if s.phoneLen == 0 {
			if locked := s.hub.phoneLenOf(pkt.Sim); locked != 0 && locked != pkt.PhoneLen {
				if again, next2, err2 := decodeWith(remain, locked); err2 == nil {
					pkt, next = again, next2
				}
			} else if locked == 0 && pkt.PhoneLenConfident {
				s.hub.setPhoneLen(pkt.Sim, pkt.PhoneLen)
			}
		}
		remain = next
		name, grant := s.destination(pkt.StreamName())
		if !s.acceptUDP(peer, name, pkt, time.Now(), grant) {
			continue
		}
		ch, acqErr := s.hub.touchUDP(name)
		if acqErr != nil {
			nazalog.Errorf("jt1078 udp acquire failed. stream=%s err=%v", pkt.StreamName(), acqErr)
			return
		}
		pkt.server, pkt.grant, pkt.source = s, grant, packetSource{peer: peer}
		s.hub.send(name, ch, pkt)
	}
}

func (s *Server) readPacket(data []byte, locked int) (Packet, []byte, error) {
	switch {
	case s.phoneLen == simBCDLen || s.phoneLen == simBCDLen2019:
		return decodeWith(data, s.phoneLen)
	case locked == simBCDLen || locked == simBCDLen2019:
		return decodeWith(data, locked)
	default:
		return decodeAuto(data)
	}
}

func publish(host customizePubHost, session logic.ICustomizePubSessionContext, name string, ch <-chan Packet) {
	defer host.DelCustomizePubSession(session)

	var raw recordaudio.Publisher
	asm := newFrameAssembler()
	var (
		clockStarted bool
		epoch        udpGrant
		startTs      int64
		lastTs       int64
		sawADTS      bool
	)
	for pkt := range ch {
		// Authorizations can change while a slow publisher drains its queue.
		// Check again here, before either assembling fragments or feeding media.
		if pkt.server != nil {
			dst, current := pkt.server.destination(pkt.StreamName())
			if dst != name || current.serial != pkt.grant.serial || pkt.source.tcp == nil && current.version != pkt.grant.version {
				continue
			}
			// Dynamic authorizers supply channel-local serials. Static
			// authorizers share one version across both transports.
			if pkt.grant.serial != 0 {
				pkt.grant.version = 0
			}
			if epoch != pkt.grant {
				epoch = pkt.grant
				if sawADTS {
					session.WithOption(func(o *base.AvPacketStreamOption) { o.AudioFormat = base.AvPacketStreamAudioFormatRawAac })
				}
				asm = newFrameAssembler()
				raw = recordaudio.Publisher{}
				clockStarted, sawADTS = false, false
				startTs, lastTs = 0, 0
			}
		}
		if pkt.DataType == DataTypePenetrate {
			continue
		}
		complete, data := asm.push(pkt)
		if !complete {
			continue
		}
		if pkt.DataType == DataTypeA && pkt.Flag.PT == PTG726 {
			origin := startTs
			if !clockStarted {
				origin = int64(pkt.Timestamp)
			}
			if raw.Send(name, "jt8", int64(pkt.Timestamp)-origin, data) {
				startTs, clockStarted = origin, true
				continue
			}
		}
		if unsupportedPT(pkt.Flag.PT) {
			nazalog.Warnf("jt1078 reject unsupported pt. stream=%s pt=%s", name, pkt.Flag.PT)
			continue
		}
		pt, ok := avPacketPt(pkt.Flag.PT)
		if !ok || !ptMatchesData(pt, pkt.DataType) {
			nazalog.Warnf("jt1078 reject payload. stream=%s pt=%s data=%s", name, pkt.Flag.PT, pkt.DataType)
			continue
		}
		if pt == base.AvPacketPtAvc || pt == base.AvPacketPtHevc {
			data = ensureAnnexB(data)
		}
		if pt == base.AvPacketPtG711A || pt == base.AvPacketPtG711U {
			data = rawG711(data)
		}
		if pt == base.AvPacketPtAac && !sawADTS && isADTS(data) {
			sawADTS = true
			session.WithOption(func(option *base.AvPacketStreamOption) {
				option.AudioFormat = base.AvPacketStreamAudioFormatAdtsAac
			})
		}
		if !clockStarted {
			startTs, clockStarted = int64(pkt.Timestamp), true
		}
		ts := int64(pkt.Timestamp) - startTs
		if ts < 0 {
			ts = lastTs
		} else {
			lastTs = ts
		}
		if err := session.FeedAvPacket(base.AvPacket{
			PayloadType: pt,
			Timestamp:   ts,
			Pts:         ts,
			Payload:     data,
		}); err != nil {
			nazalog.Warnf("jt1078 FeedAvPacket failed. stream=%s err=%v", name, err)
		}
	}
}

type framePart struct {
	source    packetSource
	pt        PTType
	timestamp uint64
	buf       []byte
	next      uint16
}

type frameAssembler struct {
	cur map[DataType]*framePart
}

func newFrameAssembler() *frameAssembler {
	return &frameAssembler{cur: make(map[DataType]*framePart)}
}

// push joins JT1078 subcontracts. A sequence gap discards the partial frame
// instead of concatenating bytes from the next packet.
func (a *frameAssembler) push(pkt Packet) (bool, []byte) {
	switch pkt.SubcontractType {
	case SubcontractTypeAtomic:
		delete(a.cur, pkt.DataType)
		return true, append([]byte(nil), pkt.Body...)
	case SubcontractTypeFirst:
		a.cur[pkt.DataType] = &framePart{
			source: pkt.source, pt: pkt.Flag.PT, timestamp: pkt.Timestamp,
			buf:  append([]byte(nil), pkt.Body...),
			next: pkt.Seq + 1,
		}
		return false, nil
	case SubcontractTypeMiddle, SubcontractTypeLast:
		part := a.cur[pkt.DataType]
		if part == nil || part.source != pkt.source || part.pt != pkt.Flag.PT || part.timestamp != pkt.Timestamp || pkt.Seq != part.next || len(part.buf)+len(pkt.Body) > maxFrameBytes {
			delete(a.cur, pkt.DataType)
			return false, nil
		}
		part.buf = append(part.buf, pkt.Body...)
		part.next++
		if pkt.SubcontractType == SubcontractTypeMiddle {
			return false, nil
		}
		out := part.buf
		delete(a.cur, pkt.DataType)
		return true, out
	default:
		nazalog.Warnf("jt1078 unknown subcontract type: %d", pkt.SubcontractType)
		return false, nil
	}
}

func ptMatchesData(pt base.AvPacketPt, data DataType) bool {
	switch pt {
	case base.AvPacketPtAvc, base.AvPacketPtHevc:
		return data.IsVideo()
	case base.AvPacketPtG711A, base.AvPacketPtG711U, base.AvPacketPtAac:
		return data == DataTypeA
	default:
		return false
	}
}

func ensureAnnexB(data []byte) []byte {
	if hasAnnexBStart(data) {
		return data
	}
	out := make([]byte, 4+len(data))
	out[3] = 1
	copy(out[4:], data)
	return out
}

func hasAnnexBStart(data []byte) bool {
	if len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1 {
		return true
	}
	return len(data) >= 3 && data[0] == 0 && data[1] == 0 && data[2] == 1
}

// Some terminals (including WuSim) prepend the HiSilicon audio envelope
// 00 01 <payload length in 16-bit words> 00. LAL expects bare G.711 samples.
// Require the whole signature and exact length; leave ordinary payloads alone.
func rawG711(data []byte) []byte {
	if len(data) > 4 && data[0] == 0 && data[1] == 1 && data[3] == 0 && int(data[2])*2 == len(data)-4 {
		return data[4:]
	}
	return data
}

func isADTS(data []byte) bool {
	return len(data) >= 7 && data[0] == 0xFF && data[1]&0xF0 == 0xF0
}

// unsupportedPT is a payload type we can parse but will not feed into lal.
func unsupportedPT(pt PTType) bool {
	switch pt {
	case PTG726, PTMP3:
		return true
	default:
		return false
	}
}

func avPacketPt(pt PTType) (base.AvPacketPt, bool) {
	switch pt {
	case PTG711A:
		return base.AvPacketPtG711A, true
	case PTG711U:
		return base.AvPacketPtG711U, true
	case PTAAC:
		return base.AvPacketPtAac, true
	case PTH264:
		return base.AvPacketPtAvc, true
	case PTH265:
		return base.AvPacketPtHevc, true
	default:
		return base.AvPacketPtUnknown, false
	}
}
