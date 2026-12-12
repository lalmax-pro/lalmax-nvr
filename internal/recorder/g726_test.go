package recorder

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

func TestG726RTSPArchive(t *testing.T) {
	for _, external := range []bool{false, true} {
		for _, high := range []bool{false, true} {
			for _, rate := range []int{16, 24, 32, 40} {
				t.Run(fmt.Sprintf("external=%v/high=%v/rate=%d", external, high, rate), func(t *testing.T) { testG726RTSPArchive(t, external, high, rate) })
			}
		}
	}
}
func testG726RTSPArchive(t *testing.T, external, high bool, rate int) {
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
	annex := run("-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-frames:v", "1", "-c:v", "libx264", "-f", "h264", "-")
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
	video := &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: au[0], PPS: au[1]}
	enc, err := video.CreateEncoder()
	require.NoError(t, err)
	desc := &description.Session{Medias: []*description.Media{
		{Type: description.MediaTypeVideo, Formats: []format.Format{video}},
		{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G726{PayloadTyp: 97, BitRate: rate, BigEndian: high}}},
	}}
	s := &testRTSPServer{playCh: make(chan struct{})}
	addr := fmt.Sprintf("127.0.0.1:%d", findPort(t))
	s.server = &gortsplib.Server{Handler: s, RTSPAddress: addr}
	require.NoError(t, s.server.Start())
	s.stream = &gortsplib.ServerStream{Server: s.server, Desc: desc}
	require.NoError(t, s.stream.Initialize())
	defer s.close()
	store := newHXStore(t)
	rec := NewH264Recorder(H264Config{CameraID: "cam", AudioEnabled: true, RTSPURL: "rtsp://" + addr + "/test", RTSPTransport: "tcp", SegmentDur: time.Hour}, store)
	if external {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()
		engine, err := media.NewLalmaxHTTP(media.LalmaxHTTPConfig{BaseURL: srv.URL})
		require.NoError(t, err)
		tasks := NewTaskManager(engine, store, nil, nil, nil, time.Hour)
		tasks.SetOwnerFunc(func(string) StreamOwner {
			return StreamOwner{CameraID: "cam", Encoding: "h264", AudioEnabled: true, RTSPURL: "rtsp://" + addr + "/test"}
		})
		tasks.SetRecordingProfiles(map[string]config.RecordingProfile{"stream": {Video: "h264", Audio: profile, Route: "rtsp"}})
		writer, err := tasks.newRecorder(context.Background(), "stream")
		require.NoError(t, err)
		rec = writer.(*H264Recorder)
		require.True(t, rec.cfg.RequireAudio)
		require.Equal(t, profile, rec.cfg.ExpectedAudio)
	}
	require.NoError(t, rec.Start(context.Background()))
	defer rec.Stop()
	s.waitPlay(t, 4*time.Second)
	for i := 0; i < 25; i++ {
		packets, err := enc.Encode(au)
		require.NoError(t, err)
		for _, p := range packets {
			p.Timestamp = uint32(i * 3600)
			require.NoError(t, s.stream.WritePacketRTP(desc.Medias[0], p))
		}
		p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 97, SSRC: 42, SequenceNumber: uint16(i), Timestamp: uint32(i * 320)}, Payload: audio[i*size : (i+1)*size]}
		require.NoError(t, s.stream.WritePacketRTP(desc.Medias[1], p))
		time.Sleep(10 * time.Millisecond)
	}
	require.Eventually(t, func() bool {
		rec.mu.Lock()
		src := rec.rawAudio
		rec.mu.Unlock()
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
