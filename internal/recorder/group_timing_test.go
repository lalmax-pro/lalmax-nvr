package recorder

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mp4 "github.com/abema/go-mp4"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/httpflv"
	maxlogic "github.com/q191201771/lalmax/logic"
	"github.com/stretchr/testify/require"
)

func TestGroupTimingEnhancedHEVC(t *testing.T) {
	msg := base.RtmpMsg{
		Header:  base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo, TimestampAbs: 100},
		Payload: []byte{0x80 | base.RtmpExPacketTypeCodedFrames, 'h', 'v', 'c', '1', 0xff, 0xff, 0xd8},
	}
	dts, pts, ok := media.RTMPVideoTimes(msg)
	require.True(t, ok)
	require.Equal(t, 100*time.Millisecond, dts)
	require.Equal(t, 60*time.Millisecond, pts)
	msg.Payload = msg.Payload[:5]
	_, _, ok = media.RTMPVideoTimes(msg)
	require.False(t, ok, "short Enhanced header must not panic")
	msg.Payload[0] = 0x80 | base.RtmpExPacketTypeCodedFramesX
	dts, pts, ok = media.RTMPVideoTimes(msg)
	require.True(t, ok)
	require.Equal(t, dts, pts)
}

func TestGroupTimingSignedCTSAndMultiSlice(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	s := &recSession{cameraID: "camera", store: store, segDur: time.Hour, codec: "h264", sps: groupTestSPS, pps: groupTestPPS}
	idr := append(naluAVCC([]byte{0x65, 0x88, 0x80}), naluAVCC([]byte{0x65, 0x88, 0x81})...)
	s.apply(rtmpVideo(100, 0, base.RtmpAvcPacketTypeNalu, true, idr))
	s.apply(rtmpVideo(140, 40, base.RtmpAvcPacketTypeNalu, false, naluAVCC([]byte{0x41, 0x9a})))
	s.apply(rtmpVideo(200, 0xffffd8, base.RtmpAvcPacketTypeNalu, false, naluAVCC([]byte{0x41, 0x9a})))
	require.Equal(t, 3, s.frames)
	path := s.finalPath
	s.closeSegment()

	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	extract := func(box string) mp4.IBox {
		t.Helper()
		path := mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.StrToBoxType(box)}
		boxes, err := mp4.ExtractBoxWithPayload(f, nil, path)
		require.NoError(t, err)
		require.Len(t, boxes, 1)
		return boxes[0].Payload
	}
	require.Equal(t, []uint32{uint32(len(idr)), 6, 6}, extract("stsz").(*mp4.Stsz).EntrySize)
	ctts := extract("ctts").(*mp4.Ctts)
	require.Equal(t, uint8(1), ctts.GetVersion())
	require.Equal(t, []int32{0, 40, -40}, []int32{ctts.Entries[0].SampleOffsetV1, ctts.Entries[1].SampleOffsetV1, ctts.Entries[2].SampleOffsetV1})
	require.Equal(t, []mp4.SttsEntry{{SampleCount: 1, SampleDelta: 40}, {SampleCount: 1, SampleDelta: 60}, {SampleCount: 1, SampleDelta: 60}}, extract("stts").(*mp4.Stts).Entries)
}

func TestGroupTimingAACClock(t *testing.T) {
	for _, tt := range []struct {
		config        []byte
		rate, samples int
	}{
		{[]byte{0x12, 0x10}, 44100, 1024},
		{[]byte{0x11, 0x90}, 48000, 1024},
		{[]byte{0x11, 0x94}, 48000, 960},
	} {
		c := newAACSampleClock(tt.config)
		require.Equal(t, tt.rate, c.rate)
		require.Equal(t, tt.samples, c.samples)
		var sum time.Duration
		for range 10_000 {
			sum += c.next()
		}
		require.Equal(t, time.Duration(10_000*tt.samples*1000/tt.rate)*time.Millisecond, sum)
	}
	invalid := newAACSampleClock([]byte{0x12})
	require.Zero(t, invalid.rate)
}

func TestGroupTimingRemuxDecodesRealVideoAndAAC(t *testing.T) {
	t.Run("h264", func(t *testing.T) {
		testGroupRemux(t, "h264", "libx264", "-x264-params", "slices=2:b-adapt=0")
	})
	t.Run("h265", func(t *testing.T) {
		// Multiple x265 slices require WPP; pools=none disables it even with slices=2.
		testGroupRemux(t, "h265", "libx265", "-x265-params", "pools=2:wpp=1:frame-threads=1:log-level=error:slices=2:b-adapt=0:repeat-headers=0")
	})
}

