package audiopipe

import (
	"encoding/binary"
	"errors"
	"math"
	"time"

	"github.com/lalmax-pro/go-audiokit/api"
	"github.com/lalmax-pro/go-audiokit/g711"
)

// AACConfig describes the fixed 48 kHz mono AAC-LC output.
func AACConfig() []byte { return []byte{0x11, 0x88} }

const taps = 24

// A causal polyphase interpolator for integer ratios. Retain the FIR history
// between input packets. Suppress its group delay once, draining it at EOF.
type interpolator struct {
	weights   [][taps]float64
	history   [taps]float64
	pos, skip int
}

func newInterpolator(factor int) *interpolator {
	r := &interpolator{weights: make([][taps]float64, factor), skip: factor * taps / 2}
	for p := range r.weights {
		var sum float64
		for i := range r.weights[p] {
			x := float64(i-taps/2) + float64(p)/float64(factor)
			w := 1.0
			if x != 0 {
				w = math.Sin(math.Pi*x) / (math.Pi * x)
			}
			w *= 0.5 + 0.5*math.Cos(2*math.Pi*x/taps)
			r.weights[p][i] = w
			sum += w
		}
		for i := range r.weights[p] {
			r.weights[p][i] /= sum
		}
	}
	return r
}

func (r *interpolator) appendPCM(dst []byte, in []int16) []byte {
	for _, v := range in {
		r.pos = (r.pos + taps - 1) % taps
		r.history[r.pos] = float64(v)
		for p := range r.weights {
			if r.skip > 0 {
				r.skip--
				continue
			}
			var y float64
			for j, w := range r.weights[p] {
				y += w * r.history[(r.pos+j)%taps]
			}
			dst = binary.LittleEndian.AppendUint16(dst, uint16(int16(max(-32768, min(32767, math.Round(y))))))
		}
	}
	return dst
}

type G711ToAAC struct {
	enc            *api.UniversalAACEncoder
	resample       *interpolator
	law            g711.G711Type
	factor         int
	start          time.Duration
	received, sent int64
	primed         bool
	padded         bool
	trimmed        int
	decoded        []int16
	pcm            []byte
}

func NewG711ToAAC(muLaw bool, rate int) (*G711ToAAC, error) {
	if rate < 8000 || rate > Rate || Rate%rate != 0 {
		return nil, errors.New("unsupported G.711 sample rate")
	}
	e, err := api.NewPCMToAACEncoder(Rate, 1, 16)
	if err != nil {
		return nil, err
	}
	c := &G711ToAAC{enc: e, factor: Rate / rate, law: g711.TPALaw}
	if muLaw {
		c.law = g711.TPULaw
	}
	c.resample = newInterpolator(c.factor)
	return c, nil
}

var ErrDiscontinuity = errors.New("audio timestamp discontinuity")

func (c *G711ToAAC) Push(pts time.Duration, data []byte) ([]Packet, error) {
	c.padded, c.trimmed = false, 0
	if len(data) == 0 || len(data) > Rate/c.factor {
		return nil, errors.New("invalid G.711 packet size")
	}
	if c.received == 0 {
		c.start = pts
	}
	// Ignore packet jitter. Fill bounded losses and trim overlap on the
	// original sample grid, before resampling. Large jumps start a new epoch.
	delta := Ticks(pts-c.start, Rate) - c.received
	if delta > Rate/4 || delta < -Rate/4 {
		return nil, ErrDiscontinuity
	}
	pad := 0
	if delta > Rate/100 {
		pad = int(delta) / c.factor
		c.padded = pad > 0
	}
	if delta < -Rate/100 {
		skip := int(-delta) / c.factor
		c.trimmed = min(skip, len(data))
		if skip >= len(data) {
			return nil, nil
		}
		data = data[skip:]
	}
	n := pad + len(data)
	if cap(c.decoded) < n {
		c.decoded = make([]int16, n)
	}
	c.decoded = c.decoded[:n]
	clear(c.decoded[:pad])
	if _, err := g711.Decode(c.decoded[pad:], data, len(data), c.law); err != nil {
		return nil, err
	}
	c.received += int64(n * c.factor)
	c.pcm = c.resample.appendPCM(c.pcm[:0], c.decoded)
	out, err := c.enc.Encode(c.pcm)
	if err != nil {
		return nil, err
	}
	return c.split(out)
}

// Finish is for the actual end of a recording, not for an HLS part boundary.
func (c *G711ToAAC) Finish() ([]Packet, error) {
	defer c.Close()
	if c.received == 0 {
		return nil, nil
	}
	tail := c.resample.appendPCM(c.pcm[:0], make([]int16, taps/2))
	data, err := c.enc.Encode(tail)
	if err != nil {
		return nil, err
	}
	end, err := c.enc.Flush()
	if err != nil {
		return nil, err
	}
	return c.split(append(data, end...))
}
func (c *G711ToAAC) Close() { _ = c.enc.Close() }

func (c *G711ToAAC) split(data []byte) (out []Packet, err error) {
	for len(data) > 0 {
		if len(data) < 7 || data[0] != 0xff || data[1]&0xf7 != 0xf1 || data[2]>>2 != 0x10+3 || data[2]&1 != 0 || data[3]>>6 != 1 || data[6]&3 != 0 {
			return nil, errors.New("unexpected AAC header")
		}
		n := int(data[3]&3)<<11 | int(data[4])<<3 | int(data[5]>>5)
		if n <= 7 || n > len(data) {
			return nil, errors.New("invalid ADTS length")
		}
		raw := data[7:n:n]
		data = data[n:]
		// AudioKit v0.2.0 emits one leading AAC overlap frame per encoder.
		if !c.primed {
			c.primed = true
			continue
		}
		samples := min(int64(1024), c.received-c.sent)
		if samples <= 0 {
			break
		}
		out = append(out, Packet{Data: raw, PTS: c.start + sampleTime(c.sent), Samples: int(samples)})
		c.sent += samples
	}
	return out, nil
}
