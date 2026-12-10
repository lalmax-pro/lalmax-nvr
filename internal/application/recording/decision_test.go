package recording

import "testing"

func TestDecide(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   Input
		want Decision
	}{
		{"live without plan", Input{Stream: StreamLive}, Decision{UpdateGroup: true}},
		{"live with active plan", Input{Stream: StreamLive, PlanActive: true}, Decision{UpdateGroup: true, GroupWrites: true, EnsureTask: true}},
		{"event starts live stream", Input{Stream: StreamLive, EventActive: true}, Decision{UpdateGroup: true, GroupWrites: true, EnsureTask: true}},
		{"running task is not started again", Input{Stream: StreamLive, PlanActive: true, TaskRunning: true}, Decision{UpdateGroup: true, GroupWrites: true}},
		{"event expiry stops an ordinary task", Input{Stream: StreamLive, TaskRunning: true}, Decision{UpdateGroup: true, StopTask: RecordingInactive}},
		{"explicit task survives without a plan", Input{Stream: StreamLive, TaskRunning: true, ExplicitDerived: true}, Decision{UpdateGroup: true}},
		{"offline task stops despite plan or explicit owner", Input{Stream: StreamDown, PlanActive: true, TaskRunning: true, ExplicitDerived: true}, Decision{StopTask: PublisherDown}},
		{"offline plan cannot start a task", Input{Stream: StreamDown, PlanActive: true}, Decision{}},
		{"unknown liveness cannot start a task", Input{PlanActive: true}, Decision{}},
		{"unknown liveness keeps a wanted task", Input{PlanActive: true, TaskRunning: true}, Decision{}},
		{"unknown liveness still honors a known inactive plan", Input{TaskRunning: true}, Decision{StopTask: RecordingInactive}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Decide(tt.in); got != tt.want {
				t.Fatalf("Decide(%+v) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}
