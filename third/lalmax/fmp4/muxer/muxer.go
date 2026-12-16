package muxer

import (
	"fmt"
	"time"

	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/naza/pkg/nazalog"
)

func AudioTimeScale(c Codec) uint32 {
	switch codec := c.(type) {
	case *CodecAAC:
		if codec.Ctx == nil {
			return 0
		}
		samplerate, err := codec.Ctx.GetSamplingFrequency()
		if err != nil {
			return 0
		}
		return uint32(samplerate)
	case *CodecOpus:
		return 48000
	}

	return 0
}

func TsToTime(ts uint32) time.Duration {
	return time.Millisecond * time.Duration(ts)
}

type Muxer struct {
	VideoTrack     *Track
	AudioTrack     *Track
	nextTrackId    uint32
	initFmp4       []byte
	hasinitVideo   bool
	hasinitAudio   bool
	vps, sps, pps  []byte
	auidoTimeScale uint32
	lastVideoDts   time.Duration
	lastAudioDts   time.Duration
	log            nazalog.Logger
	timeline       audiopipe.Timeline
	audioClock     audiopipe.SampleClock
}

func NewMuxer() *Muxer {
	return &Muxer{
		nextTrackId: 1,
		log:         Log,
	}
}

func (m *Muxer) WithLog(log nazalog.Logger) {
	m.log = log
}

func (m *Muxer) AddVideoTrack(c Codec) {
	switch codec := c.(type) {
	case *CodecH264:
		m.sps = codec.SPS
		m.pps = codec.PPS
	case *CodecH265:
		m.vps = codec.VPS
		m.sps = codec.SPS
		m.pps = codec.PPS

	default:
		m.log.Errorf("invalid video codec")
		return
	}

	m.VideoTrack = NewTrack(c, m.nextTrackId, 90000)
	m.nextTrackId++
}

func (m *Muxer) AddAudioTrack(c Codec) {
	m.auidoTimeScale = AudioTimeScale(c)
	if m.auidoTimeScale == 0 {
		return
	}
	m.AudioTrack = NewTrack(c, m.nextTrackId, m.auidoTimeScale)
	m.nextTrackId++
}

func (m *Muxer) AudioTimeScale() uint32 {
	return m.auidoTimeScale
}

func (m *Muxer) GetInitMp4() []byte {
	if m.initFmp4 == nil {
		init := &Init{}
		if m.VideoTrack != nil {
			init.Tracks = append(init.Tracks, &InitTrack{
				ID:        int(m.VideoTrack.TrackId),
				TimeScale: 90000,
				Codec:     m.VideoTrack.Codec,
			})
		}

		if m.AudioTrack != nil {
			init.Tracks = append(init.Tracks, &InitTrack{
				ID:        int(m.AudioTrack.TrackId),
				TimeScale: m.auidoTimeScale,
				Codec:     m.AudioTrack.Codec,
			})
		}

		var w Buffer
		err := init.Marshal(&w)
		if err != nil {
			m.log.Errorf("marshal init fmp4 failed: %v", err)
			return nil
		}

		m.initFmp4 = w.Bytes()
	}

	return m.initFmp4
}

func (m *Muxer) Pack(msg base.RtmpMsg) (*PartSample, error) {
	if msg.Header.MsgTypeId == base.RtmpTypeIdVideo && !msg.IsVideoKeySeqHeader() {
		return m.FeedVideo(msg)
	} else if msg.Header.MsgTypeId == base.RtmpTypeIdAudio && !msg.IsAacSeqHeader() {
		return m.FeedAudio(msg)
	}

	return nil, fmt.Errorf("invalid msg type")
}