func testGroupRemux(t *testing.T, codec, encoder, paramsFlag, params string) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("real encoded fixture requires ffmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	encoders, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-encoders").CombinedOutput()
	require.NoError(t, err)
	if !strings.Contains(string(encoders), encoder+" ") {
		t.Skipf("real encoded fixture requires %s", encoder)
	}
	dir := t.TempDir()
	// Decode the same encoded packets from an independent container: some
	// FFmpeg versions return only 23 of 25 pictures for Enhanced FLV HEVC.
	// Keep FLV as the actual recorder input and check every output picture.
	input := filepath.Join(dir, "test.flv")
	reference := filepath.Join(dir, "reference.mp4")
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
		return out
	}
	out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=700:sample_rate=44100",
		"-t", "1", "-c:v", encoder, "-threads", "1", paramsFlag, params,
		"-bf", "2", "-c:a", "aac", "-flags", "+global_header", "-map", "0:v:0", "-map", "1:a:0",
		"-f", "tee", "[f=flv]"+input+"|[f=mp4]"+reference).CombinedOutput()
	if err != nil && codec == "h265" && strings.Contains(string(out), "Video codec hevc not compatible with flv") {
		t.Skip("this ffmpeg lacks Enhanced FLV HEVC output")
	}
	require.NoError(t, err, "%s", out)
	tags, err := httpflv.ReadAllTagsFromFlvFile(input)
	require.NoError(t, err)
	store, err := storage.NewManager(dir)
	require.NoError(t, err)
	sink := make(recordingSink, 1)
	s := &recSession{db: sink, cameraID: "test", streamID: "source", store: store, segDur: time.Hour, audio: true}
	// Exercise the separate frame subscription path with the same real payloads.
	groups := maxlogic.GetGroupManagerInstance()
	key := maxlogic.NewStreamKey("live", "fixture-"+codec)
	group, created := groups.GetOrCreateGroup(key, "fixture-"+codec, nil, 1, 256)
	require.True(t, created)
	defer func() { group.OnStop(); groups.RemoveGroupIfMatch(key, group) }()
	adapter, err := (&media.EmbeddedLalmax{}).SubscribeFrames(ctx, media.SubscribeFramesRequest{StreamID: key.StreamName, AppName: "live", VideoAccessUnits: true})
	require.NoError(t, err)
	defer adapter.Close()
	inputSub := &hxSub{ch: make(chan media.MediaFrame, 256), errc: make(chan error)}
	variedCTS, multiSlice := false, false
	var firstOffset time.Duration
	for _, tag := range tags {
		msg := base.RtmpMsg{
			Header:  base.RtmpHeader{MsgTypeId: tag.Header.Type, TimestampAbs: tag.Header.Timestamp, MsgLen: tag.Header.DataSize},
			Payload: tag.Payload(),
		}
		if nals, ok := videoNALUs(msg); ok {
			dts, pts, ok := media.RTMPVideoTimes(msg)
			require.True(t, ok)
			if s.frames == 0 {
				firstOffset = pts - dts
			}
			variedCTS = variedCTS || pts-dts != firstOffset
			slices := 0
			for _, nal := range nals {
				if _, vcl := isVCL(codec, nal); vcl {
					slices++
				}
			}
			multiSlice = multiSlice || slices > 1
		}
		s.apply(msg)
		if msg.Header.MsgTypeId != 8 && msg.Header.MsgTypeId != 9 {
			continue
		}
		n := 1
		if msg.Header.MsgTypeId == 9 {
			if msg.IsVideoKeySeqHeader() {
				n = 2
				if codec == "h265" {
					n = 3
				}
			} else if _, _, ok := media.RTMPVideoTimes(msg); !ok {
				continue
			}
		}
		adapter.(interface{ OnMsg(base.RtmpMsg) }).OnMsg(msg)
		for i := 0; i < n; i++ {
			select {
			case f := <-adapter.Frames():
				require.False(t, f.GapBefore)
				inputSub.ch <- f
			case <-ctx.Done():
				t.Fatal("adapter missing media")
			}
		}
	}
	close(inputSub.ch)
	require.True(t, variedCTS, "fixture must have presentation reordering")
	require.True(t, multiSlice, "fixture must have multiple slices per picture")
	require.Equal(t, 25, s.frames)
	require.NotZero(t, s.audioTrack)
	output := s.finalPath
	s.closeSegment()

	run("-v", "error", "-xerror", "-i", output, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
	videoHashes := func(name string) []string {
		raw := run("-v", "error", "-threads", "1", "-xerror", "-i", name, "-map", "0:v:0", "-fps_mode", "passthrough", "-f", "framemd5", "-")
		var hashes []string
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "0,") {
				continue
			}
			hashes = append(hashes, strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:]))
		}
		return hashes
	}
	rec := <-sink
	require.Equal(t, "source", rec.StreamID)
	require.Equal(t, "test", rec.CameraID)
	require.Equal(t, 25, rec.FrameCount)
	require.InDelta(t, 1, rec.Duration, 0.001)
	require.Equal(t, time.Second, rec.EndedAt.Sub(rec.StartedAt))
	expected := videoHashes(reference)
	require.Len(t, expected, 25)
	require.Equal(t, expected, videoHashes(output), "remux must preserve decoded display order and all slices")
	src := func(context.Context) (media.FrameSubscription, error) { return inputSub, nil }
	db, err := storage.New(filepath.Join(dir, "frames.db"))
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "frames", "frames", "rtsp", codec, "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "frames", key.StreamName))
	var consume func(context.Context) (error, bool)
	if codec == "h265" {
		consume = NewH265Recorder(H265Config{CameraID: "frames", StreamID: key.StreamName, DB: db, FrameSource: src, AudioEnabled: true, RequireAudio: true, RingBufCap: 256}, store).connectAndRecordFrames
	} else {
		consume = NewH264Recorder(H264Config{CameraID: "frames", StreamID: key.StreamName, DB: db, FrameSource: src, AudioEnabled: true, RequireAudio: true, RingBufCap: 256}, store).connectAndRecordFrames
	}
	end, connected := consume(ctx)
	require.True(t, connected)
	require.ErrorContains(t, end, "subscription ended")
	rows, e := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "frames", StreamID: key.StreamName})
	require.NoError(t, e)
	require.Len(t, rows, 1)
	via := rows[0]
	require.Equal(t, 25, via.FrameCount)
	require.InDelta(t, 1, via.Duration, 0.001)
	require.True(t, via.Source.AudioClock.Valid)
	require.Equal(t, expected, videoHashes(via.FilePath))
	hashes := func(name string) string {
		raw, e := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a:0", "-show_packets", "-show_data_hash", "sha256", "-show_entries", "packet=data_hash", "-of", "csv=p=0", name).Output()
		require.NoError(t, e)
		require.Contains(t, string(raw), "SHA256:")
		return string(raw)
	}
	require.Equal(t, hashes(input), hashes(via.FilePath), "all AAC payloads preserved")
	run("-v", "error", "-xerror", "-i", via.FilePath, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
}

