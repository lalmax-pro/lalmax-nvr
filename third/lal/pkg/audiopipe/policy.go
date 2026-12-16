package audiopipe

import "sync/atomic"

// Enabled is an opt-in process policy. Capture it at an output boundary so a
// settings update cannot change the codec of an open file or negotiated track.
var enabled atomic.Bool

func Enabled() bool      { return enabled.Load() }
func SetEnabled(on bool) { enabled.Store(on) }