func (m *Muxer) FeedVideo(msg base.RtmpMsg) (*PartSample, error) {
	if !msg.HasCompleteVideoHeader() {
		return nil, fmt.Errorf("incomplete video header")
	}
	// FFmpeg sends an AVC sequence end on RTMP teardown. Writing this
	// control packet as a zero-size sample corrupts the terminal fragment.
	index := 5
	if msg.IsEnhanced() {
		if !msg.IsEnchanedHevcNalu() {
			return nil, fmt.Errorf("not a coded video frame")
		}
		index = msg.GetEnchanedHevcNaluIndex()
	} else if len(msg.Payload) < 5 || msg.Payload[1] != base.RtmpAvcPacketTypeNalu {
		return nil, fmt.Errorf("not a coded video frame")
	}
	if index < 5 || len(msg.Payload) <= index {
		return nil, fmt.Errorf("empty video frame")
	}
	nals, err := avc.SplitNaluAvcc(msg.Payload[index:])
	if err != nil || len(nals) == 0 {
		return nil, fmt.Errorf("invalid video access unit")
	}
	// FLV composition offsets are signed 24-bit milliseconds, including
	// Enhanced HEVC. trun version 1 expects signed ticks, not uint durations.
	offset := (int32(msg.Cts()<<8) >> 8) * 90
	if m.VideoTrack == nil {
		return nil, fmt.Errorf("no video track")
	}
	randomAccess := false
	var nalus [][]byte

	if !m.hasinitVideo {
		if !msg.IsVideoKeyNalu() {
			return nil, fmt.Errorf("first video require key frame")
		}
	}

	var sample *PartSample
	dts := max(time.Duration(0), m.timeline.Relative(msg.Dts()))
	if m.hasinitVideo && dts < m.lastVideoDts {
		return nil, fmt.Errorf("video DTS regressed")
	}
	if !m.hasinitVideo {
		m.lastVideoDts = dts
		m.hasinitVideo = true
	}

	sample_duration := uint32(durationGoToMp4(dts-m.lastVideoDts, 90000))

	switch msg.VideoCodecId() {
	case base.RtmpCodecIdAvc:
		if msg.IsAvcKeyNalu() {
			randomAccess = true
			nalus = append(nalus, m.sps)
			nalus = append(nalus, m.pps)
			nalus = append(nalus, nals...)
		} else {
			nalus = append(nalus, nals...)
		}

		sample = NewPartSampleH26x(offset, randomAccess, nalus, sample_duration, dts)

	case base.RtmpCodecIdHevc:
		if msg.IsHevcKeyNalu() {
			randomAccess = true
			nalus = append(nalus, m.vps)
			nalus = append(nalus, m.sps)
			nalus = append(nalus, m.pps)
			nalus = append(nalus, nals...)
		} else {
			nalus = append(nalus, nals...)
		}

		sample = NewPartSampleH26x(offset, randomAccess, nalus, sample_duration, dts)

	default:
		return nil, fmt.Errorf("invalid video codec id: %d", msg.VideoCodecId())
	}

	m.lastVideoDts = dts

	return sample, nil
}

func (m *Muxer) FeedAudio(msg base.RtmpMsg) (*PartSample, error) {
	if m.AudioTrack == nil {
		return nil, fmt.Errorf("no audio track")
	}

	var payload []byte
	switch m.AudioTrack.Codec.(type) {
	case *CodecAAC:
		if len(msg.Payload) < 3 || msg.AudioCodecId() != base.RtmpSoundFormatAac || msg.Payload[1] != 1 {
			return nil, fmt.Errorf("expected AAC access unit")
		}
		payload = msg.Payload[2:]
	case *CodecOpus:
		if len(msg.Payload) < 2 || msg.AudioCodecId() != base.RtmpSoundFormatOpus {
			return nil, fmt.Errorf("expected Opus packet")
		}
		payload = msg.Payload[1:]
	default:
		return nil, fmt.Errorf("unsupported audio codec")
	}
	dts := max(time.Duration(0), m.timeline.Relative(msg.Dts()))
	if !m.hasinitAudio {
		m.lastAudioDts = dts
		m.hasinitAudio = true
	}
	sample_duration := uint32(durationGoToMp4(dts-m.lastAudioDts, m.auidoTimeScale))
	if c, ok := m.AudioTrack.Codec.(*CodecAAC); ok && c.Ctx != nil && len(c.AscData) >= 2 && c.Ctx.AudioObjectType == 2 {
		sample_duration = 1024
		if c.AscData[1]&4 != 0 {
			sample_duration = 960
		}
		at := m.audioClock.Advance(dts, int(m.auidoTimeScale), int(sample_duration))
		dts = durationMp4ToGo(uint64(at), m.auidoTimeScale)
	}
	sample := &PartSample{
		Dts:             dts,
		Duration:        sample_duration,
		IsNonSyncSample: true,
		PTSOffset:       0,
		Payload:         payload,
	}

	m.lastAudioDts = dts

	return sample, nil
}
