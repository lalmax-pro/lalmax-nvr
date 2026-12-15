package recorder

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/rtmp"
	fm "github.com/q191201771/lalmax/fmp4/muxer"
	"github.com/stretchr/testify/require"
)

func TestExternalRecordingMatrix(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required")
	}
	for _, tc := range []struct{ protocol, codec, encoder, rate string }{
		{"rtmp", "h265", "libx265", "48000"}, {"flv", "h265", "libx265", "44100"}, {"lalmax", "h265", "libx265", "44100"}, {"lalmax", "h264", "libx264", "44100"}, {"rtmp", "h264", "libx264", "48000"}, {"flv", "h264", "libx264", "44100"}, {"fmp4", "h264", "libx264", "48000"}, {"fmp4", "h265", "libx265", "44100"},
	} {
		audios := []string{"aac"}
		if (tc.protocol == "rtmp" || tc.protocol == "flv") && tc.codec == "h264" {
			audios = append(audios, "pcma", "pcmu")
		}
		for _, audio := range audios {
			t.Run(tc.protocol+tc.codec+audio, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				dir := t.TempDir()
				run := func(args ...string) string {
					t.Helper()
					out, err := exec.CommandContext(ctx, ff, append([]string{"-v", "error", "-xerror"}, args...)...).CombinedOutput()
					require.NoError(t, err, string(out))
					return string(out)
				}
				input := filepath.Join(dir, "input")
				args := []string{"-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-f", "lavfi", "-i", "sine=frequency=700:sample_rate=" + tc.rate, "-t", "1", "-c:v", tc.encoder, "-threads", "1", "-bf", "2", "-g", "12", "-c:a", "aac"}
				if audio != "aac" {
					args[len(args)-1] = map[string]string{"pcma": "pcm_alaw", "pcmu": "pcm_mulaw"}[audio]
					args = append(args, "-ar", "8000", "-ac", "1")
				}
				if tc.codec == "h265" {
					args = append(args, "-x265-params", "pools=1:frame-threads=1:slices=2:open-gop=0")
				} else {
					args = append(args, "-x264-params", "slices=2:open-gop=0")
				}
				if tc.protocol != "fmp4" && tc.codec != "h265" {
					args = append(args, "-f", "flv")
				} else {
					args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4")
				}
				run(append(args, input)...)
				data, err := os.ReadFile(input)
				require.NoError(t, err)
				if tc.codec == "h265" && tc.protocol != "fmp4" {
					data = enhancedFixture(t, data)
				}
				if tc.protocol == "lalmax" {
					sink := &fragmentSink{t: t}
					remux := fm.NewRtmp2Fmp4Remuxer(sink)
					err = readFLV(bytes.NewReader(data), func(m base.RtmpMsg) error {
						if m.Header.MsgTypeId == 9 && m.Payload[1] == 2 {
							return nil
						}
						remux.FeedRtmpMessage(m)
						return nil
					})
					require.ErrorIs(t, err, io.EOF)
					remux.FlushLastSegment()
					data = sink.Bytes()
					tc.protocol = "fmp4"
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					for len(data) > 0 {
						n := min(len(data), 1024)
						_, _ = w.Write(data[:n])
						data = data[n:]
						w.(http.Flusher).Flush()
					}
				}))
				defer srv.Close()
				store, err := storage.NewManager(dir)
				require.NoError(t, err)
				s := &recSession{cameraID: "cam", store: store, segDur: time.Hour, audio: true, requireAudio: true}
				store.VerifyRecordingStart = true
				gate := pullGate{s: s, codec: tc.codec, expectedAudio: audio, started: time.Now()}
				url := srv.URL
				if tc.protocol == "rtmp" {
					ln, err := net.Listen("tcp", "127.0.0.1:0")
					require.NoError(t, err)
					defer ln.Close()
					go func() {
						conn, err := ln.Accept()
						if err != nil {
							return
						}
						defer conn.Close()
						session := rtmp.NewServerSession(fixtureObserver{data}, conn)
						_ = session.RunLoop()
					}()
					url = "rtmp://" + ln.Addr().String() + "/live/cam"
				}
				err = consumeInput(ctx, tc.protocol, url, gate.acceptAt)
				require.ErrorIs(t, err, io.EOF)
				require.Equal(t, 25, s.frames)
				require.Positive(t, s.audioSamples)
				path := s.finalPath
				s.closeSegment()
				require.NoError(t, s.writeErr)
				run("-i", path, "-map", "0:v", "-map", "0:a", "-f", "null", "-")
				hashes := func(file string) []string {
					var out []string
					for _, line := range strings.Split(run("-i", file, "-map", "0:v", "-fps_mode", "passthrough", "-f", "framemd5", "-"), "\n") {
						if strings.HasPrefix(line, "0,") {
							out = append(out, line[strings.LastIndex(line, ","):])
						}
					}
					return out
				}
				require.Equal(t, hashes(input), hashes(path))
				audioHash := func(file string) string {
					return run("-i", file, "-map", "0:a", "-c:a", "copy", "-f", "hash", "-hash", "sha256", "-")
				}
				require.Equal(t, audioHash(input), audioHash(path), "audio payloads changed")
				checkTimes(t, path)
			})
		}
	}
}
func TestPullGateRequiredAudio(t *testing.T) {
	s := &recSession{audio: true, requireAudio: true, codec: "h264", sps: groupTestSPS, pps: groupTestPPS}
	g := pullGate{s: s, codec: s.codec, started: time.Now()}
	require.NoError(t, g.accept(rtmpVideo(100, 0, base.RtmpAvcPacketTypeNalu, true, naluAVCC([]byte{0x65, 0x88, 0x80}))))
	require.Nil(t, s.mux)
	require.Len(t, g.pending, 1)
	require.Error(t, g.accept(packet(8, 100, []byte{0x20, 0})))
	g.started = time.Now().Add(-13 * time.Second)
	require.ErrorContains(t, g.accept(packet(8, 101, []byte{0xaf, 1, 2})), "timeout")
	require.Nil(t, s.mux)
}

