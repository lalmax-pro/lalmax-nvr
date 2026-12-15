package recorder

import (
	"bytes"
	"log/slog"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/lalmax-pro/lalmax-nvr/internal/model/nalutil"
)

func rtpTime(ticks int64, rate int) time.Duration {
	return time.Duration(ticks/int64(rate))*time.Second +
		time.Duration(ticks%int64(rate))*time.Second/time.Duration(rate)
}

// rtspVideoClock reconstructs a decode clock from the synchronized RTP PTS
// and picture order. Keep the extractor per RTSP session, not per MP4 file.
type rtspVideoClock struct {
	hevc          bool
	sps, pps      []byte
	extract       func([][]byte, int64) (int64, error)
	discontinuity bool
}

func (c *rtspVideoClock) timeFrame(frame *videoQueuedFrame, client *gortsplib.Client, m *description.Media, pkt *rtp.Packet, rate int, log *slog.Logger, id string) bool {
	var picture, key bool
	for _, nalu := range frame.nalus {
		if len(nalu) < 2 {
			continue
		}
		if c.hevc {
			switch t := (nalu[0] >> 1) & 63; {
			case t == 33:
				c.sps = bytes.Clone(nalu)
			case t == 34:
				c.pps = bytes.Clone(nalu)
			case t <= 31:
				picture = true
				key = key || nalutil.IsH265RandomAccessNALU(nalu)
			}
		} else {
			switch nalu[0] & 31 {
			case 1, 5:
				picture = true
				key = key || nalu[0]&31 == 5
			case 7:
				c.sps = bytes.Clone(nalu)
			}
		}
	}
	if !picture {
		return true // keep parameter-set updates for the writer
	}
	pts, ok := client.PacketPTS(m, pkt)
	if !ok || (c.extract == nil && !key) {
		return false
	}
	if c.extract == nil {
		if c.hevc {
			d := &h265.DTSExtractor{}
			d.Initialize()
			c.extract = d.Extract
		} else {
			d := &h264.DTSExtractor{}
			d.Initialize()
			c.extract = d.Extract
		}
	}
	// RTSP often carries the initial parameter sets only in SDP.
	au := make([][]byte, 0, 2+len(frame.nalus))
	if len(c.sps) > 0 {
		au = append(au, c.sps)
	}
	if len(c.pps) > 0 {
		au = append(au, c.pps)
	}
	for _, nalu := range frame.nalus {
		if len(nalu) >= 2 {
			au = append(au, nalu)
		}
	}
	dts, err := c.extract(au, pts)
	if err != nil {
		log.Warn("cannot recover RTSP decode clock; waiting for a keyframe", "camera_id", id, "error", err)
		c.extract, c.discontinuity = nil, true
		return false
	}
	frame.dts, frame.pts = rtpTime(dts, rate), rtpTime(pts, rate)
	frame.hasDTS, frame.sourceTime = true, true
	frame.discontinuity, c.discontinuity = c.discontinuity, false
	return true
}