func TestGroupTimingRotationDoesNotReplayWrittenGOP(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	s := &recSession{cameraID: "camera", store: store, segDur: time.Hour, codec: "h264", sps: groupTestSPS, pps: groupTestPPS}
	s.writing.Store(true)
	idr := naluAVCC([]byte{0x65, 0x88, 0x80})
	inter := naluAVCC([]byte{0x41, 0x9a})
	s.handle(rtmpVideo(0, 0, base.RtmpAvcPacketTypeNalu, true, idr))
	s.handle(rtmpVideo(40, 0, base.RtmpAvcPacketTypeNalu, false, inter))
	require.Equal(t, 2, s.frames)
	s.rotate.Store(true)
	s.handle(rtmpVideo(80, 0, base.RtmpAvcPacketTypeNalu, false, inter))
	require.Nil(t, s.mux, "the previous segment's keyframe must not be replayed")
	s.handle(rtmpVideo(120, 0, base.RtmpAvcPacketTypeNalu, true, idr))
	require.Equal(t, 1, s.frames)
	s.closeSegment()
}

func TestGroupTimingAudioDescriptionChangeWaitsForKeyframe(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	s := &recSession{cameraID: "camera", store: store, segDur: time.Hour, codec: "h264", sps: groupTestSPS, pps: groupTestPPS, audio: true}
	idr := naluAVCC([]byte{0x65, 0x88, 0x80})
	send := func(ts uint32, payload ...byte) {
		s.apply(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, TimestampAbs: ts}, Payload: payload})
	}
	s.apply(rtmpVideo(0, 0, base.RtmpAvcPacketTypeNalu, true, idr))
	send(0, 0xaf, 0, 0x12, 0x10)
	send(23, 0xaf, 1, 0x99)
	require.Equal(t, "aac", s.audioTrackCodec)
	send(40, base.RtmpSoundFormatG711A<<4, 0xd5)
	require.Nil(t, s.mux, "new payload is not written to the old AAC track")
	s.apply(rtmpVideo(80, 0, base.RtmpAvcPacketTypeNalu, true, idr))
	send(80, base.RtmpSoundFormatG711A<<4, 0xd5)
	require.Equal(t, "g711", s.audioTrackCodec)
	s.closeSegment()
}

