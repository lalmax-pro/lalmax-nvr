package homekit

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/brutella/hap/rtp"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/pion/rtcp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/srtp/v3"
)

const (
	videoStall   = 15 * time.Second
	receiverIdle = 30 * time.Second
	// A fixed RTP header and AES_CM_128_HMAC_SHA1_80 authentication tag.
	packetOverhead = 12 + 10
	maxVideoMTU    = 1378
)

type mediaTrack struct {
	peer       *net.UDPAddr
	send, recv *srtp.Context
	seq        pionrtp.Sequencer
	pt         uint8
	interval   time.Duration
	nextReport time.Time
	report     rtcp.SenderReport
	buf        []byte
}

func newMediaTrack(addr net.UDPAddr, outgoing, incoming rtp.CryptoSuite, ssrc int32, params rtp.RTPParams) (*mediaTrack, error) {
	if addr.IP == nil || addr.Port == 0 || params.PayloadType < 96 || params.PayloadType > 127 || outgoing.Type != 0 || incoming.Type != 0 {
		return nil, errors.New("invalid SRTP track")
	}
	send, err := srtp.CreateContext(outgoing.MasterKey, outgoing.MasterSalt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return nil, err
	}
	recv, err := srtp.CreateContext(incoming.MasterKey, incoming.MasterSalt, srtp.ProtectionProfileAes128CmHmacSha1_80, srtp.SRTCPReplayProtection(128))
	if err != nil {
		return nil, err
	}
	interval := time.Duration(params.Interval * float32(time.Second))
	if interval < 100*time.Millisecond || interval > 10*time.Second {
		interval = time.Second
	}
	return &mediaTrack{
		peer: &addr, send: send, recv: recv,
		seq: pionrtp.NewRandomSequencer(), pt: params.PayloadType,
		interval: interval, report: rtcp.SenderReport{SSRC: uint32(ssrc)},
	}, nil
}

func (t *mediaTrack) write(ctx context.Context, c *net.UDPConn, ts uint32, payloads [][]byte, marker bool) error {
	for i, p := range payloads {
		if err := ctx.Err(); err != nil {
			return err
		}
		pkt := pionrtp.Packet{
			Header: pionrtp.Header{
				Version: 2, PayloadType: t.pt, SSRC: t.report.SSRC,
				Timestamp: ts, SequenceNumber: t.seq.NextSequenceNumber(),
				Marker: marker && i == len(payloads)-1,
			},
			Payload: p,
		}
		if len(t.buf) < len(p)+packetOverhead {
			t.buf = make([]byte, max(maxVideoMTU, len(p)+packetOverhead))
		}
		n, err := pkt.MarshalTo(t.buf)
		if err != nil {
			return err
		}
		wire, err := t.send.EncryptRTP(t.buf[:0], t.buf[:n], nil)
		if err != nil {
			return err
		}
		if _, err = c.WriteToUDP(wire, t.peer); err != nil {
			return err
		}
		t.report.PacketCount++
		t.report.OctetCount += uint32(len(p))
	}
	now := time.Now()
	if now.Before(t.nextReport) {
		return nil
	}
	t.nextReport = now.Add(t.interval)
	t.report.NTPTime = uint64(now.Unix()+2208988800)<<32 | (uint64(now.Nanosecond())<<32)/1e9
	t.report.RTPTime = ts
	raw, err := t.report.Marshal()
	if err != nil {
		return err
	}
	wire, err := t.send.EncryptRTCP(nil, raw, nil)
	if err != nil {
		return err
	}
	_, err = c.WriteToUDP(wire, t.peer)
	return err
}

// One UDP socket carries both tracks. Only authenticated control packets
// from the negotiated peer can renew or terminate the session.
func readFeedback(ctx context.Context, c *net.UDPConn, tracks ...*mediaTrack) error {
	var buf [2048]byte
	for {
		n, from, err := c.ReadFromUDP(buf[:])
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, tr := range tracks {
			if tr == nil || from.Port != tr.peer.Port || !from.IP.Equal(tr.peer.IP) {
				continue
			}
			plain, err := tr.recv.DecryptRTCP(nil, buf[:n], nil)
			if err != nil {
				continue
			}
			packets, err := rtcp.Unmarshal(plain)
			if err != nil {
				continue
			}
			for _, pkt := range packets {
				if _, bye := pkt.(*rtcp.Goodbye); bye {
					return nil
				}
			}
			if err = c.SetReadDeadline(time.Now().Add(receiverIdle)); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			break
		}
	}
}

type cameraH264 struct {
	sps, pps   []byte
	started    bool
	maxPayload uint16
}

