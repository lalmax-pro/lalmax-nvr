package audiopipe

import (
	"math"
	"testing"
	"time"

	"github.com/lalmax-pro/go-audiokit/api"
)

func TestCommonEpoch(t *testing.T) {
	var axis Timeline
	axis.Relative(math.MaxUint32 - 39)
	if axis.Relative(40) != 80*time.Millisecond || axis.Relative(0) != 40*time.Millisecond {
		t.Fatal("interleaved timestamps across wrap")
	}
	for _, rate := range []int{44100, 48000} {
		var c SampleClock
		for i := int64(0); i < 200000; i++ {
			pts := time.Duration(80+i*1024000/int64(rate)) * time.Millisecond
			if v := c.Advance(pts, rate, 1024); v != int64(rate)*80/1000+i*1024 {
				t.Fatalf("drift %d at %d", v, i)
			}
		}
	}
}

func TestG711AACOpus(t *testing.T) {
	for _, mu := range []bool{false, true} {
		a, err := NewG711ToAAC(mu, 8000)
		if err != nil {
			t.Fatal(err)
		}
		var packets []Packet
		var src [160]byte
		for i := 0; i < 300; i++ {
			for j := range src {
				src[j] = byte(j)
			}
			if i == 30 {
				continue
			} // one lost packet, filled on the source clock
			out, err := a.Push(time.Duration(80+i*20)*time.Millisecond, src[:])
			if err != nil {
				t.Fatal(err)
			}
			packets = append(packets, out...)
		}
		tail, err := a.Finish()
		if err != nil {
			t.Fatal(err)
		}
		packets = append(packets, tail...)
		var opus AACToOpus
		decoder, err := api.NewOpusDecoder(Rate, 1)
		if err != nil {
			t.Fatal(err)
		}
		var elapsed time.Duration
		n := 0
		for _, p := range packets {
			if p.PTS.Truncate(time.Millisecond) != 80*time.Millisecond+elapsed {
				t.Fatal("AAC gap", elapsed, p.PTS)
			}
			elapsed += p.DurationMS()
			out, err := opus.Push(p.PTS, AACConfig(), p.Data)
			if err != nil {
				t.Fatal(err)
			}
			for _, pkt := range out {
				if pkt.PTS != time.Duration(80+20*n)*time.Millisecond {
					t.Fatal("Opus drift")
				}
				if pcm, err := decoder.Decode(pkt.Data); err != nil || len(pcm) != 1920 {
					t.Fatal(err, len(pcm))
				}
				n++
			}
		}
		opus.Close()
		decoder.Close()
		if elapsed != 6*time.Second || n != 300 {
			t.Fatalf("duration %s packets %d", elapsed, n)
		}
	}
}
