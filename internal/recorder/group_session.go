package recorder

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
	"go.opentelemetry.io/otel/attribute"
)

const groupGOPLimit = 300

type queuedMedia struct {
	msg       base.RtmpMsg
	received  time.Time
	gapBefore bool
	writing   bool // intent when accepted, not when disk catches up
	pause     bool
	rawPacket *embeddedAudioPacket
}

func recordQueue(mediaCapacity int) chan queuedMedia {
	return make(chan queuedMedia, mediaCapacity+1) // one reserved pause marker
}

// recSession is one camera's subscriber queue. OnMsg only enqueues.
// Disk IO and the write switch run on loop.
type recSession struct {
	derived         *storage.DerivedRecordingSource
	source          *model.RecordingSource
	tailKnown       bool
	lastSound       time.Time
	obs             *storage.WriterObservation
	bindingRevision string
	cameraID        string
	streamID        string
	subID           string
	audio           bool
	audioOnly       bool
	requireAudio    bool
	raw             *g726Source
	unsubscribe     func()
	rawStart        time.Duration
	audioSamples    int
	routeLog        *slog.Logger
	writeErr        error
	segDur          time.Duration
	store           segmentStore
	db              recordingDB
	bus             *event.EventBus
	metrics         *metrics.Metrics
	group           subscribeGroup
	voip            bool
	hub             *model.StreamHub
	liveQueue       chan queuedMedia
	ingress         sync.Mutex // protects the two producer-side pending loss flags
	liveLoss        bool
	received        time.Time // recording loop only
	traceCtx        context.Context

	streamMu        sync.RWMutex
	liveAudio       string
	liveAudioConfig []byte
	liveCodec       string
	liveSPS         []byte
	livePPS         []byte
	liveVPS         []byte

	queue         chan queuedMedia
	stop          chan struct{}
	done          chan struct{}
	once          sync.Once
	writing       atomic.Bool
	queueDrops    atomic.Uint64
	mediaGap      bool
	awaitKeyframe bool
	pendingGap    string // carried by the first published segment after loss
	rotate        atomic.Bool

	flushed      bool
	videoSeq     base.RtmpMsg
	audioSeq     base.RtmpMsg
	leadingAudio base.RtmpMsg
	gop          []base.RtmpMsg

	codec            string
	sps              []byte
	pps              []byte
	vps              []byte
	audioTrackCodec  string
	audioTrackConfig []byte
	aacConfig        []byte

	mux                          *muxer.MP4Muxer
	videoTrack                   int
	audioTrack                   int
	tempPath                     string
	finalPath                    string
	segStart                     time.Time // monotonic rotation timer
	captureStart, anchor, heldAt time.Time
	anchorDTS                    time.Duration
	lastDts                      time.Duration
	videoStep                    time.Duration
	aacClock                     aacSampleClock
	hasDts                       bool
	frames                       int
	pendingCut                   bool
}

func (s *recSession) halt() {
	s.once.Do(func() { close(s.stop) })
}

func (s *recSession) stopped() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

func (s *recSession) loop() {
	defer close(s.done)
	defer s.obs.Release()
	defer s.obs.Mark("stopped", "")
	if s.unsubscribe != nil {
		defer s.unsubscribe()
	}
	for {
		select {
		case <-s.stop:
			s.drain()
			s.closeSegment()
			return
		case msg := <-s.queue:
			s.consume(msg)
		}
	}
}

func (s *recSession) drain() {
	for {
		select {
		case msg := <-s.queue:
			s.consume(msg)
		default:
			return
		}
	}
}

func (s *recSession) handle(msg base.RtmpMsg) {
	s.consume(queuedMedia{msg: msg, received: time.Now(), writing: s.writing.Load()})
}

