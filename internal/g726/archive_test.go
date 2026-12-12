package g726

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726/predictor"
	"github.com/stretchr/testify/require"
)

func TestRoundTrip(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required")
	}
	for bits := 2; bits <= 5; bits++ {
		for pack := 0; pack <= 1; pack++ {
			h := Header{Version: 1, Channels: 1, SampleRate: 8000, Bits: uint8(bits), HighFirst: uint8(pack)}
			t.Run(fmt.Sprint(h.Format(), bits*8), func(t *testing.T) {
				dir := t.TempDir()
				run := func(input []byte, args ...string) []byte {
					t.Helper()
					cmd := exec.Command(ff, append([]string{"-v", "error"}, args...)...)
					cmd.Stdin = bytes.NewReader(input)
					out, err := cmd.Output()
					require.NoError(t, err)
					return out
				}
				data := run(nil, "-f", "lavfi", "-i", "sine=frequency=500:sample_rate=8000", "-t", "1", "-c:a", h.Format(), "-b:a", fmt.Sprint(bits*8000), "-f", h.Format(), "-")
				require.Len(t, data, 1000*bits)
				paths := []string{filepath.Join(dir, "a"), filepath.Join(dir, "b")}
				for i, path := range paths {
					h.Segment = uint32(i)
					a := Archive{Header: h}
					require.NoError(t, os.WriteFile(path, []byte("prefix"), 0600))
					for j := i * 25; j < (i+1)*25; j++ {
						require.NoError(t, a.Add(Packet{Sequence: uint16(j), PTS: int64(j * 160)}, data[j*20*bits:(j+1)*20*bits]))
					}
					require.NoError(t, a.Append(path))
				}
				var out bytes.Buffer
				_, err := Export(paths, &out)
				require.NoError(t, err)
				require.Equal(t, data, out.Bytes())
				pcm := run(out.Bytes(), "-f", h.Format(), "-code_size", fmt.Sprint(bits), "-i", "-", "-f", "s16le", "-")
				require.Len(t, pcm, 16000)
				state := predictor.Initial()
				decoded := state.Decode(h.Bits, h.HighFirst != 0, data, true)
				var dot, xx, yy float64
				for j := 0; j < len(pcm); j += 2 {
					x := float64(int16(binary.LittleEndian.Uint16(pcm[j:])))
					y := float64(int16(binary.LittleEndian.Uint16(decoded[j:])))
					dot += x * y
					xx += x * x
					yy += y * y
				}
				require.Greater(t, dot/math.Sqrt(xx*yy), 0.98, "PCM correlation with FFmpeg")
				_, err = Export(paths[1:], &out)
				require.Error(t, err)
				b, err := os.ReadFile(paths[0])
				require.NoError(t, err)
				b[len(b)-42] ^= 1
				_, err = Read(bytes.NewReader(b), int64(len(b)))
				require.ErrorIs(t, err, ErrInvalid)
			})
		}
	}
}
