package media

import (
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model/nalutil"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hevc"
)

// RTMPVideoTimes returns the signed presentation and decode times of a coded message.
func RTMPVideoTimes(msg base.RtmpMsg) (dts, pts time.Duration, ok bool) {
	if msg.Header.MsgTypeId != base.RtmpTypeIdVideo || len(msg.Payload) < 5 {
		return 0, 0, false
	}
	offset := 2
	if msg.IsEnhanced() {
		switch msg.Payload[0] & 0x0f {
		case base.RtmpExPacketTypeCodedFrames:
			offset = 5
		case base.RtmpExPacketTypeCodedFramesX:
			dts = time.Duration(msg.Dts()) * time.Millisecond
			return dts, dts, true
		default:
			return 0, 0, false
		}
	} else if msg.Payload[1] != base.RtmpAvcPacketTypeNalu {
		return 0, 0, false
	}
	if len(msg.Payload) < offset+3 {
		return 0, 0, false
	}
	b := msg.Payload[offset:]
	cts := int32(b[0])<<16 | int32(b[1])<<8 | int32(b[2])
	cts = cts << 8 >> 8 // FLV composition time is a signed 24-bit integer.
	dts = time.Duration(msg.Dts()) * time.Millisecond
	return dts, dts + time.Duration(cts)*time.Millisecond, true
}

var annexBStartCode = []byte{0x00, 0x00, 0x00, 0x01}

func rtmpMsgToFramesMode(msg base.RtmpMsg, h264AccessUnits bool) []MediaFrame {
	if len(msg.Payload) < 2 {
		return nil
	}
	switch msg.Header.MsgTypeId {
	case base.RtmpTypeIdVideo:
		return rtmpVideoToFrames(msg, h264AccessUnits)
	case base.RtmpTypeIdAudio:
		return rtmpAudioToFrames(msg)
	default:
		return nil
	}
}

func rtmpVideoToFrames(msg base.RtmpMsg, h264AccessUnits bool) []MediaFrame {
	pts := time.Duration(msg.Dts()) * time.Millisecond
	if msg.IsVideoKeySeqHeader() {
		return videoSeqHeaderFrames(msg, pts)
	}
	dts, pts, timed := RTMPVideoTimes(msg)
	if !timed {
		return nil
	}
	isH264 := msg.VideoCodecId() == base.RtmpCodecIdAvc
	codec := "h264"
	if !isH264 {
		codec = "h265"
	}
	index := 5
	if msg.IsEnchanedHevcNalu() {
		index = msg.GetEnchanedHevcNaluIndex()
	}
	if index <= 0 || index >= len(msg.Payload) {
		return nil
	}
	nals, err := avc.SplitNaluAvcc(msg.Payload[index:])
	if err != nil || len(nals) == 0 {
		return nil
	}
	// One RTMP video message contains one coded picture. Preserve the
	// access-unit boundary for H.264 recorders even when a picture has
	// several slices. The NALs refer to the subscription's cloned message.
	if isH264 && h264AccessUnits {
		return []MediaFrame{{Kind: FrameVideo, Codec: codec, IsKey: nalutil.IsIDR(nals, false), PTS: pts, DTS: dts, HasDTS: true, NALUs: nals}}
	}
	out := make([]MediaFrame, 0, len(nals))
	isKey := msg.IsVideoKeyNalu()
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		out = append(out, MediaFrame{
			Kind:   FrameVideo,
			Codec:  codec,
			IsKey:  isKey && isVideoKeyframeNALU(nal, !isH264),
			PTS:    pts,
			DTS:    dts,
			HasDTS: true,
			Data:   withAnnexB(nal),
		})
	}
	return out
}

func videoSeqHeaderFrames(msg base.RtmpMsg, pts time.Duration) []MediaFrame {
	if msg.IsAvcKeySeqHeader() {
		sps, pps, err := avc.ParseSpsPpsFromSeqHeader(msg.Payload)
		if err != nil {
			return nil
		}
		return []MediaFrame{
			{Kind: FrameVideo, Codec: "h264", IsSeqHeader: true, PTS: pts, Data: withAnnexB(sps)},
			{Kind: FrameVideo, Codec: "h264", IsSeqHeader: true, PTS: pts, Data: withAnnexB(pps)},
		}
	}
	var vps, sps, pps []byte
	var err error
	if msg.IsEnhanced() {
		vps, sps, pps, err = hevc.ParseVpsSpsPpsFromEnhancedSeqHeader(msg.Payload)
	} else {
		vps, sps, pps, err = hevc.ParseVpsSpsPpsFromSeqHeader(msg.Payload)
	}
	if err != nil {
		return nil
	}
	out := make([]MediaFrame, 0, 3)
	if len(vps) > 0 {
		out = append(out, MediaFrame{Kind: FrameVideo, Codec: "h265", IsSeqHeader: true, PTS: pts, Data: withAnnexB(vps)})
	}
	if len(sps) > 0 {
		out = append(out, MediaFrame{Kind: FrameVideo, Codec: "h265", IsSeqHeader: true, PTS: pts, Data: withAnnexB(sps)})
	}
	if len(pps) > 0 {
		out = append(out, MediaFrame{Kind: FrameVideo, Codec: "h265", IsSeqHeader: true, PTS: pts, Data: withAnnexB(pps)})
	}
	return out
}

func rtmpAudioToFrames(msg base.RtmpMsg) []MediaFrame {
	pts := time.Duration(msg.Header.TimestampAbs) * time.Millisecond
	codecID := msg.AudioCodecId()
	switch codecID {
	case base.RtmpSoundFormatAac:
		if len(msg.Payload) < 3 {
			return nil
		}
		if msg.IsAacSeqHeader() {
			return []MediaFrame{{
				Kind:        FrameAudio,
				Codec:       "aac",
				IsSeqHeader: true,
				PTS:         pts,
				Data:        append([]byte(nil), msg.Payload[2:]...),
			}}
		}
		return []MediaFrame{{
			Kind:  FrameAudio,
			Codec: "aac",
			PTS:   pts,
			Data:  append([]byte(nil), msg.Payload[2:]...),
		}}
	case base.RtmpSoundFormatG711A, base.RtmpSoundFormatG711U:
		if len(msg.Payload) < 2 {
			return nil
		}
		codec := "g711a"
		if codecID == base.RtmpSoundFormatG711U {
			codec = "g711u"
		}
		return []MediaFrame{{
			Kind:  FrameAudio,
			Codec: codec,
			PTS:   pts,
			Data:  append([]byte(nil), msg.Payload[1:]...),
		}}
	case base.RtmpSoundFormatOpus:
		return []MediaFrame{{
			Kind:  FrameAudio,
			Codec: "opus",
			PTS:   pts,
			Data:  append([]byte(nil), msg.Payload[1:]...),
		}}
	default:
		return nil
	}
}

func withAnnexB(nal []byte) []byte {
	out := make([]byte, 4+len(nal))
	copy(out, annexBStartCode)
	copy(out[4:], nal)
	return out
}

func isVideoKeyframeNALU(nal []byte, isH265 bool) bool {
	if len(nal) == 0 {
		return false
	}
	if isH265 {
		return nalutil.IsH265RandomAccessNALU(nal)
	}
	return nal[0]&0x1F == 5
}