func (v *cameraH264) packetize(f media.MediaFrame) [][]byte {
	nals := f.NALUs
	if f.IsSeqHeader && len(f.Data) > 4 {
		nals = [][]byte{f.Data[4:]}
	}
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		switch nal[0] & 31 {
		case 7:
			v.sps = nal
		case 8:
			v.pps = nal
		}
	}
	if f.IsSeqHeader {
		v.started = false
		return nil
	}
	if f.IsKey {
		v.started = len(v.sps) > 0 && len(v.pps) > 0
	}
	if !v.started {
		return nil
	}
	payloader := codecs.H264Payloader{DisableStapA: true}
	var packets [][]byte
	if f.IsKey {
		packets = append(packets, payloader.Payload(v.maxPayload, v.sps)...)
		packets = append(packets, payloader.Payload(v.maxPayload, v.pps)...)
	}
	for _, nal := range nals {
		if len(nal) == 0 || nal[0]&31 == 7 || nal[0]&31 == 8 {
			continue
		}
		packets = append(packets, payloader.Payload(v.maxPayload, nal)...)
	}
	return packets
}

// sendMedia borrows the subscription and UDP socket until the caller stops
// the session, the publisher stops, or the controller goes away.
func sendMedia(ctx context.Context, sub media.FrameSubscription, conn *net.UDPConn, offer rtp.SetupEndpoints, answer rtp.SetupEndpointsResponse, selected rtp.StreamConfiguration, audio bool) error {
	target := offer.ControllerAddr
	addr := net.UDPAddr{IP: net.ParseIP(target.IPAddr), Port: int(target.VideoRtpPort)}
	if addr.IP.IsLinkLocalUnicast() {
		addr.Zone = conn.LocalAddr().(*net.UDPAddr).Zone
	}
	video, err := newMediaTrack(addr, answer.Video, offer.Video, answer.SsrcVideo, selected.Video.RTP)
	if err != nil {
		return err
	}
	var opus *mediaTrack
	if audio && selected.Audio.CodecType == rtp.AudioCodecType_Opus {
		addr.Port = int(target.AudioRtpPort)
		opus, err = newMediaTrack(addr, answer.Audio, offer.Audio, answer.SsrcAudio, selected.Audio.RTP)
		if err != nil {
			return err
		}
	}
	mtu := selected.Video.RTP.MTU
	if mtu == 0 || mtu > maxVideoMTU {
		mtu = maxVideoMTU
	}
	if mtu <= packetOverhead+2 {
		return errors.New("invalid video MTU")
	}
	h264 := cameraH264{maxPayload: mtu - packetOverhead}
	if err = conn.SetReadDeadline(time.Now().Add(receiverIdle)); err != nil {
		return err
	}
	readerCtx, stop := context.WithCancel(ctx)
	feedback := make(chan error, 1)
	go func() {
		defer close(feedback)
		feedback <- readFeedback(readerCtx, conn, video, opus)
	}()
	defer func() {
		stop()
		_ = conn.SetReadDeadline(time.Now())
		<-feedback // Wait for the reader to release the socket.
		_ = conn.SetReadDeadline(time.Time{})
	}()
	stalled := time.NewTimer(videoStall)
	defer stalled.Stop()
	changes, _ := ctx.Value(streamPhaseKey{}).(chan streamPhase)
	suspended := false
	changePhase := func(phase streamPhase) error {
		suspended = phase == streamSuspended
		h264.started = false
		if suspended {
			stalled.Stop()
		} else {
			stalled.Reset(videoStall)
		}
		return conn.SetReadDeadline(time.Now().Add(receiverIdle))
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-feedback:
			return err
		case phase := <-changes:
			if err := changePhase(phase); err != nil {
				return err
			}
		case <-stalled.C:
			return errors.New("HomeKit video stalled")
		case err := <-sub.Err():
			return err
		case f, ok := <-sub.Frames():
			if !ok {
				return media.ErrStreamStopped
			}
			// A frame and a control change can become ready together.
			select {
			case phase := <-changes:
				if err := changePhase(phase); err != nil {
					return err
				}
			default:
			}
			if suspended && !f.IsSeqHeader {
				continue
			}
			if f.GapBefore {
				h264.started = false
			}
			ms := f.PTS / time.Millisecond
			if f.Kind == media.FrameAudio {
				if opus != nil && h264.started && f.Codec == "opus" && !f.IsSeqHeader && len(f.Data) > 0 {
					// Opus RTP always uses a 48 kHz clock, independent of decoder rate.
					if err = opus.write(ctx, conn, uint32(ms*48), [][]byte{f.Data}, opus.report.PacketCount == 0); err != nil {
						return err
					}
				}
				continue
			}
			if f.Codec != "h264" {
				return errors.New("HomeKit requires H.264 video")
			}
			packets := h264.packetize(f)
			if len(packets) == 0 {
				continue
			}
			if err = video.write(ctx, conn, uint32(ms*90), packets, true); err != nil {
				return err
			}
			stalled.Reset(videoStall)
		}
	}
}