func (s *recSession) consume(packet queuedMedia) {
	if packet.pause {
		s.pauseRecording()
		if s.raw != nil {
			s.raw.resetPending(false)
		}
		if !s.writing.Load() {
			s.obs.Mark("paused", "")
		}
		return
	}
	msg := packet.msg
	s.received = packet.received
	// A full ingress queue creates an unknown media gap. Finalize the previous
	// playable segment, discard the stale GOP and wait for a fresh keyframe
	// rather than writing undecodable P-frames into a new recording.
	if packet.gapBefore {
		s.lastSound = time.Time{}
		s.anchor = time.Time{}
		s.obs.Mark("gap", "queue_overflow")
		s.closeSegment()
		if s.raw != nil {
			s.raw.pause()
		}
		s.pendingGap = "queue_overflow"
		s.videoStep = 0
		s.gop = nil
		s.flushed = false
		s.awaitKeyframe = !s.audioOnly
	}
	if packet.rawPacket != nil {
		s.raw.addEmbedded(packet.rawPacket)
		return
	}
	if s.awaitKeyframe {
		if _, _, _, _, ok := parseVideoSeq(msg); ok {
			s.apply(msg)
			s.remember(msg)
			return
		}
		if af, ok := parseAudio(msg); ok && af.isConfig {
			s.remember(msg)
			return
		}
		if !randomAccess(s.codec, msg) {
			return
		}
		s.awaitKeyframe = false
	}
	if s.liveQueue == nil {
		s.publish(msg)
	}
	if s.rotate.Swap(false) {
		s.closeSegment()
		// Rotation while writing must not replay the GOP that was just
		// finalized into the old segment. The next keyframe starts the new one.
		s.flushed = true
	}
	if !packet.writing {
		s.pauseRecording()
		s.remember(msg)
		return
	}
	if !s.audioReady(msg, packet.received) {
		return
	}
	if !s.flushed {
		s.flushHeld()
		s.gop = nil
		s.flushed = true
	}
	s.apply(msg)
	s.rememberConfig(msg)
}

func (s *recSession) pauseRecording() {
	s.closeSegment()
	s.lastSound = time.Time{}
	if s.flushed {
		// A previously written GOP is never eligible for pre-roll.
		s.gop = nil
		s.anchor = time.Time{}
		s.videoStep = 0
	}
	s.flushed = false
}

// liveLoop has no dependency on the segment writer, filesystem or DB.
func (s *recSession) liveLoop() {
	waitKey := false
	for {
		select {
		case <-s.stop:
			return
		case packet := <-s.liveQueue:
			msg := packet.msg
			if packet.gapBefore {
				waitKey = !s.audioOnly
			}
			if waitKey {
				if _, _, _, _, ok := parseVideoSeq(msg); ok {
					s.publish(msg)
					continue
				}
				if !randomAccess(s.liveCodec, msg) {
					continue
				}
				waitKey = false
			}
			s.publish(msg)
		}
	}
}

// publish exposes group-writer frames to live consumers such as browser WebCodecs.
// It runs on the live loop, so it does not add work to lalmax's subscriber callback.
func (s *recSession) publish(msg base.RtmpMsg) {
	if af, ok := parseAudio(msg); ok {
		if len(af.config) > 0 {
			s.streamMu.Lock()
			s.liveAudio = af.codec
			s.liveAudioConfig = af.config
			s.streamMu.Unlock()
		}
		if len(af.frame) > 0 && s.hub != nil {
			switch af.codec {
			case "aac":
				s.hub.BroadcastAudio(int64(msg.Dts()), model.AudioAAC, af.frame)
			case "g711":
				s.hub.BroadcastAudio(int64(msg.Dts()), model.AudioG711, af.frame)
			case "opus":
				s.hub.BroadcastAudio(int64(msg.Dts()), model.AudioOpus, af.frame)
			}
		}
		return
	}
	if codec, sps, pps, vps, ok := parseVideoSeq(msg); ok {
		s.streamMu.Lock()
		s.liveCodec, s.liveSPS, s.livePPS, s.liveVPS = codec, sps, pps, vps
		s.streamMu.Unlock()
		return
	}
	nals, ok := videoNALUs(msg)
	if !ok || s.hub == nil {
		return
	}
	_, pts, ok := media.RTMPVideoTimes(msg)
	if !ok {
		return
	}
	s.streamMu.RLock()
	codec := s.liveCodec
	s.streamMu.RUnlock()
	if codec == "" {
		return
	}
	var au [][]byte
	key := false
	for _, nalu := range nals {
		vclKey, vcl := isVCL(codec, nalu)
		if !vcl {
			continue
		}
		au = append(au, nalu)
		key = key || vclKey
	}
	if len(au) > 0 {
		if key {
			s.obs.Mark("media_ready", "")
		}
		s.hub.Broadcast(pts.Milliseconds(), au, key)
	}
}