type fixtureObserver struct{ data []byte }

func (f fixtureObserver) OnRtmpConnect(*rtmp.ServerSession, rtmp.ObjectPairArray) {}
func (f fixtureObserver) OnNewRtmpPubSession(*rtmp.ServerSession) error           { return errInput }
func (f fixtureObserver) OnNewRtmpSubSession(s *rtmp.ServerSession) error {
	err := readFLV(bytes.NewReader(f.data), func(m base.RtmpMsg) error {
		m.Header.Csid = int(m.Header.MsgTypeId)
		m.Header.MsgStreamId = 1
		return s.Write(rtmp.Message2Chunks(m.Payload, &m.Header))
	})
	_ = s.Flush()
	return err
}

type fragmentSink struct {
	bytes.Buffer
	t *testing.T
}

func (f *fragmentSink) OnInitFmp4(init []byte) { f.Write(init) }
func (f *fragmentSink) OnFmp4Packets(p *fm.MuxerPart, d time.Duration, end, video bool) {
	if !end {
		require.NoError(f.t, p.Encode(d, false))
	}
	f.Write(p.Bytes())
}

type routeEngine struct {
	stubTaskEngine
	server string
}

func (e *routeEngine) BuildPlayURL(ctx context.Context, r media.PlayURLRequest) (*media.PlayURL, error) {
	return &media.PlayURL{URL: e.server + "/" + r.Protocol}, nil
}
func TestPullSwitchAndRetire(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg")
	}
	data, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-t", "1", "-c:v", "libx264", "-threads", "1", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4", "-").Output()
	require.NoError(t, err)
	calls := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.URL.Path
		if r.URL.Path == "/flv" {
			http.Error(w, "not available", 503)
			return
		}
		_, _ = w.Write(data)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	st := newHXStore(t)
	m := NewTaskManager(&routeEngine{server: srv.URL}, st, nil, nil, nil, time.Hour)
	rec := &pullRecorder{manager: m, owner: StreamOwner{CameraID: "old"}, stream: "stream", codec: "h264", routes: []string{"flv", "fmp4"}}
	ctx := context.Background()
	m.tasks["stream"] = rec
	require.NoError(t, rec.Start(ctx))
	defer rec.Stop()
	require.Eventually(t, func() bool { return rec.Status() == model.StatusRecording }, 5*time.Second, 20*time.Millisecond)
	require.Len(t, calls, 2)
	require.Equal(t, "/flv", <-calls)
	require.Equal(t, "/fmp4", <-calls)
	retired, err := m.retireStaleOwner(ctx, "stream")
	require.NoError(t, err)
	require.True(t, retired)
	require.Equal(t, model.StatusStopped, rec.Status())
	created, closed := st.stats()
	require.Equal(t, 1, created)
	require.Equal(t, 1, closed)
}
func TestRejectOrphanIDR(t *testing.T) {
	_, ok := decodeUnit("h264", rtmpVideo(0, 0, 1, true, naluAVCC([]byte{0x65, 0x40, 0x80})))
	require.False(t, ok)
}

