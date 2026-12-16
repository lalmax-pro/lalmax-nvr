package hls

import (
	"bytes"
	"sync"
	"sync/atomic"
	"time"

	config "github.com/q191201771/lalmax/config"

	"github.com/bluenviron/gohlslib/v2"
	"github.com/bluenviron/gohlslib/v2/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/gin-gonic/gin"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hevc"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/naza/pkg/nazalog"
	uuid "github.com/satori/go.uuid"
)

type HlsSession struct {
	muxer               *gohlslib.Muxer
	videoTrack          *gohlslib.Track
	audioTrack          *gohlslib.Track
	done                atomic.Bool
	data                []Frame
	audioCodecId        int
	videoCodecId        int
	maxMsgSize          int
	appName             string
	streamName          string
	sps                 []byte
	pps                 []byte
	vps                 []byte
	asc                 []byte
	mu                  sync.Mutex
	closed              bool
	convert             bool
	g711                bool
	bridge              remux.AACBridge
	axis                audiopipe.Timeline
	audioClock          audiopipe.SampleClock
	audioStartPTSFilled bool
	videoStartPTSFilled bool
	SessionId           string
	lastAccessUnix      atomic.Int64
	createdUnix         atomic.Int64
}

func NewHlsSession(streamName string, conf config.Fmp4HlsConfig) *HlsSession {
	return NewHlsSessionWithAppName("", streamName, conf)
}

func NewHlsSessionWithAppName(appName, streamName string, conf config.Fmp4HlsConfig) *HlsSession {
	variant := gohlslib.MuxerVariantFMP4
	if conf.LowLatency {
		variant = gohlslib.MuxerVariantLowLatency
	}

	u, _ := uuid.NewV4()

	session := &HlsSession{
		muxer: &gohlslib.Muxer{
			Variant: variant,
		},
		audioCodecId: -1,
		convert:      audiopipe.Enabled(),
		videoCodecId: -1,
		maxMsgSize:   128,
		data:         make([]Frame, 10)[0:0],
		appName:      appName,
		streamName:   streamName,
		SessionId:    u.String(),
	}

	now := time.Now().Unix()
	session.createdUnix.Store(now)
	session.lastAccessUnix.Store(now)

	if !conf.LowLatency && conf.SegmentCount > 0 {
		// fmp4模式下可以设置分片个数
		session.muxer.SegmentCount = conf.SegmentCount
	}

	if conf.LowLatency && conf.PartDuration > 0 {
		// llhls设置part duration
		session.muxer.PartMinDuration = time.Millisecond * time.Duration(conf.PartDuration)
	}

	if conf.SegmentDuration > 0 {
		session.muxer.SegmentMinDuration = time.Second * time.Duration(conf.SegmentDuration)
	}

	return session
}

func (session *HlsSession) OnMsg(msg base.RtmpMsg) {
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return
	}
	if msg.Header.MsgTypeId == base.RtmpTypeIdAudio && len(msg.Payload) > 1 {
		session.g711 = msg.AudioCodecId() == base.RtmpSoundFormatG711A || msg.AudioCodecId() == base.RtmpSoundFormatG711U
	}
	if session.convert {
		session.bridge.Push(msg, session.push)
		return
	}
	session.push(msg)
}

func (session *HlsSession) push(msg base.RtmpMsg) {
	var f Frame
	f.ntp = time.Now()
	switch msg.Header.MsgTypeId {
	case base.RtmpTypeIdAudio:
		if len(msg.Payload) < 2 {
			return
		}
		f.codecType = msg.AudioCodecId()
		if session.done.Load() && (session.audioTrack == nil || int(f.codecType) != session.audioCodecId) {
			return
		}
		switch f.codecType {
		case base.RtmpSoundFormatAac:
			if len(msg.Payload) < 3 {
				return
			}
			if msg.IsAacSeqHeader() {
				if !session.done.Load() {
					var asc mpeg4audio.Config
					if asc.Unmarshal(msg.Payload[2:]) != nil {
						return
					}
					session.asc = bytes.Clone(msg.Payload[2:])
					session.audioCodecId = int(f.codecType)
					session.tryStart()
				}
				return
			}
			if len(session.asc) == 0 || msg.Payload[1] != 1 {
				return
			}
			f.au = [][]byte{msg.Payload[2:]}
		case base.RtmpSoundFormatOpus:
			f.au = [][]byte{msg.Payload[1:]}
		default:
			return
		}
		session.audioCodecId = int(f.codecType)
		session.audioStartPTSFilled = true
		f.pts = session.axis.Relative(msg.Dts())
	case base.RtmpTypeIdVideo:
		if !msg.HasCompleteVideoHeader() {
			return
		}
		if msg.IsVideoKeySeqHeader() {
			session.videoCodecId = int(msg.VideoCodecId())
			if msg.IsAvcKeySeqHeader() {
				session.sps, session.pps, _ = avc.ParseSpsPpsFromSeqHeader(msg.Payload)
			} else if msg.IsEnhanced() {
				session.vps, session.sps, session.pps, _ = hevc.ParseVpsSpsPpsFromEnhancedSeqHeader(msg.Payload)
			} else {
				session.vps, session.sps, session.pps, _ = hevc.ParseVpsSpsPpsFromSeqHeader(msg.Payload)
			}
			return
		}
		if session.videoCodecId < 0 || !session.videoStartPTSFilled && !msg.IsVideoKeyNalu() {
			return
		}
		offset := 5
		if msg.IsEnchanedHevcNalu() {
			offset = msg.GetEnchanedHevcNaluIndex()
		}
		if offset >= len(msg.Payload) {
			return
		}
		nals, err := avc.SplitNaluAvcc(msg.Payload[offset:])
		if err != nil {
			return
		}
		if msg.IsVideoKeyNalu() {
			if msg.IsHevcKeyNalu() {
				f.au = append(f.au, session.vps)
			}
			f.au = append(f.au, session.sps, session.pps)
		}
		f.au = append(f.au, nals...)
		f.codecType = msg.VideoCodecId()
		session.videoStartPTSFilled = true
		f.pts = session.axis.Relative(msg.Dts()) + time.Duration(int32(msg.Cts()<<8)>>8)*time.Millisecond
	default:
		return
	}
	if session.done.Load() {
		session.write(f)
		return
	}
	for i := range f.au {
		f.au[i] = bytes.Clone(f.au[i])
	}
	session.data = append(session.data, f)
	session.tryStart()
}

