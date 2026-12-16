package httpfmp4

import (
	"testing"
	"time"

	"github.com/q191201771/lal/pkg/base"
)

func TestSlowSubscriberDisconnectsWithoutBlocking(t *testing.T) {
	session := NewHttpFmp4Session("live", "slow")
	session.live = make(chan base.RtmpMsg, 1)
	m := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: 8}, Payload: []byte{0x70, 1}}
	session.OnMsg(m)
	m.Payload[1] = 2
	returned := make(chan struct{})
	go func() { session.OnMsg(m); close(returned) }()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("publisher blocked")
	}
	select {
	case <-session.done:
	default:
		t.Fatal("slow viewer still connected")
	}
	if (<-session.live).Payload[1] != 1 {
		t.Fatal("source reused queued payload")
	}
}

func TestSourceEndDrainsQueue(t *testing.T) {
	session := NewHttpFmp4Session("live", "eof")
	session.OnMsg(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdMetadata}})
	session.OnStop()
	session.run(nil)
	if len(session.live) > 0 {
		t.Fatal("undelivered live message")
	}
}
