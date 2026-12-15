package recorder

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lalmax/recordaudio"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedRawRecording(t *testing.T) {
	for _, name := range []string{"gb96:AAL2-G726-24", "jt8:G726-32"} {
		p, ok := recordaudio.Parse(name)
		require.True(t, ok)
		store, err := storage.NewManager(t.TempDir())
		require.NoError(t, err)
		s := &recSession{cameraID: "camera", streamID: "raw", store: store, segDur: time.Hour, codec: "h264", sps: groupTestSPS, pps: groupTestPPS, audio: true, requireAudio: true}
		s.attachRaw(p)
		var pub recordaudio.Publisher
		b := bytes.Repeat([]byte{0x45}, int(p.Bits)*20)
		pub.Send("raw", p.Protocol, -20, b)
		require.False(t, s.raw.hasData())
		s.writing.Store(true)
		s.handle(rtmpVideo(0, 0, base.RtmpAvcPacketTypeNalu, true, naluAVCC([]byte{0x65, 0x88, 0x80})))
		require.False(t, pub.Send("raw", "unknown", 0, b))
		require.True(t, pub.Send("raw", p.Protocol, 0, b))
		require.True(t, pub.Send("raw", p.Protocol, 20, b))
		path := s.finalPath
		s.closeSegment()
		require.NoError(t, s.writeErr)
		s.unsubscribe()
		require.False(t, pub.Send("raw", p.Protocol, 40, b))
		var out bytes.Buffer
		h, err := g726.Export([]string{path}, &out)
		require.NoError(t, err)
		require.Equal(t, uint8(2), h.Version)
		require.Equal(t, append(b, b...), out.Bytes())
	}
}

func TestRawProfileOwnership(t *testing.T) {
	for _, invalid := range []string{"gb96:G726", "gb90:G726-32", "jt8:G726-20", "jt8:unknown", "rtmp:G726-32"} {
		_, ok := recordaudio.Parse(invalid)
		require.False(t, ok)
	}
	p, _ := recordaudio.Parse("gb96:G726-16")
	var pub recordaudio.Publisher
	old := recordaudio.Subscribe("camera", p, func(uint32, int64, []byte) { t.Fatal("stale callback") })
	called := false
	current := recordaudio.Subscribe("camera", p, func(uint32, int64, []byte) { called = true })
	defer current()
	old()
	require.True(t, pub.Send("camera", "gb96", 0, []byte{1}))
	require.True(t, called)
}

func TestIssue259RawPause(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		s, sink := queueFixture(t)
		s.streamID = "raw-pause"
		s.audio, s.requireAudio = true, true
		s.queue = recordQueue(16)
		p, _ := recordaudio.Parse("jt8:G726-32")
		s.attachRaw(p)
		w := &GroupWriter{sessions: map[string]*recSession{"A": s}, desired: map[string]groupWriteIntent{}}
		var pub recordaudio.Publisher
		send := func(ms int64, b byte) {
			require.True(t, pub.Send(s.streamID, p.Protocol, ms, bytes.Repeat([]byte{b}, 80)))
		}
		send(0, 1)
		w.SetStreamWriting("A", s.streamID, false)
		send(20, 2)
		w.SetStreamWriting("A", s.streamID, true)
		sub := &recSubscriber{s: s}
		sub.OnMsg(queueFrame(2000, true))
		if fresh {
			send(2000, 3)
		}
		sub.OnMsg(queueFrame(2040, false))
		s.drain()
		s.closeSegment()
		s.unsubscribe()
		if !fresh {
			require.Empty(t, sink)
			continue
		}
		require.Len(t, sink, 1)
		data, err := os.ReadFile((<-sink).FilePath)
		require.NoError(t, err)
		a, err := g726.Read(bytes.NewReader(data), int64(len(data)))
		require.NoError(t, err)
		require.NotZero(t, a.Header.Gaps)
		var markers []byte
		require.NoError(t, a.Walk(func(_ g726.Packet, b []byte) error { markers = append(markers, b[0]); return nil }))
		require.Equal(t, []byte{3}, markers)
	}
}

func TestIssue259RawContinuity(t *testing.T) {
	for _, mode := range []string{"continuous", "before", "between", "lost", "skipped", "jump"} {
		t.Run(mode, func(t *testing.T) {
			s, sink := queueFixture(t)
			s.queue = recordQueue(32)
			s.streamID = "raw-continuity"
			s.audio, s.requireAudio = true, true
			p, _ := recordaudio.Parse("jt8:G726-32")
			s.attachRaw(p)
			defer s.unsubscribe()
			w := &GroupWriter{sessions: map[string]*recSession{"A": s}, desired: map[string]groupWriteIntent{}}
			sub := &recSubscriber{s: s}
			var pub recordaudio.Publisher
			send := func(ms int) {
				require.True(t, pub.Send(s.streamID, p.Protocol, int64(ms), bytes.Repeat([]byte{0x45}, 80)))
			}
			for i := 0; i < 3; i++ {
				if (i == 0 && mode == "before") || (i == 1 && mode != "before" && mode != "continuous") {
					w.SetStreamWriting("A", s.streamID, false)
					if mode == "lost" || mode == "skipped" {
						send(80)
					}
					w.SetStreamWriting("A", s.streamID, true)
				}
				for ms := 80 * i; ms < 80*(i+1); ms += 20 {
					if ms%40 == 0 {
						sub.OnMsg(queueFrame(uint32(ms), ms%80 == 0))
					}
					if ms == 80 && (mode == "lost" || mode == "jump") {
						continue
					}
					send(ms)
				}
				s.drain()
				if i != 0 || mode == "continuous" || mode == "before" {
					s.closeSegment()
				}
			}
			require.Len(t, sink, 3)
			for i := 0; i < 3; i++ {
				path := (<-sink).FilePath
				var pcm bytes.Buffer
				_, err := g726.DecodeSegment(path, &pcm)
				if i > 0 && (mode == "lost" || mode == "skipped" || mode == "jump") {
					require.ErrorIs(t, err, g726.ErrLegacy)
				} else {
					require.NoError(t, err)
					require.Equal(t, 1280, pcm.Len())
				}
			}
		})
	}
}
