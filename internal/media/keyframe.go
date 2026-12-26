package media

import (
	"errors"
	"strconv"
	"time"

	maxlogic "github.com/q191201771/lalmax/logic"
)

// Keyframe contains an independently decodable Annex B picture, prefixed
// with its matching parameter sets. ReceivedAt uses the local ingress clock.
type Keyframe struct {
	Codec      string
	Data       []byte
	ReceivedAt time.Time
	Generation string
}

// SnapshotKeyframe never waits for a publisher or falls back to another app.
func (e *EmbeddedLalmax) SnapshotKeyframe(appName, streamID string, maxAge time.Duration) (Keyframe, error) {
	key := maxlogic.NewStreamKey(appName, streamID)
	ok, group := maxlogic.GetGroupManagerInstance().GetGroup(key)
	if !ok || group.Key() != key {
		return Keyframe{}, ErrStreamStopped
	}
	cached, ok := group.LatestKeyframe(maxAge)
	if !ok {
		return Keyframe{}, errors.New("no recent keyframe")
	}
	headers := rtmpVideoToFrames(cached.Header, true)
	pictures := rtmpVideoToFrames(cached.Picture, true)
	if len(pictures) != 1 || len(headers) < 2 || headers[0].Codec != pictures[0].Codec || (pictures[0].Codec == "h265" && len(headers) != 3) {
		return Keyframe{}, errors.New("missing or mismatched video parameters")
	}
	picture := pictures[0]
	data := make([]byte, 0, len(cached.Header.Payload)+len(cached.Picture.Payload))
	for _, param := range headers {
		if len(param.Data) <= len(annexBStartCode) {
			return Keyframe{}, errors.New("empty video parameter set")
		}
		data = append(data, param.Data...)
	}
	randomAccess := false
	for _, nal := range picture.NALUs {
		if len(nal) == 0 {
			continue
		}
		randomAccess = randomAccess || isVideoKeyframeNALU(nal, picture.Codec == "h265")
		data = append(data, annexBStartCode...)
		data = append(data, nal...)
	}
	if !randomAccess {
		return Keyframe{}, errors.New("missing random access picture")
	}
	return Keyframe{Codec: picture.Codec, Data: data, ReceivedAt: cached.ReceivedAt, Generation: strconv.FormatUint(cached.Generation, 10)}, nil
}