func (s *recSession) flushHeld() {
	if s.videoSeq.Header.MsgTypeId != 0 {
		s.apply(s.videoSeq)
	}
	if s.audio && s.audioSeq.Header.MsgTypeId != 0 {
		s.apply(s.audioSeq)
	}
	if len(s.gop) > 0 && isVideoKey(s.gop[0]) && !s.heldAt.IsZero() && s.mux == nil {
		s.anchor, s.anchorDTS = s.heldAt, time.Duration(s.gop[0].Dts())*time.Millisecond
		s.lastDts = s.anchorDTS
	}
	for _, msg := range s.gop {
		s.apply(msg)
	}
}

func randomAccess(codec string, msg base.RtmpMsg) bool {
	if !isVideoKey(msg) {
		return false
	}
	unit, ok := decodeUnit(codec, msg)
	return ok && unit.key
}

func (s *recSession) captureTime() time.Time {
	if !s.received.IsZero() {
		return s.received
	}
	return time.Now()
}

func (s *recSession) rememberConfig(msg base.RtmpMsg) bool {
	if msg.Header.MsgTypeId == base.RtmpTypeIdVideo && len(msg.Payload) >= 5 && msg.IsVideoKeySeqHeader() {
		// Never flush a held GOP under a different decoder configuration.
		if len(s.gop) > 0 {
			oldCodec, oldSPS, oldPPS, oldVPS, valid := parseVideoSeq(s.videoSeq)
			if !valid {
				oldCodec, oldSPS, oldPPS, oldVPS = s.codec, s.sps, s.pps, s.vps
			}
			codec, sps, pps, vps, ok := parseVideoSeq(msg)
			if !ok {
				return true
			}
			if oldCodec != codec || !bytesEqual(oldSPS, sps) || !bytesEqual(oldPPS, pps) || !bytesEqual(oldVPS, vps) {
				s.gop = nil
				s.heldAt, s.anchor = time.Time{}, time.Time{}
				s.anchorDTS, s.videoStep = 0, 0
				s.hasDts = false
			}
		}
		s.videoSeq = msg
		return true
	}
	if af, ok := parseAudio(msg); ok && af.isConfig {
		s.audioSeq = msg
		return true
	}
	return false
}
func (s *recSession) remember(msg base.RtmpMsg) {
	if s.rememberConfig(msg) {
		return
	}
	if isVideoKey(msg) {
		s.heldAt = s.captureTime()
		s.gop = []base.RtmpMsg{msg}
		return
	}
	if msg.Header.MsgTypeId != base.RtmpTypeIdVideo && msg.Header.MsgTypeId != base.RtmpTypeIdAudio {
		return
	}
	s.gop = append(s.gop, msg)
	if len(s.gop) > groupGOPLimit {
		s.gop = s.gop[len(s.gop)-groupGOPLimit:]
	}
}