// Generate Enhanced FLV even on FFmpeg versions without an HEVC FLV muxer.
// Decoded output is compared to the original fragmented MP4, not this adapter.
func enhancedFixture(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	b.Write([]byte{'F', 'L', 'V', 1, 5, 0, 0, 0, 9, 0, 0, 0, 0})
	err := readFragments(bytes.NewReader(data), func(m base.RtmpMsg) error {
		p := m.Payload
		if m.Header.MsgTypeId == 9 {
			if u, ok := decodeUnit("h265", m); ok && u.key {
				p[0] = 0x1c
			}
			head := []byte{0x80 | p[0]&0x70 | p[1], 'h', 'v', 'c', '1'}
			if p[1] == 1 {
				head = append(head, p[2:5]...)
			}
			p = append(head, p[5:]...)
		}
		ts := m.Dts()
		n := len(p)
		b.Write([]byte{m.Header.MsgTypeId, byte(n >> 16), byte(n >> 8), byte(n), byte(ts >> 16), byte(ts >> 8), byte(ts), byte(ts >> 24), 0, 0, 0})
		b.Write(p)
		return binary.Write(&b, binary.BigEndian, uint32(n+11))
	})
	require.ErrorIs(t, err, io.EOF)
	return b.Bytes()
}
func checkTimes(t *testing.T, path string) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "packet=stream_index,dts,pts:stream=duration", "-of", "json", path).Output()
	require.NoError(t, err)
	var data struct {
		Packets []struct {
			Stream   int `json:"stream_index"`
			DTS, PTS int64
		}
		Streams []struct{ Duration string }
	}
	require.NoError(t, json.Unmarshal(out, &data))
	require.Len(t, data.Streams, 2)
	var last [2]int64
	var seen [2]bool
	var pts int64
	reordered := false
	for _, p := range data.Packets {
		if seen[p.Stream] {
			require.Greater(t, p.DTS, last[p.Stream])
		}
		if p.Stream == 0 {
			reordered = reordered || pts > p.PTS
			pts = p.PTS
		}
		seen[p.Stream] = true
		last[p.Stream] = p.DTS
	}
	require.True(t, reordered)
	require.True(t, seen[1])
	video, err := strconv.ParseFloat(data.Streams[0].Duration, 64)
	require.NoError(t, err)
	audio, err := strconv.ParseFloat(data.Streams[1].Duration, 64)
	require.NoError(t, err)
	require.InDelta(t, 1, video, 0.05)
	require.InDelta(t, video, audio, 0.12)
}

func TestRecordingClockLongRun(t *testing.T) {
	const cycle = time.Duration(1<<32) * time.Millisecond
	require.Equal(t, cycle+20*time.Millisecond, extendClock(20, cycle-20*time.Millisecond))
	require.Equal(t, cycle-10*time.Millisecond, extendClock(^uint32(0)-9, cycle+time.Millisecond))
	require.Equal(t, time.Millisecond, extendClock(1, time.Hour))
	for _, c := range [][]byte{{0x12, 0x10}, {0x11, 0x90}} {
		clock := newAACSampleClock(c)
		count := int64(24*3600) * int64(clock.rate) / int64(clock.samples)
		var elapsed time.Duration
		for i := int64(0); i < count; i++ {
			elapsed += clock.next()
		}
		expected := time.Duration(count*int64(clock.samples)) * time.Second / time.Duration(clock.rate)
		require.Less(t, expected-elapsed, time.Millisecond)
		require.LessOrEqual(t, elapsed, expected)
	}
	require.Equal(t, 10*time.Millisecond, audioDuration(audioFrame{codec: "g711", config: []byte{0, 0, 0, 0x3e, 0x80}, frame: make([]byte, 160)}))
}

