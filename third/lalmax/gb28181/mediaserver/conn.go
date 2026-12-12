package mediaserver

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/logic"
	"github.com/q191201771/lalmax/gb28181/mpegps"
	"github.com/q191201771/lalmax/recordaudio"
	"github.com/q191201771/naza/pkg/nazalog"
)

var (
	ErrInvalidPsData = errors.New("invalid mpegps data")
)

type Frame struct {
	buffer  *bytes.Buffer
	pts     uint64
	dts     uint64
	initPts uint64
	initDts uint64
}

type Conn struct {
	conn       net.Conn
	r          io.Reader
	check      bool
	raw        recordaudio.Publisher
	videoClock bool
	demuxer    *mpegps.PsDemuxer
	streamName string
	lalServer  logic.ILalServer
	lalSession logic.ICustomizePubSessionContext
	videoFrame Frame
	audioFrame Frame

	observer IGbObserver

	rtpPts         uint64
	psPtsZeroTimes int64

	psDumpFile *base.DumpFile

	buffer *bytes.Buffer
	key    string

	mediaServer          *GB28181MediaServer
	preferMediaKeyLookup bool
	readTimeout          time.Duration
	one                  sync.Once
	done                 chan struct{}
	lastPacket           atomic.Int64
}

func NewConn(conn net.Conn, observer IGbObserver, lal logic.ILalServer) *Conn {
	c := &Conn{
		conn:      conn,
		r:         conn,
		demuxer:   mpegps.NewPsDemuxer(),
		observer:  observer,
		lalServer: lal,
		buffer:    bytes.NewBuffer(nil),
		done:      make(chan struct{}),
	}

	c.demuxer.OnPrivate96 = func(b []byte, pts uint64) {
		origin := c.videoFrame.initDts
		if !c.videoClock {
			origin = pts
		}
		if c.raw.Send(c.streamName, "gb96", int64(pts)-int64(origin), b) && !c.videoClock {
			c.videoClock = true
			c.videoFrame.initDts = origin
			c.videoFrame.initPts = origin
		}
	}
	c.demuxer.OnFrame = c.OnFrame
	c.demuxer.OnVideoNalu = c.onFrame

	return c
}
func (c *Conn) SetMediaServer(mediaServer *GB28181MediaServer) {
	c.mediaServer = mediaServer
}
func (c *Conn) SetKey(key string) {
	c.key = key
}
func (c *Conn) SetPreferMediaKeyLookup(prefer bool) {
	c.preferMediaKeyLookup = prefer
}
func (c *Conn) SetReadTimeout(timeout time.Duration) {
	c.readTimeout = timeout
}

// A negotiated SSRC is required for session-bound RTP; generic receivers may
// have no expectation. A mismatch must not acquire or refresh publisher ownership.
func matchesExpectedSSRC(expected, actual uint32) bool {
	return expected == 0 || expected == actual
}