func (s *recSession) apply(msg base.RtmpMsg) {
	if s.mux != nil && !s.obs.Owns() {
		s.closeSegment()
		s.obs.Mark("paused", "superseded")
		return
	}
	if codec, sps, pps, vps, ok := parseVideoSeq(msg); ok {
		if s.codec != "" && (codec != s.codec || !bytesEqual(s.sps, sps) || !bytesEqual(s.pps, pps) || !bytesEqual(s.vps, vps)) {
			s.closeSegment()
			s.videoStep = 0
		}
		if s.codec == "" && !s.requireAudio && (s.group == nil || s.writing.Load()) {
			s.obs.Mark("waiting_keyframe", "")
		}
		if s.routeLog != nil && s.codec == "" {
			s.routeLog.Info("recording waiting for random access", "state", "waiting_keyframe", "codec", codec)
		}
		s.codec, s.sps, s.pps, s.vps = codec, sps, pps, vps
		return
	}
	if s.audio && s.raw == nil {
		if af, ok := parseAudio(msg); ok {
			if af.isConfig {
				if s.audioTrack != 0 && (s.audioTrackCodec != af.codec || !bytesEqual(s.audioTrackConfig, af.config)) {
					s.closeSegment()
				}
				s.leadingAudio = base.RtmpMsg{}
				s.aacConfig = af.config
				return
			}
			s.writeAudio(msg, af)
			return
		}
	}
	if s.sps == nil || s.codec == "" || msg.Header.MsgTypeId != base.RtmpTypeIdVideo {
		return
	}
	unit, ok := decodeUnit(s.codec, msg)
	if !ok {
		if isVideoKey(msg) {
			s.closeSegment()
			s.videoStep = 0
			slog.Warn("recording rejected invalid random access unit", "camera_id", s.cameraID)
		}
		return
	}
	nals, dts, pts, key := unit.nals, unit.dts, unit.pts, unit.key
	// Track the preceding duration from the next DTS, not the next PTS (which
	// can go backwards with B frames). A DTS reset is a new timeline.
	if !s.hasDts && !s.anchor.IsZero() {
		offset := pts - dts
		dts = extendClock(msg.Dts(), s.lastDts)
		pts = dts + offset
	}
	if s.hasDts {
		offset := pts - dts
		dts = extendClock(msg.Dts(), s.lastDts)
		pts = dts + offset
		if dts < s.lastDts {
			s.closeSegment()
			s.anchor = time.Time{}
			s.pendingGap = "timestamp_regression"
			s.obs.Mark("gap", s.pendingGap)
			s.videoStep = 0
		} else if delta := dts - s.lastDts; delta > 0 {
			if err := s.mux.SetLastVideoSampleDuration(s.videoTrack, delta); err != nil {
				s.writeErr = err
				slog.Error("group recorder failed to finalize video duration", "camera_id", s.cameraID, "error", err)
				return
			}
			s.tailKnown = true
			s.videoStep = delta
		}
	}
	if s.mux != nil && (s.pendingCut || (s.segDur > 0 && dts-s.rawStart >= s.segDur)) && key {
		s.closeSegment()
	}
	if s.mux == nil {
		if !key {
			return
		}
		if s.anchor.IsZero() || dts < s.anchorDTS {
			s.anchor = s.captureTime()
			s.anchorDTS = dts
		}
		s.rawStart = dts
		if err := s.openSegment(); err != nil {
			s.writeErr = err
			slog.Error("group recorder failed to open segment", "camera_id", s.cameraID, "error", err)
			return
		}
	}
	if err := s.mux.WriteTimedVideoAccessUnit(s.videoTrack, nals, dts, pts, s.videoStep); err != nil {
		s.writeErr = err
		slog.Error("group recorder failed to write video", "camera_id", s.cameraID, "error", err)
		return
	}
	if s.frames == 0 {
		if s.liveQueue == nil {
			s.obs.Mark("media_ready", "")
		}
		s.obs.Mark("writing", "")
	}
	if s.frames == 0 && s.routeLog != nil {
		s.routeLog.Info("first video sample written", "state", "writing")
	}
	s.tailKnown = false
	s.hasDts, s.lastDts = true, dts
	s.frames++
	if s.frames == 1 && len(s.leadingAudio.Payload) > 0 {
		audio := s.leadingAudio
		s.leadingAudio = base.RtmpMsg{}
		if audio.Dts() == msg.Dts() {
			if af, ok := parseAudio(audio); ok {
				s.writeAudio(audio, af)
			}
		}
	}
	if s.mux != nil && !s.pendingCut && time.Since(s.segStart) >= s.segDur {
		s.pendingCut = true
	}
}

