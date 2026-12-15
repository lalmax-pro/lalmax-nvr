package g726

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"os"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726/predictor"
)

func TestCheckpointSeek(t *testing.T) {
	for bits := uint8(2); bits <= 5; bits++ {
		for high := uint8(0); high <= 1; high++ {
			var c Cursor
			state := predictor.Initial()
			r := rand.New(rand.NewSource(123))
			path := t.TempDir() + "/segment"
			for i := 0; i < 132; i++ {
				a := Archive{Header: Header{Version: 1, Segment: uint32(i), Bits: bits, HighFirst: high, Channels: 1, SampleRate: 8000}}
				b := make([]byte, 20*int(bits))
				r.Read(b)
				if err := a.Add(Packet{PTS: int64(i * 160), Sequence: uint16(i)}, b); err != nil {
					t.Fatal(err)
				}
				want := state.Decode(bits, high != 0, b, true)
				if err := c.Checkpoint(&a); err != nil {
					t.Fatal(bits, high, i, err)
				}
				if i < 131 {
					continue
				}
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := a.Append(path); err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				h, err := DecodeSegment(path, &out)
				if err != nil || h.Samples != 160 || !bytes.Equal(out.Bytes(), want) {
					t.Fatal(bits, high, i, err)
				}
			}
		}
	}
}

func TestCheckpointGapAndCorruption(t *testing.T) {
	var c Cursor
	for i := 0; i < 3; i++ {
		a := Archive{Header: Header{Version: 1, Segment: uint32(i), Bits: 4, Channels: 1, SampleRate: 8000}}
		if i == 1 {
			a.Header.Gaps++
		}
		if err := a.Add(Packet{PTS: int64(i * 160), Sequence: uint16(i)}, make([]byte, 80)); err != nil {
			t.Fatal(err)
		}
		if err := c.Checkpoint(&a); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if a.Header.Version != 1 {
				t.Fatal("checkpoint after gap")
			}
			continue
		}
		p := t.TempDir() + "/original.mp4"
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(p); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b[24+binary.Size(Header{})] ^= 1
		if _, err := Read(bytes.NewReader(b), int64(len(b))); err != ErrInvalid {
			t.Fatal("accepted changed predictor", err)
		}
	}
}