func (c *Conn) Serve() (err error) {
	defer func() {
		nazalog.Info("conn close, err:", err)
		c.Close()

		if c.psDumpFile != nil {
			c.psDumpFile.Close()
		}
		if c.lalSession != nil {
			c.lalServer.DelCustomizePubSession(c.lalSession)
		}
		if c.observer != nil && c.streamName != "" {
			c.observer.NotifyClose(c.streamName)
		}
		close(c.done)
	}()

	nazalog.Info("gb28181 conn, remoteaddr:", c.conn.RemoteAddr().String(), " localaddr:", c.conn.LocalAddr().String())

	var expectedSSRC uint32
	var loggedMismatch bool
	var seq psSequence
	for {
		if c.readTimeout > 0 {
			c.conn.SetReadDeadline(time.Now().Add(c.readTimeout))
		}
		pkt := &rtp.Packet{}
		if c.conn.RemoteAddr().Network() == "udp" {
			buf := make([]byte, 1472*4)
			n, err := c.conn.Read(buf)
			if err != nil {
				nazalog.Error("conn read failed, err:", err)
				return err
			}

			err = pkt.Unmarshal(buf[:n])
			if err != nil {
				return err
			}
		} else {
			len := make([]byte, 2)
			_, err := io.ReadFull(c.r, len)
			if err != nil {
				return err
			}

			size := binary.BigEndian.Uint16(len)
			buf := make([]byte, size)
			_, err = io.ReadFull(c.r, buf)
			if err != nil {
				return err
			}

			err = pkt.Unmarshal(buf)
			if err != nil {
				return err
			}
		}

		var mediaInfo *MediaInfo
		if c.observer != nil && (c.preferMediaKeyLookup || !c.check) {
			var ok bool
			if c.preferMediaKeyLookup {
				mediaInfo, ok = c.observer.GetMediaInfoByKey(c.key)
				if !ok {
					nazalog.Error("get mediaInfo :", c.key)
					return fmt.Errorf("get mediaInfo:%s", c.key)
				}
				expectedSSRC = mediaInfo.Ssrc
				if c.check {
					mediaInfo = nil
				}
			} else if pkt.SSRC != 0 {
				mediaInfo, ok = c.observer.CheckSsrc(pkt.SSRC)
				if !ok {
					nazalog.Error("invalid ssrc:", pkt.SSRC)
					return fmt.Errorf("invalid ssrc:%d", pkt.SSRC)
				}
			} else {
				mediaInfo, ok = c.observer.GetMediaInfoByKey(c.key)
				if !ok {
					nazalog.Error("get mediaInfo :", c.key)
					return fmt.Errorf("get mediaInfo:%s", c.key)
				}
			}
		}
		if !matchesExpectedSSRC(expectedSSRC, pkt.SSRC) {
			if !loggedMismatch {
				nazalog.Warnf("GB28181 RTP rejected: SSRC mismatch for receiver %s", c.key)
				loggedMismatch = true
			}
			continue
		}

		if mediaInfo != nil {
			c.streamName = mediaInfo.StreamName
			if c.mediaServer != nil && !c.mediaServer.claimConn(c) {
				// Keep consuming this UDP endpoint without publishing. Closing it
				// would force the virtual UDP listener to Accept again per packet.
				continue
			}
			c.check = true
			if len(mediaInfo.DumpFileName) > 0 {
				c.psDumpFile = base.NewDumpFile()
				if err = c.psDumpFile.OpenToWrite(mediaInfo.DumpFileName); err != nil {
					nazalog.Errorf("gb con dump file:%s", err.Error())
				}
			}
			nazalog.Info("gb28181 ssrc check success, streamName:", c.streamName)
			if c.observer != nil {
				c.observer.OnRtpPacket(c.streamName, c.key)
			}

			session, err := c.lalServer.AddCustomizePubSession(mediaInfo.StreamName)
			if err != nil {
				nazalog.Error("lal server AddCustomizePubSession failed, err:", err)
				return err
			}

			session.WithOption(func(option *base.AvPacketStreamOption) {
				option.VideoFormat = base.AvPacketStreamVideoFormatAnnexb
				option.AudioFormat = base.AvPacketStreamAudioFormatAdtsAac
			})

			c.lalSession = session
		}
		c.lastPacket.Store(time.Now().UnixNano())
		c.rtpPts = uint64(pkt.Header.Timestamp)
		if c.observer != nil && c.streamName != "" {
			c.observer.OnRtpPacket(c.streamName, c.key)
		}
		if c.demuxer != nil {
			if c.psDumpFile != nil {
				c.psDumpFile.WriteWithType(pkt.Payload, base.DumpTypePsRtpData)
			}
			if seq.accept(pkt.SequenceNumber, pkt.Payload, c.demuxer) {
				c.demuxer.Input(pkt.Payload)
			}
		}
	}
}

func (c *Conn) Demuxer(data []byte) error {
	c.buffer.Write(data)

	buf := c.buffer.Bytes()
	if len(buf) < 4 {
		return nil
	}

	if buf[0] != 0x00 && buf[1] != 0x00 && buf[2] != 0x01 && buf[3] != 0xBA {
		return ErrInvalidPsData
	}

	packets := splitPsPackets(buf)
	if len(packets) <= 1 {
		return nil
	}

	for i, packet := range packets {
		if i == len(packets)-1 {
			c.buffer = bytes.NewBuffer(packet)
			return nil
		}

		if c.demuxer != nil {
			c.demuxer.Input(packet)
		}
	}

	return nil
}