// Force a cut inside an FLV tag, then serve a fresh independent GOP.
// The recovery budget starts at source availability, not during backoff.
func TestPullReconnectAfterTruncation(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg")
	}
	data, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "2", "-c:v", "libx264", "-g", "25", "-threads", "1", "-bf", "2", "-c:a", "aac", "-f", "flv", "-").Output()
	require.NoError(t, err)
	gapBudget := recordingBudget(t, "RECONNECT_GAP", 6000)
	resumeBudget := recordingBudget(t, "RESUME_WRITE", 2000)
	lost := make(chan time.Time, 1)
	ready := make(chan time.Time, 1)
	first := make(chan struct{}, 1)
	first <- struct{}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-first:
			_, _ = w.Write(data[:len(data)*3/4])
			lost <- time.Now()
			return
		default:
		}
		select {
		case ready <- time.Now():
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(data)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	st := newHXStore(t)
	m := NewTaskManager(&routeEngine{server: srv.URL}, st, nil, nil, nil, time.Hour)
	rec := &pullRecorder{manager: m, owner: StreamOwner{CameraID: "recovery", AudioEnabled: true}, stream: "cam", codec: "h264", routes: []string{"flv"}}
	require.NoError(t, rec.Start(context.Background()))
	defer rec.Stop()
	select {
	case start := <-ready:
		disconnected := <-lost
		require.Eventually(t, func() bool {
			n, closed := st.stats()
			return n == 2 && closed == 1 && rec.Status() == model.StatusRecording
		}, resumeBudget, time.Millisecond*5)
		elapsed := time.Since(start)
		require.LessOrEqual(t, elapsed, resumeBudget)
		gap := time.Since(disconnected)
		require.LessOrEqual(t, gap, gapBudget)
		t.Log("truncation to resumed recording", gap)
		t.Log("recovery", elapsed)
	case <-time.After(gapBudget + time.Second):
		t.Fatal("no reconnect")
	}
	require.NoError(t, rec.Stop())
	files, err := filepath.Glob(filepath.Join(st.dir, "*.mp4"))
	require.NoError(t, err)
	require.Len(t, files, 2)
	for _, path := range files {
		out, err := exec.Command(ff, "-v", "error", "-xerror", "-i", path, "-map", "0:v", "-map", "0:a", "-f", "null", "-").CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

func TestIssue259PullConsumerPause(t *testing.T) {
	header := []byte{'F', 'L', 'V', 1, 4, 0, 0, 0, 9, 0, 0, 0, 0}
	tag := []byte{8, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0x70, 0, 0, 0, 0, 13}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(header)
		w.Write(tag)
		w.Write(tag)
	}))
	defer srv.Close()
	g := pullGate{started: time.Now(), s: &recSession{audio: true, requireAudio: true}}
	count := 0
	err := consumeInput(context.Background(), "flv", srv.URL, func(m base.RtmpMsg, received time.Time) error {
		if err := g.acceptAt(m, received); err != nil {
			return err
		}
		count++
		if count == 1 {
			time.Sleep(3100 * time.Millisecond)
		}
		return nil
	})
	require.ErrorIs(t, err, io.EOF)
	require.Equal(t, 2, count)
}

func TestIssue259PullSourceStall(t *testing.T) {
	now := time.Now()
	g := pullGate{started: now, s: &recSession{audio: true, requireAudio: true}}
	require.NoError(t, g.acceptAt(packet(8, 0, []byte{0x70, 0}), now))
	require.ErrorContains(t, g.acceptAt(packet(9, 3040, nil), now.Add(3040*time.Millisecond)), "required audio stalled")
}
