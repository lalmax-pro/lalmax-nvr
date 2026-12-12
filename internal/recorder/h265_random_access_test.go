package recorder

import (
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/stretchr/testify/require"
)

func TestH265RecorderStartsAndRotatesAtCRA(t *testing.T) {
	mgr := newTestManager(t)
	rec := NewH265Recorder(H265Config{CameraID: "cra", SegmentDur: time.Minute, RingBufCap: 32}, mgr)
	// Drive the writer synchronously, so assertions do not depend on wall-clock
	// delivery or RTSP buffering. Slice bodies are only needed for MP4 sample tables.
	write := func(nals ...[]byte) {
		t.Helper()
		rec.frameCh = make(chan videoQueuedFrame, len(nals))
		for _, nal := range nals {
			rec.frameCh <- videoQueuedFrame{nalus: [][]byte{nal}}
		}
		close(rec.frameCh)
		rec.writeFrames(make(chan struct{}))
	}
	cra := []byte{21 << 1, 1, 0x80, 0x11}
	rasl := []byte{8 << 1, 1, 0x80, 0x22}
	trail := []byte{1 << 1, 1, 0x80, 0x33}
	write(testVPS265, testSPS265, testPPS265, trail, cra, rasl, trail)
	require.NotNil(t, rec.muxer, "a mid-stream recorder must start at CRA")
	require.Equal(t, 2, rec.frameCount, "drop dependent pre-roll and initial RASL")
	rec.pendingRotate = true
	write(cra, rasl, trail)
	require.Equal(t, 2, rec.frameCount, "new CRA segment drops its leading RASL")
	rec.closeCurrentSegment()
	files, err := mgr.ListFiles("cra")
	require.NoError(t, err)
	require.Len(t, files, 2)
	for _, path := range files {
		info, err := merge.ParseSegment(path)
		require.NoError(t, err)
		require.EqualValues(t, 2, info.SampleCount)
	}
}

func TestH265RTSPWriterKeepsWholeTimedPicture(t *testing.T) {
	store := newTestManager(t)
	rec := NewH265Recorder(H265Config{CameraID: "hevc-timed", SegmentDur: time.Minute, rtspSourceClock: true}, store)
	rec.frameCh = make(chan videoQueuedFrame, 4)
	rec.frameCh <- videoQueuedFrame{nalus: [][]byte{testVPS265, testSPS265, testPPS265}}
	idr := []byte{19 << 1, 1, 0x80, 0x11}
	trail := []byte{1 << 1, 1, 0x80, 0x22}
	secondSlice := []byte{1 << 1, 1, 0x00, 0x33}
	for i, f := range []struct {
		nalus [][]byte
		pts   time.Duration
	}{
		{[][]byte{idr}, 0},
		{[][]byte{trail, secondSlice}, 80 * time.Millisecond},
		{[][]byte{trail, secondSlice}, 40 * time.Millisecond},
	} {
		rec.frameCh <- videoQueuedFrame{nalus: f.nalus, dts: time.Duration(i) * 40 * time.Millisecond,
			pts: f.pts, sourceTime: true, hasDTS: true}
	}
	close(rec.frameCh)
	rec.writeFrames(make(chan struct{}))
	rec.closeCurrentSegment()
	files, err := store.ListFiles("hevc-timed")
	require.NoError(t, err)
	require.Len(t, files, 1)
	seg, err := merge.ParseSegment(files[0])
	require.NoError(t, err)
	require.Len(t, seg.Samples, 3, "one sample per picture, not per slice")
	require.EqualValues(t, 8+len(trail)+len(secondSlice), seg.Samples[1].Size)
	for i, want := range []int64{0, 40, -40} {
		require.Equal(t, want, seg.Samples[i].CompositionOffset)
		require.EqualValues(t, 40, seg.Samples[i].Duration)
	}
}
