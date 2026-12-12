package recorder

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

// OnPlay runs before gortsplib registers the active reader. RTP-Info is
// populated after readerSetActive; only then can the first packet be sent.
type g726FixtureServer struct {
	*testRTSPServer
	ready chan struct{}
}

func (s *g726FixtureServer) OnResponse(_ *gortsplib.ServerConn, r *base.Response) {
	if _, ok := r.Header["RTP-Info"]; ok {
		select {
		case s.ready <- struct{}{}:
		default:
		}
	}
}

func TestG726RTSPArchive(t *testing.T) {
	for _, external := range []bool{false, true} {
		for _, high := range []bool{false, true} {
			for _, rate := range []int{16, 24, 32, 40} {
				t.Run(fmt.Sprintf("external=%v/high=%v/rate=%d", external, high, rate), func(t *testing.T) { testG726RTSPArchive(t, external, high, rate, "", "h264") })
			}
		}
	}
}
func TestLalmaxG726Relay(t *testing.T) {
	addr := os.Getenv("V4_RTSP_ADDR")
	if addr == "" {
		t.Skip("run soak-recording-v4.py --relay")
	}
	for _, high := range []bool{false, true} {
		for _, rate := range []int{16, 24, 32, 40} {
			for _, encoding := range []string{"h264", "h265"} {
				name := fmt.Sprintf("%s_g726_%v_%d", encoding, high, rate)
				t.Run(name, func(t *testing.T) { testG726RTSPArchive(t, true, high, rate, "rtsp://"+addr+"/live/"+name, encoding) })
			}
		}
	}
}
func testG726RTSPArchive(t *testing.T, external, high bool, rate int, relay, encoding string) {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg")
	}
	run := func(args ...string) []byte {
		t.Helper()
		data, err := exec.Command(ff, append([]string{"-v", "error"}, args...)...).Output()
		require.NoError(t, err)
		return data
	}
	params := []string{"-c:v", "libx264", "-f", "h264", "-"}
	if encoding == "h265" {
		params = []string{"-c:v", "libx265", "-x265-params", "pools=1:frame-threads=1", "-f", "hevc", "-"}
	}
	annex := run(append([]string{"-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-frames:v", "1"}, params...)...)
	var au h264.AnnexB
	require.NoError(t, au.Unmarshal(annex))
	codec := "g726le"
	profile := fmt.Sprintf("G726-%d", rate)
	if high {
		profile = "AAL2-" + profile
		codec = "g726"
	}
	size := rate * 5
	audio := run("-f", "lavfi", "-i", "sine=frequency=500:sample_rate=8000", "-t", "1", "-c:a", codec, "-b:a", fmt.Sprint(rate*1000), "-f", codec, "-")
	avc := &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: au[0], PPS: au[1]}
	var video format.Format = avc
	var enc interface {
		Encode([][]byte) ([]*rtp.Packet, error)
	}
	if encoding == "h265" {
		hevc := &format.H265{PayloadTyp: 96, VPS: au[0], SPS: au[1], PPS: au[2]}
		video = hevc
		enc, err = hevc.CreateEncoder()
	} else {
		enc, err = avc.CreateEncoder()
	}
	require.NoError(t, err)
	desc := &description.Session{Medias: []*description.Media{
		{Type: description.MediaTypeVideo, Formats: []format.Format{video}},
		{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G726{PayloadTyp: 97, BitRate: rate, BigEndian: high}}},
	}}
	s := &g726FixtureServer{testRTSPServer: &testRTSPServer{playCh: make(chan struct{})}, ready: make(chan struct{}, 1)}
	addr := fmt.Sprintf("127.0.0.1:%d", findPort(t))
	url := "rtsp://" + addr + "/test"
	var write func(*description.Media, *rtp.Packet) error
	if relay != "" {
		url = relay
		tcp := gortsplib.ProtocolTCP
		pub := &gortsplib.Client{Protocol: &tcp}
		require.NoError(t, pub.StartRecording(url, desc))
		defer pub.Close()
		write = pub.WritePacketRTP
	} else {
		s.server = &gortsplib.Server{Handler: s, RTSPAddress: addr}
		require.NoError(t, s.server.Start())
		s.stream = &gortsplib.ServerStream{Server: s.server, Desc: desc}
		require.NoError(t, s.stream.Initialize())
		defer s.close()
		write = s.stream.WritePacketRTP
	}
	store := newHXStore(t)
	var rec model.Recorder = NewH264Recorder(H264Config{CameraID: "cam", AudioEnabled: true, RTSPURL: url, RTSPTransport: "tcp", SegmentDur: time.Hour}, store)
	if external {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()
		engine, err := media.NewLalmaxHTTP(media.LalmaxHTTPConfig{BaseURL: srv.URL})
		require.NoError(t, err)
		tasks := NewTaskManager(engine, store, nil, nil, nil, time.Hour)
		tasks.SetOwnerFunc(func(string) StreamOwner {
			return StreamOwner{CameraID: "cam", Encoding: encoding, AudioEnabled: true, RTSPURL: url}
		})
		tasks.SetRecordingProfiles(map[string]config.RecordingProfile{"stream": {Video: encoding, Audio: profile, Route: "rtsp"}})
		writer, err := tasks.newRecorder(context.Background(), "stream")
		require.NoError(t, err)
		rec = writer
		switch r := rec.(type) {
		case *H264Recorder:
			require.True(t, r.cfg.RequireAudio)
			require.Equal(t, profile, r.cfg.ExpectedAudio)
		case *H265Recorder:
			require.True(t, r.cfg.RequireAudio)
			require.Equal(t, profile, r.cfg.ExpectedAudio)
		}
	}
	raw := func() *g726Source {
		switch r := rec.(type) {
		case *H264Recorder:
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.rawAudio
		case *H265Recorder:
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.rawAudio
		}
		panic("expected RTSP recorder")
	}
	require.NoError(t, rec.Start(context.Background()))
	defer rec.Stop()
	if relay == "" {
		select {
		case <-s.ready:
		case <-time.After(4 * time.Second):
			t.Fatal("RTSP reader not active")
		}
	} else {
		require.Eventually(t, func() bool { return raw() != nil }, 4*time.Second, 10*time.Millisecond)
		time.Sleep(150 * time.Millisecond)
	}
	for i := 0; i < 25; i++ {
		packets, err := enc.Encode(au)
		require.NoError(t, err)
		for _, p := range packets {
			p.Timestamp = uint32(i * 3600)
			require.NoError(t, write(desc.Medias[0], p))
		}
		p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 97, SSRC: 42, SequenceNumber: uint16(i), Timestamp: uint32(i * 320)}, Payload: audio[i*size : (i+1)*size]}
		require.NoError(t, write(desc.Medias[1], p))
		time.Sleep(10 * time.Millisecond)
	}
	require.Eventually(t, func() bool {
		src := raw()
		if src == nil {
			return false
		}
		src.mu.Lock()
		defer src.mu.Unlock()
		return src.last.Sequence == 24
	}, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, rec.Stop())
	files, err := filepath.Glob(filepath.Join(store.dir, "*.mp4"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	var b bytes.Buffer
	h, err := g726.Export(files, &b)
	require.NoError(t, err)
	require.Equal(t, uint8(rate/8), h.Bits)
	require.Equal(t, high, h.HighFirst != 0)
	require.Equal(t, audio, b.Bytes())
	info, err := merge.ParseSegment(files[0])
	require.NoError(t, err)
	require.True(t, info.UnsupportedAudio)
	run("-xerror", "-i", files[0], "-f", "null", "-")
}
