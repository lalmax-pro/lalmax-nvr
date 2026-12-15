package recorder

import (
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/stretchr/testify/require"
)

func TestAdaptiveRTSPSparsePictureHoldsOnSourceClock(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			store := newTestManager(t)
			ch := make(chan videoQueuedFrame, 4)
			var params [][]byte
			var key, trail []byte
			var write func(chan struct{})
			var closeSegment func()
			gate := NewAdaptiveGate(time.Minute)
			if codec == "h264" {
				r := NewH264Recorder(H264Config{CameraID: codec, SegmentDur: time.Minute, rtspSourceClock: true, Adaptive: gate}, store)
				r.frameCh = ch
				params, key, trail = [][]byte{testSPS, testPPS}, testIDR, testP
				write, closeSegment = r.writeFrames, r.closeCurrentSegment
			} else {
				r := NewH265Recorder(H265Config{CameraID: codec, SegmentDur: time.Minute, rtspSourceClock: true, Adaptive: gate}, store)
				r.frameCh = ch
				params, key, trail = [][]byte{testVPS265, testSPS265, testPPS265}, testIDR265, hx265Trail
				write, closeSegment = r.writeFrames, r.closeCurrentSegment
			}
			ch <- videoQueuedFrame{nalus: params}
			ch <- videoQueuedFrame{nalus: [][]byte{key}, hasDTS: true, sourceTime: true}
			ch <- videoQueuedFrame{nalus: [][]byte{trail}, pts: 2 * time.Second, dts: time.Second, hasDTS: true, sourceTime: true}
			ch <- videoQueuedFrame{nalus: [][]byte{trail}, pts: time.Second, dts: 2 * time.Second, hasDTS: true, sourceTime: true}
			close(ch)
			write(make(chan struct{}))
			closeSegment()

			files, err := store.ListFiles(codec)
			require.NoError(t, err)
			require.Len(t, files, 1)
			info, err := merge.ParseSegment(files[0])
			require.NoError(t, err)
			require.Len(t, info.Samples, 1)
			require.True(t, info.Samples[0].IsKeyFrame)
			require.Equal(t, info.Timescale*2, info.Samples[0].Duration)
		})
	}
}
