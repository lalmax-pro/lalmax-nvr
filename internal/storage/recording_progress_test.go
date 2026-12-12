package storage

import "testing"

func TestIssue259StreamLease(t *testing.T) {
	m := &Manager{}
	late := m.BeginWriter("old", "B", "probe")
	defer late.Release()
	a := m.BeginWriter("pure", "B", "rtsp")
	b := m.BeginWriter("camera", "B", "embedded")
	if !a.Admit() || !b.Admit() || a.Admit() {
		t.Fatal("writer fencing failed")
	}
	a.Release()
	if !b.Admit() {
		t.Fatal("late release removed successor")
	}
	b.Release()
	if a.Admit() || b.Admit() || late.Admit() {
		t.Fatal("retired writer resurrected")
	}
}
