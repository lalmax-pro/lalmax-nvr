// Package g726 stores a packet sidecar INSIDE the original MP4 as a private
// ISO BMFF uuid box. Publication, crash recovery and retention therefore need
// only the existing atomic segment transaction. This is not an MP4 audio track.
package g726

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"

	"github.com/lalmax-pro/lalmax-nvr/internal/g726/predictor"
)

const limit = 32 << 20

var id = [16]byte{0xb7, 0x31, 0x74, 0x05, 0x89, 0xa3, 0x41, 0xf0, 0xb4, 0xb0, 0x63, 0x92, 0x34, 0x26, 0x05, 0x17}
var ErrInvalid = errors.New("invalid G.726 packet archive")
var ErrMissing = errors.New("no G.726 packet archive")
var order = binary.BigEndian

type Header struct {
	Version    uint8
	Bits       uint8
	HighFirst  uint8
	Channels   uint8
	SampleRate uint32
	Generation [16]byte
	Segment    uint32
	VideoDTSNS int64
	Gaps       uint32
}
type Packet struct {
	PTS       int64 // session clock in 8000 Hz ticks
	SSRC      uint32
	Timestamp uint32
	Sequence  uint16
	Length    uint16
}
type Archive struct {
	Header  Header
	State   predictor.State
	payload bytes.Buffer
}

func (a *Archive) Add(p Packet, data []byte) error {
	if !a.Header.valid() || len(data) == 0 || len(data) > 65535 || len(data)*8%int(a.Header.Bits) != 0 || a.payload.Len()+len(data)+binary.Size(p) > limit {
		return ErrInvalid
	}
	p.Length = uint16(len(data))
	if err := binary.Write(&a.payload, order, p); err != nil {
		return err
	}
	_, err := a.payload.Write(data)
	return err
}
func (h Header) valid() bool {
	return (h.Version == 1 || h.Version == 2) && h.Bits >= 2 && h.Bits <= 5 && h.HighFirst <= 1 && h.SampleRate == 8000 && h.Channels == 1
}
func (a *Archive) Append(path string) error {
	if a.payload.Len() == 0 || !a.Header.valid() {
		return ErrInvalid
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	size := uint32(24 + binary.Size(a.Header) + a.payload.Len() + sha256.Size + 8)
	if a.Header.Version == 2 {
		size += uint32(binary.Size(a.State))
	}
	if err = binary.Write(f, order, size); err != nil {
		return err
	}
	if _, err = f.Write([]byte("uuid")); err != nil {
		return err
	}
	if _, err = f.Write(id[:]); err != nil {
		return err
	}
	sum := sha256.New()
	w := io.MultiWriter(f, sum)
	if err = binary.Write(w, order, a.Header); err != nil {
		return err
	}
	if a.Header.Version == 2 {
		if err = binary.Write(w, order, a.State); err != nil {
			return err
		}
	}
	if _, err = w.Write(a.payload.Bytes()); err != nil {
		return err
	}
	if _, err = f.Write(sum.Sum(nil)); err != nil {
		return err
	}
	if err = binary.Write(f, order, size); err != nil {
		return err
	}
	if _, err = f.Write([]byte("G726")); err != nil {
		return err
	}
	return f.Sync()
}
func Present(r io.ReaderAt, size int64) bool {
	var tail [4]byte
	if size < 8 {
		return false
	}
	_, err := r.ReadAt(tail[:], size-4)
	return err == nil && string(tail[:]) == "G726"
}
func Read(r io.ReaderAt, size int64) (*Archive, error) {
	if !Present(r, size) {
		return nil, ErrMissing
	}
	var length [4]byte
	if _, err := r.ReadAt(length[:], size-8); err != nil {
		return nil, err
	}
	n := int64(order.Uint32(length[:]))
	if n > size || n > limit+256 || n <= int64(24+binary.Size(Header{})+40) {
		return nil, ErrInvalid
	}
	data := make([]byte, n)
	if _, err := r.ReadAt(data, size-n); err != nil {
		return nil, err
	}
	if !bytes.Equal(data[:4], length[:]) || string(data[4:8]) != "uuid" || !bytes.Equal(data[8:24], id[:]) {
		return nil, ErrInvalid
	}
	digest := sha256.Sum256(data[24 : n-40])
	if !bytes.Equal(digest[:], data[n-40:n-8]) {
		return nil, ErrInvalid
	}
	a := &Archive{payload: *bytes.NewBuffer(data[24 : n-40])}
	if binary.Read(&a.payload, order, &a.Header) != nil || !a.Header.valid() {
		return nil, ErrInvalid
	}
	if a.Header.Version == 2 && (binary.Read(&a.payload, order, &a.State) != nil || a.payload.Len() == 0 || !a.State.Valid()) {
		return nil, ErrInvalid
	}
	return a, nil
}
func (a *Archive) Walk(fn func(Packet, []byte) error) error {
	r := bytes.NewReader(a.payload.Bytes())
	for r.Len() > 0 {
		var p Packet
		if binary.Read(r, order, &p) != nil || p.Length == 0 || int(p.Length)*8%int(a.Header.Bits) != 0 {
			return ErrInvalid
		}
		data := make([]byte, p.Length)
		if _, err := io.ReadFull(r, data); err != nil {
			return err
		}
		if err := fn(p, data); err != nil {
			return err
		}
	}
	return nil
}

// Peek is only a bounded lookup hint. Read authenticates the payload against
// its checksum before any packet can be exported.
func Peek(r io.ReaderAt, size int64) (Header, error) {
	var h Header
	if !Present(r, size) {
		return h, ErrMissing
	}
	var length [4]byte
	if _, err := r.ReadAt(length[:], size-8); err != nil {
		return h, err
	}
	n := int64(order.Uint32(length[:]))
	if n > size || n > limit+256 || n <= int64(24+binary.Size(h)+40) {
		return h, ErrInvalid
	}
	if binary.Read(io.NewSectionReader(r, size-n+24, int64(binary.Size(h))), order, &h) != nil || !h.valid() {
		return Header{}, ErrInvalid
	}
	return h, nil
}
func (a *Archive) HasPackets() bool { return a.payload.Len() > 0 }
