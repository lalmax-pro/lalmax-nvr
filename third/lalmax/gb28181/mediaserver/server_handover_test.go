package mediaserver

import (
	"errors"
	"io"

	"github.com/pion/rtp"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/logic"
	"net"
	"testing"
	"time"
)

func TestClaimConnReplacesPriorConnection(t *testing.T) {
	s := &GB28181MediaServer{}
	oldSide, peer := net.Pipe()
	defer peer.Close()
	old := &Conn{conn: oldSide, streamName: "device:channel", done: make(chan struct{})}
	close(old.done) // Simulates completed publisher cleanup.
	s.conns.Store(old.streamName, old)

	newSide, newPeer := net.Pipe()
	defer newSide.Close()
	defer newPeer.Close()
	next := &Conn{conn: newSide, streamName: old.streamName, done: make(chan struct{})}
	if !s.claimConn(next) {
		t.Fatal("TCP successor should be accepted")
	}

	current, ok := s.conns.Load(old.streamName)
	if !ok || current != next {
		t.Fatal("new RTP connection was not installed")
	}
	// An exiting former connection cannot remove its replacement.
	if s.conns.CompareAndDelete(old.streamName, old) {
		t.Fatal("stale RTP connection deleted active mapping")
	}
}

// udpTestConn retains net.Pipe's deterministic close behavior but exposes
// a UDP peer address, as provided by the RTP virtual UDP listener.
type udpTestConn struct{ net.Conn }

func (c udpTestConn) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9000}
}

func TestUDPActiveSourceCannotBePreempted(t *testing.T) {
	s := &GB28181MediaServer{}
	oldSide, peer := net.Pipe()
	defer peer.Close()
	old := &Conn{conn: udpTestConn{oldSide}, streamName: "cam", done: make(chan struct{})}
	old.lastPacket.Store(time.Now().UnixNano())
	s.conns.Store("cam", old)
	nextSide, nextPeer := net.Pipe()
	defer nextSide.Close()
	defer nextPeer.Close()
	next := &Conn{conn: udpTestConn{nextSide}, streamName: "cam", done: make(chan struct{})}
	for i := 0; i < 100; i++ {
		if s.claimConn(next) {
			t.Fatal("active UDP source was preempted")
		}
	}
	value, _ := s.conns.Load("cam")
	if value != old {
		t.Fatal("source ownership changed")
	}
	select {
	case <-old.done:
		t.Fatal("old source closed")
	default:
	}
	_ = oldSide.Close()
}

func TestUDPIdleSourceCanBeReplaced(t *testing.T) {
	s := &GB28181MediaServer{}
	oldSide, peer := net.Pipe()
	defer peer.Close()
	old := &Conn{conn: udpTestConn{oldSide}, streamName: "cam", done: make(chan struct{})}
	old.lastPacket.Store(time.Now().Add(-udpSourceIdleTimeout - time.Second).UnixNano())
	s.conns.Store("cam", old)
	nextSide, nextPeer := net.Pipe()
	defer nextSide.Close()
	defer nextPeer.Close()
	next := &Conn{conn: udpTestConn{nextSide}, streamName: "cam", done: make(chan struct{})}
	go func() {
		<-time.After(10 * time.Millisecond)
		close(old.done) // simulate the exiting Serve defer after Close
	}()
	if !s.claimConn(next) {
		t.Fatal("idle source was not replaced")
	}
	value, _ := s.conns.Load("cam")
	if value != next {
		t.Fatal("replacement was not installed")
	}
}

type sourceTestObserver struct {
	media   MediaInfo
	packets int
}

func (o *sourceTestObserver) GetMediaInfoByKey(string) (*MediaInfo, bool) { return &o.media, true }
func (*sourceTestObserver) CheckSsrc(uint32) (*MediaInfo, bool)           { return nil, false }
func (*sourceTestObserver) NotifyClose(string)                            {}
func (o *sourceTestObserver) OnRtpPacket(string, string)                  { o.packets++ }

type sourceTestConn struct {
	udpTestConn
	packets [][]byte
}

func (c *sourceTestConn) Read(dst []byte) (int, error) {
	if len(c.packets) == 0 {
		return 0, io.EOF
	}
	n := copy(dst, c.packets[0])
	c.packets = c.packets[1:]
	return n, nil
}

type sourceTestPublisher struct {
	logic.ICustomizePubSessionContext
}

func (sourceTestPublisher) WithOption(fn func(*base.AvPacketStreamOption)) {
	fn(&base.AvPacketStreamOption{})
}

type sourceTestLal struct {
	logic.ILalServer
	published []string
}

func (l *sourceTestLal) AddCustomizePubSession(name string) (logic.ICustomizePubSessionContext, error) {
	l.published = append(l.published, name)
	return sourceTestPublisher{}, nil
}

func (*sourceTestLal) DelCustomizePubSession(logic.ICustomizePubSessionContext) {}

func TestSessionSSRCFiltersBeforeAndAfterPublisherClaim(t *testing.T) {
	const expected = 100000002
	observer := &sourceTestObserver{media: MediaInfo{StreamName: "device:channel", Ssrc: expected}}
	server := &GB28181MediaServer{}
	lal := &sourceTestLal{}

	run := func(ssrcs ...uint32) *Conn {
		t.Helper()
		side, peer := net.Pipe()
		defer peer.Close()
		wire := &sourceTestConn{udpTestConn: udpTestConn{side}}
		for i, ssrc := range ssrcs {
			pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SSRC: ssrc, Timestamp: uint32(i + 1)}}
			data, err := pkt.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			wire.packets = append(wire.packets, data)
		}
		conn := NewConn(wire, observer, lal)
		conn.SetKey("udp30001")
		conn.SetMediaServer(server)
		conn.SetPreferMediaKeyLookup(true)
		conn.demuxer = nil
		if err := conn.Serve(); !errors.Is(err, io.EOF) {
			t.Fatalf("unexpected connection result: %v", err)
		}
		return conn
	}

	run(100000003, 0)
	if _, claimed := server.conns.Load(observer.media.StreamName); claimed || len(lal.published) != 0 || observer.packets != 0 {
		t.Fatal("mismatched RTP acquired or refreshed the receiver")
	}
	conn := run(100000003, expected, 100000003)
	if len(lal.published) != 1 || lal.published[0] != observer.media.StreamName || conn.rtpPts != 2 {
		t.Fatalf("matching RTP did not publish exclusively: %v, pts=%d", lal.published, conn.rtpPts)
	}
	if observer.packets != 2 { // owner notification and packet notification for the one accepted packet
		t.Fatalf("unexpected RTP activity callbacks: %d", observer.packets)
	}
}
