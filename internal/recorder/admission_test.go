package recorder

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestStrictAudioAdmission(t *testing.T) {
	desc := &description.Session{}
	check := func(required bool) error { return admitRTSPAudio(desc, required, "", "", nil, nil, nil, nil) }
	require.ErrorContains(t, check(true), "no audio advertised")
	require.NoError(t, check(false))
	desc.Medias = []*description.Media{{Type: description.MediaTypeAudio}}
	require.ErrorContains(t, check(true), "unavailable")
	pcm := &format.G711{SampleRate: 8000, ChannelCount: 1}
	require.NoError(t, admitRTSPAudio(desc, true, "pcma", "g711", nil, nil, pcm, nil))
	require.Error(t, admitRTSPAudio(desc, true, "pcmu", "g711", nil, nil, pcm, nil))
	pcm.ChannelCount = 2
	require.Error(t, admitRTSPAudio(desc, true, "", "g711", nil, nil, pcm, nil))
	for _, strict := range []bool{false, true} {
		store := newHXStore(t)
		a := NewH264Recorder(H264Config{CameraID: "a", AudioEnabled: true, RequireAudio: strict}, store)
		hxFeedH264(a, testSPS, testPPS, testIDR)
		require.NotNil(t, a.muxer)
		a.closeCurrentSegment()
		b := NewH265Recorder(H265Config{CameraID: "b", AudioEnabled: true, RequireAudio: strict}, store)
		hxFeedH265(b, testVPS265, testSPS265, testPPS265, hx265CRA)
		require.NotNil(t, b.muxer)
		b.closeCurrentSegment()
		_, closed := store.stats()
		if strict {
			require.Zero(t, closed)
		} else {
			require.Equal(t, 2, closed)
		}
	}
}
func TestPinnedRoutes(t *testing.T) {
	for _, video := range []string{"h264", "h265"} {
		for _, audio := range []string{"aac", "opus", "pcma", "pcmu", "G726-16", "G726-24", "G726-32", "G726-40", "AAL2-G726-16", "AAL2-G726-24", "AAL2-G726-32", "AAL2-G726-40", "bogus"} {
			for _, route := range []string{"auto", "rtmp", "flv", "fmp4", "rtsp"} {
				p := config.RecordingProfile{Route: route, Video: video, Audio: audio}
				valid := audio == "aac" || ((audio == "pcma" || audio == "pcmu") && route != "fmp4") || (audio == "opus" && route != "rtsp" && route != "fmp4") || (strings.Contains(audio, "G726-") && route == "rtsp")
				require.Equal(t, valid, p.Valid(), "%+v", p)
				require.Equal(t, valid && route != "fmp4", p.ValidFor(config.RecordingLegacy), "%+v", p)
				require.NotContains(t, config.RecordingLegacy.Routes(route, audio), "fmp4")
				require.False(t, p.ValidFor("unknown"))
				if p.Valid() && route != "rtsp" {
					routes := config.RecordingV4.Routes(route, audio)
					require.NotEmpty(t, routes)
					if audio != "aac" {
						require.NotContains(t, routes, "fmp4")
					}
					require.NotContains(t, routes, "rtsp")
				}
			}
		}
	}
	g := pullGate{s: &recSession{audio: true, requireAudio: true}, expectedAudio: "pcma", started: time.Now()}
	require.ErrorContains(t, g.accept(packet(8, 0, []byte{0x80, 0x23})), "profile")
	raw := &g726Source{}
	raw.segment.Header.Bits = 4
	require.NoError(t, admitRTSPAudio(nil, true, "G726-32", "", nil, raw, nil, nil))
	require.Error(t, admitRTSPAudio(nil, true, "AAL2-G726-32", "", nil, raw, nil, nil))
}
func TestStrictFirstFrame(t *testing.T) {
	st := newTestManager(t)
	st.VerifyRecordingStart = true
	temp, final, err := st.CreateSegment("cam", "h264")
	require.NoError(t, err)
	rec := segmentMetadata("cam", "cam", final, model.FormatH264, time.Now(), 1)
	require.NoError(t, os.WriteFile(temp, []byte("not a frame"), 0600))
	require.Error(t, commitSegment(context.Background(), st, nil, nil, temp, rec))
	require.NoFileExists(t, final)
	require.NoError(t, exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128", "-frames:v", "1", "-c:v", "libx264", "-f", "mp4", temp).Run())
	valid, err := os.ReadFile(temp)
	require.NoError(t, err)
	corrupt := bytes.Clone(valid)
	start := bytes.Index(corrupt, []byte("mdat"))
	end := bytes.Index(corrupt, []byte("moov"))
	require.Positive(t, start)
	require.Greater(t, end, start+8)
	clear(corrupt[start+4 : end-4])
	require.NoError(t, os.WriteFile(temp, corrupt, 0600))
	require.Error(t, commitSegment(context.Background(), st, nil, nil, temp, rec))
	require.NoFileExists(t, final)
	require.NoError(t, os.WriteFile(temp, valid, 0600))
	require.NoError(t, commitSegment(context.Background(), st, nil, nil, temp, rec))
	require.FileExists(t, final)
}
func TestObservationRetirement(t *testing.T) {
	st := newTestManager(t)
	a := beginWriter(st, "cam", "s", "rtmp")
	a.Mark("gap", "overflow")
	b := beginWriter(st, "cam", "s", "flv")
	b.Mark("waiting_keyframe", "")
	require.Equal(t, "waiting_keyframe", st.RecordingProgress("cam", "s").Phase)
	b.Mark("writing", "")
	a.Mark("indexed", "obsolete")
	require.Empty(t, st.RecordingProgress("cam", "s").FirstIndexed)
	b.Mark("indexed", "first")
	b.Mark("indexed", "second")
	b.Mark("audio", "aac")
	a.Mark("stopped", "")
	row := st.RecordingProgress("cam", "s")
	require.Equal(t, "first", row.FirstIndexed)
	require.Equal(t, "overflow", row.LastGap)
	require.Equal(t, "writing", row.Phase)
	require.Equal(t, "aac", row.Audio)
	require.Nil(t, st.RecordingProgress("cam", "old"))
}
func TestLossBarrier(t *testing.T) {
	r := NewH264Recorder(H264Config{CameraID: "a"}, newHXStore(t))
	r.frameCh = make(chan videoQueuedFrame, 1)
	r.enqueueVideo(videoQueuedFrame{})
	r.enqueueVideo(videoQueuedFrame{})
	require.False(t, (<-r.frameCh).discontinuity)
	r.enqueueVideo(videoQueuedFrame{})
	require.True(t, (<-r.frameCh).discontinuity)
	r.enqueueVideo(videoQueuedFrame{})
	require.False(t, (<-r.frameCh).discontinuity)
}

func TestEmbeddedAudioGate(t *testing.T) {
	st := newTestManager(t)
	s := &recSession{cameraID: "audio", streamID: "s", obs: beginWriter(st, "audio", "s", "embedded"), store: st, segDur: time.Hour, codec: "h264", sps: groupTestSPS, pps: groupTestPPS, audio: true, requireAudio: true}
	s.writing.Store(true)
	key := rtmpVideo(0, 0, 1, true, naluAVCC([]byte{0x65, 0x88, 0x80}))
	s.handle(key)
	require.Nil(t, s.mux)
	s.handle(packet(8, 0, []byte{0xaf, 0, 0x11, 0x90}))
	require.Nil(t, s.mux)
	s.handle(packet(8, 0, []byte{0xaf, 1, 0x23, 0x12}))
	require.NotNil(t, s.mux)
	require.Equal(t, 1, s.frames)
	require.Equal(t, 1, s.audioSamples)
	s.lastSound = time.Now().Add(-4 * time.Second)
	s.handle(key)
	require.Nil(t, s.mux)
	require.Equal(t, "audio_stalled", st.RecordingProgress("audio", "s").LastGap)
	s.handle(packet(8, 1, []byte{0x20, 1}))
	require.Nil(t, s.mux)
	require.Equal(t, "unsupported_audio", st.RecordingProgress("audio", "s").LastGap)
}

func TestIssue259AudioGapRecovery(t *testing.T) {
	s, sink := queueFixture(t)
	s.audio, s.requireAudio = true, true
	start := time.Now()
	feed := func(ms uint32, video bool) {
		msg := packet(8, ms, []byte{0x70, 1, 2, 3, 4, 5, 6, 7, 8})
		if video {
			msg = queueFrame(ms, true)
		}
		s.consume(queuedMedia{msg: msg, received: start.Add(time.Duration(ms) * time.Millisecond), writing: true})
	}
	feed(0, true)
	feed(0, false)
	// No video callback occurs during the interruption. The next audio packet
	// must not overwrite the prior timestamp before the gap is detected.
	feed(4000, false)
	feed(4040, true)
	feed(4040, false)
	s.closeSegment()
	require.Len(t, sink, 2)
	first, second := <-sink, <-sink
	require.Less(t, first.Duration, 1.0)
	require.Equal(t, "audio_stalled", second.GapReason)
	require.True(t, second.StartedAt.Equal(start.Add(4040*time.Millisecond)))
}
