package jt1078

import (
	"bytes"
	"testing"

	"github.com/q191201771/lalmax/recordaudio"
)

func TestJTPrivateAudio(t *testing.T) {
	host := newFakeHost()
	session, err := host.AddCustomizePubSession("cam")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := recordaudio.Parse("jt8:G726-32")
	var got []byte
	unsub := recordaudio.Subscribe("cam", p, func(_ uint32, ms int64, data []byte) {
		if ms != 20 {
			t.Fatal(ms)
		}
		got = append(got, data...)
	})
	defer unsub()
	ch := make(chan Packet, 3)
	ch <- Packet{Flag: Flag{PT: PTH264}, DataType: DataTypeI, Timestamp: 1000, Body: []byte{0x65, 1}}
	ch <- Packet{Flag: Flag{PT: PTG726}, Seq: 1, DataType: DataTypeA, Timestamp: 1020, SubcontractType: SubcontractTypeFirst, Body: []byte{1, 2}}
	ch <- Packet{Flag: Flag{PT: PTG726}, Seq: 2, DataType: DataTypeA, Timestamp: 1020, SubcontractType: SubcontractTypeLast, Body: []byte{3, 4}}
	close(ch)
	publish(host, session, "cam", ch)
	if !bytes.Equal(got, []byte{1, 2, 3, 4}) || len(session.(*fakePub).snapshot()) != 1 {
		t.Fatal(got)
	}
}