func (c *Conn) OnFrame(frame []byte, cid mpegps.PsStreamType, pts uint64, dts uint64) {
	c.onFrame(frame, cid, pts, dts, false)
}

func (c *Conn) onFrame(frame []byte, cid mpegps.PsStreamType, pts uint64, dts uint64, continues bool) {
	if c.lalSession == nil {
		return
	}
	payloadType := getPayloadType(cid)
	if payloadType == base.AvPacketPtUnknown {
		return
	}
	//当ps流解析出pts为0时，计数超过10则用rtp的时间戳
	if pts == 0 {
		if c.psPtsZeroTimes >= 0 {
			c.psPtsZeroTimes++
		}
		if c.psPtsZeroTimes > 10 {
			pts = c.rtpPts
			dts = c.rtpPts
		}
	} else {
		c.psPtsZeroTimes = -1
	}
	if payloadType == base.AvPacketPtAac || payloadType == base.AvPacketPtG711A || payloadType == base.AvPacketPtG711U {
		if c.audioFrame.initDts == 0 {
			c.audioFrame.initDts = dts
		}

		if c.audioFrame.initPts == 0 {
			c.audioFrame.initPts = pts
		}

		var pkt base.AvPacket
		pkt.PayloadType = payloadType
		pkt.Timestamp = int64(dts - c.audioFrame.initDts)
		pkt.Pts = int64(pts - c.audioFrame.initPts)
		pkt.Payload = append(pkt.Payload, frame...)
		c.lalSession.FeedAvPacket(pkt)

	} else {
		if !c.videoClock {
			c.videoClock = true
			c.videoFrame.initPts = pts
			c.videoFrame.initDts = dts
		}

		if dts < c.videoFrame.initDts || pts < c.videoFrame.initPts {
			c.videoFrame.initDts = dts
			c.videoFrame.initPts = pts
		}
		// 塞入lal中
		c.videoFrame.pts = pts - c.videoFrame.initPts
		c.videoFrame.dts = dts - c.videoFrame.initDts
		var pkt base.AvPacket
		pkt.PayloadType = payloadType
		pkt.Timestamp = int64(c.videoFrame.dts)
		pkt.Pts = int64(c.videoFrame.pts)
		pkt.Payload = frame
		pkt.VideoAccessUnitContinues = continues
		c.lalSession.FeedAvPacket(pkt)
	}
}
func (c *Conn) Close() {
	c.one.Do(func() {
		c.conn.Close()
	})
}
func getPayloadType(cid mpegps.PsStreamType) base.AvPacketPt {
	switch cid {
	case mpegps.PsStreamAac:
		return base.AvPacketPtAac
	case mpegps.PsStreamG711A:
		return base.AvPacketPtG711A
	case mpegps.PsStreamG711U:
		return base.AvPacketPtG711U
	case mpegps.PsStreamH264:
		return base.AvPacketPtAvc
	case mpegps.PsStreamH265:
		return base.AvPacketPtHevc
	}

	return base.AvPacketPtUnknown
}

func splitPsPackets(data []byte) [][]byte {
	startCode := []byte{0x00, 0x00, 0x01, 0xBA}
	start := 0
	var packets [][]byte
	for i := 0; i < len(data); i++ {
		if i+len(startCode) <= len(data) && bytes.Equal(data[i:i+len(startCode)], startCode) {
			if i == 0 {
				continue
			}
			packets = append(packets, data[start:i])
			start = i
		}
	}
	packets = append(packets, data[start:])

	return packets
}

// A late packet cannot repair a PS group already handed to the demuxer.
type psSequence struct {
	seen, waiting bool
	last          uint16
}

func (q *psSequence) accept(seq uint16, b []byte, d *mpegps.PsDemuxer) bool {
	if q.seen {
		if seq == q.last || q.last-seq < 128 {
			return false
		}
		if seq != q.last+1 {
			if !q.waiting {
				nazalog.Warnf("GB28181 PS discontinuity: last=%d received=%d; waiting for clean random access", q.last, seq)
			}
			d.Discontinuity()
			q.waiting = true
		}
	}
	q.last = seq
	q.seen = true
	if q.waiting {
		if !bytes.HasPrefix(b, []byte{0, 0, 1, 0xba}) {
			return false
		}
		q.waiting = false
	}
	return true
}