func (s *recSession) writeAudio(msg base.RtmpMsg, af audioFrame) {
	if len(af.frame) == 0 {
		return
	}
	cfg := af.config
	if af.codec == "aac" {
		cfg = s.aacConfig
		if len(cfg) == 0 {
			return
		}
	}
	if s.audioTrack != 0 && (s.audioTrackCodec != af.codec || !bytesEqual(s.audioTrackConfig, cfg)) {
		// An MP4 track's sample description cannot change mid-segment.
		s.closeSegment()
	}
	if s.audioOnly && s.mux == nil {
		s.codec = af.codec
		if err := s.openSegment(); err != nil {
			slog.Error("audio recording open failed", "error", err)
			return
		}
	}
	if s.mux == nil {
		// An audio packet may open the admission gate just before the IDR
		// at the same DTS. Never carry earlier audio into a later GOP.
		if s.requireAudio {
			s.leadingAudio = msg
		}
		return
	}
	if s.audioTrack == 0 {
		id, err := s.mux.AddAudioTrack(af.codec, cfg)
		if err != nil {
			s.writeErr = err
			slog.Error("group recorder failed to add audio track", "camera_id", s.cameraID, "error", err)
			return
		}
		s.audioTrack = id
		s.audioTrackCodec = af.codec
		s.audioTrackConfig = cfg
		if af.codec == "aac" {
			// Keep fractional milliseconds across rotations of the same clock.
			next := newAACSampleClock(cfg)
			if next.rate != s.aacClock.rate || next.samples != s.aacClock.samples {
				s.aacClock = next
			}
			if s.aacClock.rate == 0 {
				slog.Warn("group recorder using legacy timing for unverified AAC configuration", "camera_id", s.cameraID)
			}
		}
	}
	dts := time.Duration(msg.Dts()) * time.Millisecond
	if s.hasDts {
		dts = extendClock(msg.Dts(), s.lastDts)
	}
	duration := audioDuration(af)
	if af.codec == "aac" && s.aacClock.rate != 0 {
		duration = s.aacClock.next()
	}
	if err := s.mux.WriteSourceAudio(s.audioTrack, af.frame, dts, duration, msg.Audio); err != nil {
		if errors.Is(err, audiopipe.ErrDiscontinuity) {
			s.breakAudio("audio_discontinuity")
			return
		}
		s.writeErr = err
		slog.Error("group recorder failed to write audio", "camera_id", s.cameraID, "error", err)
	} else {
		if s.audioSamples == 0 {
			s.obs.Mark("audio", s.mux.OutputAudioCodec(s.audioTrackCodec))
		}
		s.audioSamples++
	}
	if s.audioOnly {
		s.frames++
		if time.Since(s.segStart) >= s.segDur {
			s.closeSegment()
		}
	}
}

func (s *recSession) openSegment() (retErr error) {
	_, span := observability.StartBusinessSpan(observability.DetachedContext(s.traceCtx), "recording.segment.open",
		attribute.String("nvr.camera.id", s.cameraID),
		attribute.String("nvr.stream.id", streamIDOrCameraID(s.streamID, s.cameraID)),
		attribute.String("nvr.recording.format", s.codec),
	)
	defer func() { observability.EndBusinessSpan(span, retErr) }()
	source, e := sourceForTask(s.obs, s.db, s.cameraID, s.streamID, s.derived)
	if e != nil {
		return e
	}
	if !s.obs.Admit() {
		s.obs.Mark("paused", "superseded")
		return errors.New("writer superseded")
	}
	s.source = source
	if source != nil && s.voip {
		source.Purpose = "voip"
	}
	tempPath, finalPath, err := s.store.CreateSegment(s.cameraID, s.codec)
	if err != nil {
		return err
	}
	m := muxer.NewRecordingMuxer(tempPath)
	var trackID int
	if s.audioOnly {
		// The index describes the stored codec. Admission uses the input.
		s.codec = m.OutputAudioCodec(s.codec)
	} else if s.codec == string(model.FormatH265) {
		trackID, err = m.AddH265Track(s.vps, s.sps, s.pps)
	} else {
		trackID, err = m.AddH264Track(s.sps, s.pps)
	}
	if err != nil {
		os.Remove(tempPath)
		return err
	}
	s.mux = m
	s.videoTrack = trackID
	s.audioTrack = 0
	s.tempPath = tempPath
	s.finalPath = finalPath
	s.segStart = time.Now()
	s.captureStart = s.captureTime()
	if !s.audioOnly && !s.anchor.IsZero() {
		s.captureStart = s.anchor.Add(s.rawStart - s.anchorDTS)
	}
	s.frames = 0
	s.pendingCut = false
	s.hasDts = false
	return nil
}

