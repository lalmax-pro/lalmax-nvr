package main

import (
	"testing"

	lalmaxserver "github.com/q191201771/lalmax/server"
)

func TestSFUOutputsFollowServerReplacement(t *testing.T) {
	current := new(lalmaxserver.LalMaxServer)
	first := current
	outputs := &nvrSFUOutputs{current: func() *lalmaxserver.LalMaxServer { return current }}
	old, owner := outputs.bind()
	_, same := outputs.bind()
	if owner != same || owner.Err() != nil {
		t.Fatal("same server unexpectedly retired")
	}
	current = nil
	unavailable, gap := outputs.bind()
	if owner.Err() == nil || gap.Err() != nil {
		t.Fatal("old server was not retired")
	}
	if _, err := unavailable.AddCustomizePubSession("offline"); err == nil {
		t.Fatal("accepted unavailable publisher")
	}
	current = new(lalmaxserver.LalMaxServer)
	next, active := outputs.bind()
	if gap.Err() == nil || active.Err() != nil || next.(*nvrSFUPublisher).server != current || old.(*nvrSFUPublisher).server != first {
		t.Fatal("incorrect server binding")
	}
	if _, err := old.AddCustomizePubSession("stale"); err == nil {
		t.Fatal("accepted retired server")
	}
}
