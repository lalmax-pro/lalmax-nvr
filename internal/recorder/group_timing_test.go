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
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/httpflv"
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
		testGroupRemux(t, "h265", "libx265", "-x265-params", "pools=none:frame-threads=1:log-level=error:slices=2:b-adapt=0:repeat-headers=0")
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
	input := filepath.Join(dir, "test.flv")
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
		return out
	}
	out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=700:sample_rate=44100",
		"-t", "1", "-c:v", encoder, "-threads", "1", paramsFlag, params,
		"-bf", "2", "-c:a", "aac", "-f", "flv", input).CombinedOutput()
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
	}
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
	expected := videoHashes(input)
	require.Len(t, expected, 25)
	require.Equal(t, expected, videoHashes(output), "remux must preserve decoded display order and all slices")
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