func TestIssue259AACMono(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	sink := make(recordingSink, 1)
	s := &recSession{cameraID: "aac", audio: true, audioOnly: true, store: store, db: sink, segDur: time.Hour}
	send := func(ts uint32, data []byte) {
		s.apply(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, TimestampAbs: ts}, Payload: data})
	}
	send(0, []byte{0xaf, 0, 0x11, 0x88})
	for i := 0; i < 3000; i++ {
		send(uint32(i*1024*1000/48000), []byte{0xaf, 1, 1, 2, 3})
	}
	s.closeSegment()
	require.NoError(t, s.writeErr)
	select {
	case rec := <-sink:
		require.Equal(t, 3000, rec.FrameCount)
		require.Equal(t, 64.0, rec.Duration)
	default:
		t.Fatal("no audio index")
	}
}

func TestIssue259FrameAudioClocks(t *testing.T) {
	for _, tc := range []struct {
		rate int
		asc  []byte
	}{{44100, []byte{0x12, 0x10}}, {48000, []byte{0x11, 0x90}}} {
		var a frameAudioState
		var total time.Duration
		for i := 0; i < 3000; i++ {
			if i%100 == 0 {
				require.Zero(t, a.prepare(media.MediaFrame{Codec: "aac", Data: tc.asc, IsSeqHeader: true}))
			}
			total += a.prepare(media.MediaFrame{Codec: "aac", Data: []byte{1}})
		}
		require.Equal(t, (3000 * 1024 * time.Second / time.Duration(tc.rate)).Truncate(time.Millisecond), total)
	}
	for _, codec := range []string{"g711a", "g711u"} {
		var a frameAudioState
		require.Equal(t, 20*time.Millisecond, a.prepare(media.MediaFrame{Codec: codec, Data: make([]byte, 160)}))
		require.Equal(t, codec == "g711u", a.g711MULaw)
	}
	var a frameAudioState
	require.Zero(t, a.prepare(media.MediaFrame{Codec: "aac", Data: []byte{1}}))
	require.Equal(t, 2500*time.Microsecond, a.prepare(media.MediaFrame{Codec: "opus", Data: []byte{0x80, 1}}))
	require.Equal(t, 20*time.Millisecond, a.prepare(media.MediaFrame{Codec: "opus", Data: []byte{0xf8, 1}}))
}

func TestIssue259HeldConfig(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	fixture := func(size string) []base.RtmpMsg {
		path := filepath.Join(t.TempDir(), "v.flv")
		out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=25", "-frames:v", "3", "-threads", "1", "-c:v", "libx264", "-bf", "0", path).CombinedOutput()
		require.NoError(t, err, "%s", out)
		tags, err := httpflv.ReadAllTagsFromFlvFile(path)
		require.NoError(t, err)
		var msgs []base.RtmpMsg
		for _, tag := range tags {
			if tag.Header.Type == base.RtmpTypeIdVideo && tag.Payload()[1] <= 1 {
				msgs = append(msgs, packet(tag.Header.Type, tag.Header.Timestamp, tag.Payload()))
			}
		}
		require.Len(t, msgs, 4)
		return msgs
	}
	old := fixture("192x128")
	for _, size := range []string{"320x240", "192x128"} {
		t.Run(size, func(t *testing.T) {
			next := fixture(size)
			s, sink := queueFixture(t)
			s.audio, s.requireAudio = true, true
			for _, m := range old {
				s.handle(m)
			}
			for i, m := range next {
				m.Header.TimestampAbs += 120
				s.handle(m)
				if i == 0 {
					s.handle(packet(8, 120, []byte{0x70, 1, 2, 3, 4, 5, 6, 7, 8}))
				}
			}
			s.closeSegment()
			require.Len(t, sink, 1)
			rec := <-sink
			out, err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-err_detect", "explode", "-i", rec.FilePath, "-map", "0:v:0", "-f", "framemd5", "-").CombinedOutput()
			require.NoError(t, err, "%s", out)
			want := 3
			if size == "192x128" {
				want = 6
			}
			require.Equal(t, want, rec.FrameCount)
			require.Equal(t, want, strings.Count(string(out), "\n0,"))
		})
	}
}
