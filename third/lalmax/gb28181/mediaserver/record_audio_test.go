package mediaserver

import (
	"bytes"
	"testing"

	"github.com/q191201771/lalmax/gb28181/mpegps"
	"github.com/q191201771/lalmax/recordaudio"
)

func TestGBPrivateAudio(t *testing.T) {
	c := NewConn(nil, nil, nil)
	c.streamName = "cam"
	p, _ := recordaudio.Parse("gb96:AAL2-G726-24")
	var got []byte
	unsub := recordaudio.Subscribe("cam", p, func(_ uint32, ms int64, b []byte) {
		if ms != int64(len(got)/3)*20 {
			t.Fatal(ms)
		}
		got = append(got, b...)
	})
	defer unsub()
	mux := mpegps.NewPsMuxer()
	id := mux.AddStream(0x96)
	mux.OnPacket = func(pkg []byte, _ uint64) {
		if err := c.demuxer.Input(pkg); err != nil {
			t.Fatal(err)
		}
	}
	for i := uint64(1000); i <= 1020; i += 20 {
		if err := mux.Write(id, []byte{1, 2, 3}, i, i); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, []byte{1, 2, 3, 1, 2, 3}) {
		t.Fatal(got)
	}
}

func TestPSSequenceGap(t *testing.T) {
	var q psSequence
	d := mpegps.NewPsDemuxer()
	for _, v := range []struct {
		seq      uint16
		pack, ok bool
	}{
		{65535, true, true}, {0, false, true}, {0, false, false}, {2, false, false}, {1, true, false}, {3, false, false}, {4, true, true},
	} {
		var b []byte
		if v.pack {
			b = []byte{0, 0, 1, 0xba}
		}
		if q.accept(v.seq, b, d) != v.ok {
			t.Fatal(v.seq)
		}
	}
}
