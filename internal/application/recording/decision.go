// Package recording decides whether a stream should write recordings. It does
// not own media subscriptions, recorder tasks, or file/index persistence.
package recording

type StreamState uint8

const (
	StreamUnknown StreamState = iota
	StreamLive
	StreamDown
)

type StopCause uint8

const (
	KeepTask StopCause = iota
	PublisherDown
	RecordingInactive
)

type Input struct {
	Stream          StreamState
	PlanActive      bool
	EventActive     bool
	TaskRunning     bool
	ExplicitDerived bool
}

type Decision struct {
	// Live streams can have a pre-existing group subscription. When true,
	// update its disk-writing switch before considering a separate task.
	UpdateGroup bool
	GroupWrites bool
	EnsureTask  bool
	StopTask    StopCause
}

// Decide uses only the current observations. An unknown publisher state
// cannot start a new task or stop one as offline. An explicitly requested
// derived recording does not require a plan, but still stops on stream loss.
func Decide(in Input) Decision {
	wanted := Wanted(in.PlanActive, in.EventActive)
	live := in.Stream == StreamLive
	d := Decision{
		UpdateGroup: live,
		GroupWrites: live && wanted,
		EnsureTask:  live && wanted && !in.TaskRunning,
	}
	if in.TaskRunning {
		switch {
		case in.Stream == StreamDown:
			d.StopTask = PublisherDown
		case !wanted && !in.ExplicitDerived:
			d.StopTask = RecordingInactive
		}
	}
	return d
}

// Wanted combines independent reasons to write disk for an automatic task.
func Wanted(plan, event bool) bool { return plan || event }
