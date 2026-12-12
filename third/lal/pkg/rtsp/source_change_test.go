package rtsp

import "testing"

func TestRelayPullSourceChangeFencesOldClock(t *testing.T) {
	changes := 0
	s := &BaseInSession{onRTPSourceChange: func() { changes++ }}
	if !s.acceptRTPSource(true, 0) || !s.acceptRTPSource(false, 17) ||
		!s.acceptRTPSource(true, 0) || !s.acceptRTPSource(false, 17) {
		t.Fatal("initial audio and video SSRCs are independent and stable")
	}
	if s.acceptRTPSource(true, 2) || s.acceptRTPSource(false, 17) ||
		s.acceptRTPSource(true, 3) || changes != 1 {
		t.Fatalf("the source change must close the whole RTP timeline once; got %d changes", changes)
	}
	regular := &BaseInSession{}
	if !regular.acceptRTPSource(false, 17) || !regular.acceptRTPSource(false, 18) {
		t.Fatal("non-relay inputs must retain their existing behavior")
	}
}
