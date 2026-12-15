package recorder

import (
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/q191201771/lal/pkg/base"
)

// A coded video packet is a single sample even when it carries several
// slices. The writer keeps decoder configuration and generation per session.
// Times are normalized to nanoseconds; duration is finalized by the next DTS.
type videoUnit struct {
	nals     [][]byte
	dts, pts time.Duration
	key      bool
}

func decodeUnit(codec string, msg base.RtmpMsg) (videoUnit, bool) {
	var u videoUnit
	nals, ok := videoNALUs(msg)
	if !ok {
		return u, false
	}
	dts, pts, ok := media.RTMPVideoTimes(msg)
	if !ok {
		return u, false
	}
	u.nals, u.dts, u.pts = nals, dts, pts
	picture := false
	for _, n := range nals {
		if len(n) == 0 || n[0]&128 != 0 {
			return videoUnit{}, false
		}
		k, v := isVCL(codec, n)
		if !v {
			continue
		}
		if len(n) < 2 {
			return videoUnit{}, false
		}
		// Reject orphaned continuation slices at a random-access boundary.
		// H264 first_mb_in_slice=0 begins with 1; HEVC uses an explicit flag.
		if k && !picture {
			if codec == "h265" {
				if len(n) < 3 || n[2]&128 == 0 {
					return videoUnit{}, false
				}
			} else if n[1]&128 == 0 {
				return videoUnit{}, false
			}
		}
		if picture && k != u.key {
			return videoUnit{}, false
		}
		u.key = k
		picture = true
	}
	return u, picture
}

// FLV millisecond clocks wrap after about 49.7 days. Only cross the wrap
// boundary for adjacent timestamps. A publisher reset is a discontinuity.
func extendClock(raw uint32, previous time.Duration) time.Duration {
	const cycle = time.Duration(1<<32) * time.Millisecond
	current := previous/cycle*cycle + time.Duration(raw)*time.Millisecond
	if delta := current + cycle - previous; delta > 0 && delta <= 30*time.Second {
		return current + cycle
	}
	if current >= cycle && current-previous > cycle-30*time.Second {
		return current - cycle
	}
	return current
}
