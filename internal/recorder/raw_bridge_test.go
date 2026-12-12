package recorder

import (
	"bytes"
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
