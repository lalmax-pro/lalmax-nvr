package logic

import (
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
	"testing"
)

func TestSharedSnapshotContinuesOnLiveDelta(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	audiopipe.SetEnabled(true)
	g := newTestGroup("shared-gop")
	defer g.OnStop()
	g.OnMsg(videoSeqHeader(1))
	g.OnMsg(videoKeyNalu(2))
	a := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: 8}, Payload: []byte{0x70, 0x55}}
	g.OnMsg(a)
	var first *base.RtmpMsg
	for _, id := range []string{"one", "two"} {
		sub := &recordSubscriber{}
		snapshot, ok := g.AddSubscriberWithSnapshot(SubscriberInfo{SubscriberID: id}, sub)
		if !ok || len(snapshot) < 3 || snapshot[2].Audio == nil {
			t.Fatal("missing shared frame")
		}
		if first != nil && first.Audio != snapshot[2].Audio {
			t.Fatal("snapshot lost cached conversion")
		}
		first = &snapshot[2]
		g.OnMsg(videoInterNalu(3))
		g.OnMsg(a)
		if sub.len() != 2 || sub.msgs[1].Audio == first.Audio {
			t.Fatal("live GOP gap or stale frame")
		}
	}
}
func TestTruncatedSnapshotWaitsForIDR(t *testing.T) {
	g := newTestGroup("truncated-gop")
	defer g.OnStop()
	g.gopCache.singleGopMaxFrameNum = 2
	g.OnMsg(videoSeqHeader(1))
	g.OnMsg(videoKeyNalu(2))
	g.OnMsg(videoInterNalu(3))
	g.OnMsg(videoInterNalu(4))
	sub := &recordSubscriber{}
	snapshot, ok := g.AddSubscriberWithSnapshot(SubscriberInfo{SubscriberID: "viewer"}, sub)
	g.OnMsg(videoInterNalu(5))
	if !ok || len(snapshot) != 0 || sub.len() != 0 {
		t.Fatal("replayed broken GOP")
	}
	g.OnMsg(videoKeyNalu(6))
	if sub.len() != 2 {
		t.Fatal("did not recover at IDR")
	}
}