func (session *HlsSession) tryStart() {
	if session.done.Load() {
		return
	}
	// Give late audio and video headers a bounded chance to join the init.
	both := session.videoStartPTSFilled && session.audioCodecId != -1
	single := len(session.data) >= 16 && (session.videoStartPTSFilled || session.videoCodecId == -1 && session.audioStartPTSFilled)
	if both || single {
		session.drain()
	}
	if len(session.data) >= session.maxMsgSize {
		session.data = nil
	}
}

func (session *HlsSession) write(data Frame) {
	var err error
	switch data.codecType {
	case base.RtmpCodecIdAvc, base.RtmpCodecIdHevc:
		err = session.writeVideo(data.ntp, data.pts, data.au)
	case base.RtmpSoundFormatAac:
		if session.audioTrack == nil || session.audioCodecId != int(data.codecType) {
			return
		}
		samples := 1024
		if len(session.asc) > 1 && session.asc[1]&4 != 0 {
			samples = 960
		}
		tick := session.audioClock.Advance(data.pts, session.audioTrack.ClockRate, samples)
		err = session.muxer.WriteMPEG4Audio(session.audioTrack, data.ntp, tick, data.au)
	case base.RtmpSoundFormatOpus:
		if session.audioTrack == nil || session.audioCodecId != int(data.codecType) {
			return
		}
		err = session.muxer.WriteOpus(session.audioTrack, data.ntp, durationToClockTicks(data.pts, session.audioTrack.ClockRate), data.au)
	}
	if err != nil {
		nazalog.Error("hls-fmp4 write failed: ", err)
	}
}

func (session *HlsSession) writeVideo(ntp time.Time, pts time.Duration, au [][]byte) error {
	if session.videoTrack == nil {
		return nil
	}
	clockPTS := durationToClockTicks(pts, session.videoTrack.ClockRate)
	if session.videoCodecId == int(base.RtmpCodecIdHevc) {
		return session.muxer.WriteH265(session.videoTrack, ntp, clockPTS, au)
	}
	return session.muxer.WriteH264(session.videoTrack, ntp, clockPTS, au)
}

func durationToClockTicks(pts time.Duration, clockRate int) int64 {
	return int64(pts/time.Millisecond) * int64(clockRate) / 1000
}

func (session *HlsSession) drain() {
	if session.videoCodecId != -1 {
		if session.videoCodecId == int(base.RtmpCodecIdAvc) {
			session.videoTrack = &gohlslib.Track{
				Codec: &codecs.H264{
					SPS: session.sps,
					PPS: session.pps,
				},
				ClockRate: 90000,
			}
		} else if session.videoCodecId == int(base.RtmpCodecIdHevc) {
			session.videoTrack = &gohlslib.Track{
				Codec: &codecs.H265{
					VPS: session.vps,
					SPS: session.sps,
					PPS: session.pps,
				},
				ClockRate: 90000,
			}
		}
	}

	if session.audioCodecId != -1 {
		if session.audioCodecId == int(base.RtmpSoundFormatAac) {
			var mpegConf mpeg4audio.Config
			err := mpegConf.Unmarshal(session.asc)
			if err != nil {
				nazalog.Error(err)
				return
			}

			session.audioTrack = &gohlslib.Track{
				Codec: &codecs.MPEG4Audio{
					Config: mpegConf,
				},
				ClockRate: mpegConf.SampleRate,
			}
		} else if session.audioCodecId == int(base.RtmpSoundFormatOpus) {
			session.audioTrack = &gohlslib.Track{
				Codec: &codecs.Opus{
					ChannelCount: 1,
				},
				ClockRate: 48000,
			}
		}
	}

	if session.videoTrack != nil {
		session.muxer.Tracks = append(session.muxer.Tracks, session.videoTrack)
	}
	if session.audioTrack != nil {
		session.muxer.Tracks = append(session.muxer.Tracks, session.audioTrack)
	}

	if err := session.muxer.Start(); err != nil {
		nazalog.Error(err)
		return
	}

	for _, data := range session.data {
		session.write(data)
	}
	session.data = nil
	session.done.Store(true)
}

func (session *HlsSession) OnStop() {
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return
	}
	session.closed = true
	session.bridge.Finish(session.push)
	if session.done.Load() {
		session.muxer.Close()
	}
}

func (session *HlsSession) touchAccess() {
	session.lastAccessUnix.Store(time.Now().Unix())
}

func (session *HlsSession) HandleRequest(ctx *gin.Context) {
	nazalog.Info("handle hls request, appName:", session.appName, " streamName:", session.streamName, " path:", ctx.Request.URL.Path)
	session.touchAccess()
	if !session.done.Load() {
		ctx.Header("Retry-After", "1")
		ctx.AbortWithStatus(503)
		return
	}
	session.muxer.Handle(ctx.Writer, ctx.Request)
}

type Frame struct {
	ntp       time.Time
	pts       time.Duration
	au        [][]byte
	codecType uint8
}
