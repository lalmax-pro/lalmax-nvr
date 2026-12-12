// Package recordaudio carries explicitly identified private audio from an
// embedded publisher to its recorder. It is never advertised as FLV audio.
package recordaudio

import (
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

type Profile struct {
	Protocol        string
	Bits, HighFirst uint8
}

func Parse(value string) (Profile, bool) {
	proto, codec, ok := strings.Cut(value, ":")
	if !ok || (proto != "gb96" && proto != "jt8") {
		return Profile{}, false
	}
	p := Profile{Protocol: proto}
	if strings.HasPrefix(codec, "AAL2-") {
		p.HighFirst = 1
		codec = strings.TrimPrefix(codec, "AAL2-")
	}
	for bits := 2; bits <= 5; bits++ {
		if codec == "G726-"+strconv.Itoa(bits*8) {
			p.Bits = uint8(bits)
			return p, true
		}
	}
	return Profile{}, false
}

type Sink func(source uint32, ptsMS int64, data []byte)
type entry struct {
	protocol string
	receive  Sink
}

var sinks sync.Map
var serial atomic.Uint32

type Publisher struct{ id uint32 }

func Subscribe(stream string, p Profile, fn Sink) func() {
	e := &entry{p.Protocol, fn}
	sinks.Store(stream, e)
	return func() { sinks.CompareAndDelete(stream, e) }
}
func (pub *Publisher) Send(stream, protocol string, ptsMS int64, b []byte) bool {
	v, ok := sinks.Load(stream)
	if !ok || v.(*entry).protocol != protocol {
		return false
	}
	if pub.id == 0 {
		pub.id = serial.Add(1)
	}
	v.(*entry).receive(pub.id, ptsMS, b)
	return true
}
