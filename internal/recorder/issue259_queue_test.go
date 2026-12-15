package recorder

import (
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/stretchr/testify/require"
)

func queueFixture(t *testing.T) (*recSession, recordingSink) {
	t.Helper()
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	sink := make(recordingSink, 5)
	s := &recSession{cameraID: "A", store: store, db: sink, codec: "h264", sps: groupTestSPS, pps: groupTestPPS, segDur: time.Hour, queue: recordQueue(1)}
	s.writing.Store(true)
	return s, sink
}

func queueFrame(ms uint32, key bool) base.RtmpMsg {
	n := byte(0x41)
	if key {
		n = 0x65
	}
	return rtmpVideo(ms, 0, base.RtmpAvcPacketTypeNalu, key, naluAVCC([]byte{n, 0x88, 0x80}))
}

func TestIssue259OrderedQueueGap(t *testing.T) {
	s, sink := queueFixture(t)
	sub := &recSubscriber{s: s}
	sub.OnMsg(queueFrame(0, true))
	sub.OnMsg(queueFrame(40, false)) // dropped behind an older IDR
	s.drain()
	sub.OnMsg(queueFrame(80, false))
	s.drain()
	sub.OnMsg(queueFrame(120, true))
	s.drain()
	s.closeSegment()
	require.NoError(t, s.writeErr)
	require.Len(t, sink, 2)
	before, after := <-sink, <-sink
	require.Equal(t, 1, before.FrameCount)
	require.Empty(t, before.GapReason)
	require.Equal(t, 1, after.FrameCount)
	require.Equal(t, "queue_overflow", after.GapReason)
}

func TestIssue259PauseDoesNotReplay(t *testing.T) {
	s, sink := queueFixture(t)
	s.handle(queueFrame(0, true))
	s.handle(queueFrame(40, false))
	s.writing.Store(false)
	s.handle(queueFrame(80, false))
	s.writing.Store(true)
	s.handle(queueFrame(120, false))
	s.handle(queueFrame(160, true))
	s.closeSegment()
	require.NoError(t, s.writeErr)
	require.Len(t, sink, 2)
	require.Equal(t, 2, (<-sink).FrameCount)
	require.Equal(t, 1, (<-sink).FrameCount)
}

func TestIssue259CaptureBeforeQueue(t *testing.T) {
	s, sink := queueFixture(t)
	sub := &recSubscriber{s: s}
	start := time.Now()
	sub.OnMsg(queueFrame(0, true))
	end := time.Now()
	time.Sleep(10 * time.Millisecond)
	s.drain()
	s.closeSegment()
	require.NoError(t, s.writeErr)
	require.Len(t, sink, 1)
	require.WithinRange(t, (<-sink).StartedAt, start, end)
}

func TestIssue259PauseSealsIdleQueue(t *testing.T) {
	s, sink := queueFixture(t)
	s.streamID = "A"
	w := NewGroupWriter(nil, nil, nil, nil, time.Hour)
	w.sessions["A"] = s
	sub := &recSubscriber{s: s}
	sub.OnMsg(queueFrame(0, true)) // fill media capacity before the consumer runs
	w.SetWriting("A", false)
	w.SetWriting("A", true)
	w.SetWriting("A", false)
	s.drain() // upstream silent; no next packet to trigger a close
	require.NoError(t, s.writeErr)
	require.Len(t, sink, 1)
	require.Equal(t, 1, (<-sink).FrameCount)
	require.Nil(t, s.mux)
	require.Zero(t, s.queueDrops.Load())
}

func TestIssue259LiveLossIndependent(t *testing.T) {
	s, sink := queueFixture(t)
	s.queue = recordQueue(8)
	s.liveQueue = make(chan queuedMedia, 2)
	s.stop = make(chan struct{})
	s.liveCodec = "h264"
	s.hub = model.NewStreamHub()
	got := make(chan int64, 8)
	require.NoError(t, s.hub.Subscribe("viewer", func(pts int64, _ [][]byte) { got <- pts }))
	defer s.hub.Unsubscribe("viewer")
	sub := &recSubscriber{s: s}
	sub.OnMsg(queueFrame(0, true))
	sub.OnMsg(queueFrame(40, false))
	sub.OnMsg(queueFrame(80, false)) // only live queue overflows
	done := make(chan struct{})
	go func() { defer close(done); s.liveLoop() }()
	defer func() { s.halt(); <-done }()
	expect := func(want int64) {
		t.Helper()
		select {
		case pts := <-got:
			require.Equal(t, want, pts)
		case <-time.After(time.Second):
			t.Fatal("missing live frame")
		}
	}
	expect(0)
	expect(40)
	sub.OnMsg(queueFrame(120, false))
	sub.OnMsg(queueFrame(160, true))
	expect(160)
	s.drain()
	s.closeSegment()
	require.NoError(t, s.writeErr)
	require.Len(t, sink, 1)
	require.Equal(t, 5, (<-sink).FrameCount)
	require.Zero(t, s.queueDrops.Load())
}

// Keep the disk consumer stalled for 3,000 frames (120 s of media) while
// two live consumers continue to receive every frame. Then recover at IDR.
func TestIssue259SustainedPressure(t *testing.T) {
	s, sink := queueFixture(t)
	s.stop = make(chan struct{})
	s.liveQueue = make(chan queuedMedia, 16)
	s.liveCodec = "h264"
	s.hub = model.NewStreamHub()
	sub := &recSubscriber{s: s}
	done := make(chan struct{})
	go func() { defer close(done); s.liveLoop() }()
	defer func() { s.halt(); <-done }()
	var viewers []chan int64
	for _, id := range []string{"first", "second"} {
		received := make(chan int64, 2)
		require.NoError(t, s.hub.Subscribe(id, func(pts int64, _ [][]byte) { received <- pts }))
		defer s.hub.Unsubscribe(id)
		viewers = append(viewers, received)
	}
	deadline := time.After(10 * time.Second)
	for i := 0; i <= 3000; i++ {
		sub.OnMsg(queueFrame(uint32(i*40), i%25 == 0))
		for _, ch := range viewers {
			select {
			case pts := <-ch:
				require.Equal(t, int64(i*40), pts)
			case <-deadline:
				t.Fatal("blocked live delivery")
			}
		}
	}
	require.EqualValues(t, 3000, s.queueDrops.Load())
	s.drain()
	sub.OnMsg(queueFrame(120040, false))
	s.drain()
	sub.OnMsg(queueFrame(121000, true))
	s.drain()
	s.closeSegment()
	require.NoError(t, s.writeErr)
	require.Len(t, sink, 2)
	require.Equal(t, 1, (<-sink).FrameCount)
	rec := <-sink
	require.Equal(t, "queue_overflow", rec.GapReason)
	require.Equal(t, 1, rec.FrameCount)
}
