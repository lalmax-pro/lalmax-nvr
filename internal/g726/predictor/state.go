// Package predictor decodes packet-aligned G.726 and snapshots predictor state.
package predictor

import "encoding/binary"

type BitsPerSample int
type State struct {
	YL, YU, DMS, DML, AP int32
	A                    [2]int32
	B                    [6]int32
	PK                   [2]int32
	DQ                   [6]int16
	SR                   [2]int32
	TD                   int32
}

func (v State) Valid() bool {
	if v.YL < 0 || v.YL > 327680 || v.YU < 544 || v.YU > 5120 || v.DMS < 0 || v.DMS > 32768 || v.DML < 0 || v.DML > 131072 || v.AP < 0 || v.AP > 512 || v.TD < 0 || v.TD > 1 {
		return false
	}
	for i := range v.A {
		if v.PK[i] < 0 || v.PK[i] > 1 || v.SR[i] < -1024 || (v.SR[i] > 2047 && v.SR[i] != 0xfc20) || v.A[i] < -32768 || v.A[i] > 32767 {
			return false
		}
	}
	for i := range v.B {
		if v.B[i] < -65536 || v.B[i] > 65536 || v.DQ[i] < -1024 || v.DQ[i] > 1023 {
			return false
		}
	}
	return true
}
func Initial() State {
	return State{YL: 34816, YU: 544, DQ: [6]int16{32, 32, 32, 32, 32, 32}, SR: [2]int32{32, 32}}
}

// Decode advances state even when output is false. Callers validate alignment.
func (v *State) Decode(bits uint8, high bool, b []byte, output bool) []byte {
	s := codecState{yl: int(v.YL), yu: int(v.YU), dms: int(v.DMS), dml: int(v.DML), ap: int(v.AP), dq: v.DQ, td: int(v.TD), bitsPerSample: BitsPerSample(bits)}
	for i := range s.a {
		s.a[i] = int(v.A[i])
		s.pk[i] = int(v.PK[i])
		s.sr[i] = int(v.SR[i])
	}
	for i := range s.b {
		s.b[i] = int(v.B[i])
	}
	if bits < 2 || bits > 5 {
		return nil
	}
	fn := [4]func(int) int{s.decodeBits2, s.decodeBits3, s.decodeBits4, s.decodeBits5}[bits-2]
	var out []byte
	if output {
		out = make([]byte, 0, len(b)*16/int(bits))
	}
	var buf, n uint32
	mask := uint32(1<<bits) - 1
	for _, x := range b {
		if high {
			buf = buf<<8 | uint32(x)
		} else {
			buf |= uint32(x) << n
		}
		n += 8
		for n >= uint32(bits) {
			n -= uint32(bits)
			code := buf & mask
			if high {
				code = buf >> n & mask
			} else {
				buf >>= bits
			}
			sample := fn(int(code))
			if output {
				out = binary.LittleEndian.AppendUint16(out, uint16(sample))
			}
		}
	}
	*v = State{YL: int32(s.yl), YU: int32(s.yu), DMS: int32(s.dms), DML: int32(s.dml), AP: int32(s.ap), DQ: s.dq, TD: int32(s.td)}
	for i := range s.a {
		v.A[i] = int32(s.a[i])
		v.PK[i] = int32(s.pk[i])
		v.SR[i] = int32(s.sr[i])
	}
	for i := range s.b {
		v.B[i] = int32(s.b[i])
	}
	return out
}