func (s *recSession) closeSegment() {
	s.leadingAudio = base.RtmpMsg{}
	if s.mux == nil {
		return
	}
	streamID := streamIDOrCameraID(s.streamID, s.cameraID)
	baseCtx := observability.DetachedContext(s.traceCtx)
	_, span := observability.StartBusinessSpan(baseCtx, "recording.segment.finalize",
		attribute.String("nvr.camera.id", s.cameraID),
		attribute.String("nvr.stream.id", streamID),
		attribute.String("nvr.recording.format", s.codec),
		attribute.Int("nvr.recording.frame_count", s.frames),
	)
	var finalizeErr error
	defer func() { observability.EndBusinessSpan(span, finalizeErr) }()
	frames := s.frames
	rawPending := s.raw != nil && s.raw.hasData()
	if rawPending {
		s.audioSamples++
	}
	missingAudio := s.requireAudio && s.audioSamples == 0
	if s.audio && s.audioSamples == 0 && !s.requireAudio {
		s.obs.Mark("audio", "video_only")
	}
	if s.audio && s.audioSamples == 0 && s.routeLog != nil {
		s.routeLog.Warn("no audio samples in segment", "audio", "unknown", "required", s.requireAudio)
	}
	s.audioSamples = 0
	tempPath := s.tempPath
	finalPath := s.finalPath
	start := s.captureStart
	if start.IsZero() {
		start = s.segStart
	}
	codec := s.codec
	if err := s.mux.Close(); err != nil {
		finalizeErr = err
		s.writeErr = err
		slog.Default().ErrorContext(baseCtx, "group recorder failed to close segment", "camera_id", s.cameraID, "error", err)
		os.Remove(tempPath)
		s.resetSegment()
		return
	}
	duration := s.mux.IndexDuration()
	if s.source != nil {
		s.source.TailEstimated = !s.audioOnly && !s.tailKnown
		if !s.audioOnly {
			s.source.Clock = "mapped_dts"
		}
		snapshotTracks(s.source, s.mux, rawPending)
	}
	if rawPending {
		s.obs.Mark("audio", "g726")
		if err := s.raw.commit(tempPath, s.rawStart, true); err != nil {
			finalizeErr = err
			s.writeErr = err
			slog.Error("private audio archive failed", "error", err)
			os.Remove(tempPath)
			s.resetSegment()
			return
		}
	}
	s.resetSegment()
	if missingAudio {
		s.obs.Mark("gap", "required_audio_missing")
		s.writeErr = errors.New("required audio absent from segment")
		slog.Error("recording rejected", "camera_id", s.cameraID, "reason", s.writeErr)
		os.Remove(tempPath)
		return
	}
	if frames == 0 {
		os.Remove(tempPath)
		return
	}
	rec := segmentMetadata(s.cameraID, streamID, finalPath, model.Format(codec), start, frames)
	rec.Source = s.source
	rec.GapReason = s.pendingGap
	rec.Duration = duration.Seconds()
	rec.EndedAt = start.Add(duration)
	if err := commitSegment(baseCtx, s.store, s.db, s.bus, tempPath, rec); err != nil {
		markCommitError(s.obs, rec.FilePath)
		finalizeErr = err
		s.writeErr = err
		slog.Default().ErrorContext(baseCtx, "group recorder failed to commit segment", "camera_id", s.cameraID, "error", err)
		return
	}
	s.pendingGap = ""
	if s.db != nil {
		s.obs.Mark("indexed", rec.ID)
		if s.routeLog == nil {
			return
		}
		s.routeLog.Info("recording published and indexed", "state", "indexed", "recording_id", rec.ID, "frames", frames)
	}

}

func (s *recSession) resetSegment() {
	s.mux = nil
	s.videoTrack = 0
	s.audioTrack = 0
	s.audioTrackCodec = ""
	s.audioTrackConfig = nil
	s.tempPath = ""
	s.finalPath = ""
	s.frames = 0
	s.pendingCut = false
	s.hasDts = false
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func audioDuration(af audioFrame) time.Duration {
	if af.codec == "g711" {
		// FLV A-law and mu-law use the 8 kHz mono profile. An adapter
		// with explicit clock metadata overrides the legacy profile.
		rate := uint32(8000)
		if len(af.config) >= 5 && binary.BigEndian.Uint32(af.config[1:]) != 0 {
			rate = binary.BigEndian.Uint32(af.config[1:])
		}
		return time.Duration(len(af.frame)) * time.Second / time.Duration(rate)
	}
	if af.codec == "opus" && len(af.frame) > 0 {
		c := af.frame[0] >> 3
		var us int
		switch {
		case c >= 16:
			us = 2500 << (c & 3)
		case c >= 12:
			us = 10000 << (c & 1)
		default:
			us = []int{10000, 20000, 40000, 60000}[c&3]
		}
		frames := 1
		switch af.frame[0] & 3 {
		case 1, 2:
			frames = 2
		case 3:
			if len(af.frame) < 2 {
				return time.Millisecond
			}
			frames = int(af.frame[1] & 63)
		}
		if frames > 0 && us*frames <= 120000 {
			return time.Duration(us*frames) * time.Microsecond
		}
	}
	return time.Millisecond
}
