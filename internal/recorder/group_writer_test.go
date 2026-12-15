package recorder

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	maxlogic "github.com/q191201771/lalmax/logic"
	"github.com/stretchr/testify/require"
)

func TestCameraUsesGroupRecording(t *testing.T) {
	require.True(t, CameraUsesGroupRecording(config.CameraConfig{Protocol: "rtsp", Encoding: "h264"}))
	require.True(t, CameraUsesGroupRecording(config.CameraConfig{Protocol: "xiaomi", Encoding: "h265"}))
	require.False(t, CameraUsesGroupRecording(config.CameraConfig{Protocol: "rtsp", Encoding: "mjpeg"}))
	require.False(t, CameraUsesGroupRecording(config.CameraConfig{Protocol: "http", Encoding: "jpeg"}))
	require.False(t, CameraUsesGroupRecording(config.CameraConfig{Protocol: "timelapse"}))
}

func TestGroupWriterWritesCTTS(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	w := NewGroupWriter(store, nil, nil, nil, time.Hour)
	g := &fakeGroup{}
	w.groups = singleGroup{name: "cam1", group: g}
	w.SetLookup(func(id string) (config.CameraConfig, bool) {
		if id != "cam1" {
			return config.CameraConfig{}, false
		}
		return config.CameraConfig{ID: "cam1", Protocol: "rtsp", Encoding: "h264", Enabled: true}, true
	})
	w.Attach("cam1")

	seq, err := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, err)
	g.push(base.RtmpMsg{
		Header:  base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo, TimestampAbs: 0, MsgLen: uint32(len(seq))},
		Payload: seq,
	})
	g.push(rtmpVideo(0, 40, base.RtmpAvcPacketTypeNalu, true, naluAVCC([]byte{0x65, 0x88, 0x80})))
	g.push(rtmpVideo(40, 0, base.RtmpAvcPacketTypeNalu, false, naluAVCC([]byte{0x41, 0x9a, 0x00})))

	require.Eventually(t, func() bool {
		attached, writing := w.State("cam1")
		return attached && writing && g.calls.Load() >= 3
	}, time.Second, 10*time.Millisecond)

	w.Close()
	var found bool
	_ = filepath.Walk(storeRoot(store), func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr == nil && bytesContains(raw, []byte("ctts")) {
			found = true
		}
		return nil
	})
	require.True(t, found, "expected an mp4 segment with a ctts box")
}

func TestGroupWriterPublishesLiveFramesWithoutRecording(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	w := NewGroupWriter(store, nil, nil, nil, time.Hour)
	g := &fakeGroup{}
	w.groups = singleGroup{name: "cam1", group: g}
	w.SetLookup(func(id string) (config.CameraConfig, bool) {
		return config.CameraConfig{ID: id, Protocol: "rtsp", Encoding: "h264", Enabled: true}, id == "cam1"
	})
	w.SetShouldWrite(func(string) bool { return false })
	w.Attach("cam1")

	_, _, _, _, hub, ready := w.StreamInfo("cam1")
	require.NotNil(t, hub)
	require.False(t, ready)
	frames := make(chan struct {
		pts int64
		au  [][]byte
	}, 1)
	require.NoError(t, hub.Subscribe("test", func(pts int64, au [][]byte) {
		frames <- struct {
			pts int64
			au  [][]byte
		}{pts: pts, au: au}
	}))

	seq, err := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, err)
	g.push(base.RtmpMsg{
		Header:  base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo, MsgLen: uint32(len(seq))},
		Payload: seq,
	})
	g.push(rtmpVideo(120, 0, base.RtmpAvcPacketTypeNalu, true, naluAVCC([]byte{0x65, 0x88, 0x80})))

	select {
	case frame := <-frames:
		require.Equal(t, int64(120), frame.pts)
		require.Len(t, frame.au, 1)
	case <-time.After(time.Second):
		t.Fatal("group writer did not publish the live video frame")
	}
	codec, sps, pps, _, _, ready := w.StreamInfo("cam1")
	require.True(t, ready)
	require.Equal(t, "h264", string(codec))
	require.NotEmpty(t, sps)
	require.NotEmpty(t, pps)
	w.Close()
}

type singleGroup struct {
	name  string
	group subscribeGroup
}

func (s singleGroup) Find(streamName string) (subscribeGroup, bool) {
	if streamName == s.name {
		return s.group, true
	}
	return nil, false
}

func (s singleGroup) Each(fn func(string)) { fn(s.name) }

type fakeGroup struct {
	mu    sync.Mutex
	sub   maxlogic.Subscriber
	calls atomic.Int64
}

func (f *fakeGroup) AddSubscriber(_ maxlogic.SubscriberInfo, subscriber maxlogic.Subscriber) {
	f.mu.Lock()
	f.sub = subscriber
	f.mu.Unlock()
}

func (f *fakeGroup) RemoveSubscriber(string) {
	f.mu.Lock()
	f.sub = nil
	f.mu.Unlock()
}

func (f *fakeGroup) push(msg base.RtmpMsg) {
	f.mu.Lock()
	sub := f.sub
	f.mu.Unlock()
	if sub == nil {
		return
	}
	f.calls.Add(1)
	sub.OnMsg(msg)
}

func rtmpVideo(dts, cts uint32, packetType byte, key bool, body []byte) base.RtmpMsg {
	payload := make([]byte, 5+len(body))
	if key {
		payload[0] = base.RtmpAvcKeyFrame
	} else {
		payload[0] = base.RtmpAvcInterFrame
	}
	payload[1] = packetType
	payload[2] = byte(cts >> 16)
	payload[3] = byte(cts >> 8)
	payload[4] = byte(cts)
	copy(payload[5:], body)
	return base.RtmpMsg{
		Header:  base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo, TimestampAbs: dts, MsgLen: uint32(len(payload))},
		Payload: payload,
	}
}

func naluAVCC(nalu []byte) []byte {
	buf := make([]byte, 4+len(nalu))
	binary.BigEndian.PutUint32(buf, uint32(len(nalu)))
	copy(buf[4:], nalu)
	return buf
}

func bytesContains(b, sub []byte) bool {
	return len(sub) == 0 || (len(b) >= len(sub) && indexOf(b, sub) >= 0)
}

func indexOf(b, sub []byte) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		match := true
		for j := range sub {
			if b[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func storeRoot(s *storage.Manager) string {
	return s.RootDir()
}

var groupTestSPS = []byte{0x67, 0x42, 0xc0, 0x1e, 0xd9, 0x00, 0xa0, 0x47, 0xfe, 0xc8}
var groupTestPPS = []byte{0x68, 0xce, 0x38, 0x80}

type recordingSink chan model.Recording

func (sink recordingSink) InsertRecordingWithRetry(_ context.Context, r *model.Recording, _ int, _ time.Duration) error {
	sink <- *r
	return nil
}

func TestGroupWriterRebindKeepsOwnerAndRetiresOldGeneration(t *testing.T) {
	alpha, beta := &fakeGroup{}, &fakeGroup{}
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	w := NewGroupWriter(store, nil, nil, nil, time.Hour)
	t.Cleanup(w.Close)
	sink := make(recordingSink, 4)
	w.db = sink
	w.groups = covFinder{names: []string{"alpha", "beta"}, groups: map[string]subscribeGroup{"alpha": alpha, "beta": beta}}
	cam := config.CameraConfig{ID: "camera", StreamID: "alpha", Protocol: "rtsp", Encoding: "h264", Enabled: true}
	w.SetLookup(func(streamID string) (config.CameraConfig, bool) { return cam, streamID == cam.StreamID })
	seq, err := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, err)
	feed := func(g *fakeGroup) {
		g.push(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: seq})
		g.push(rtmpVideo(0, 0, base.RtmpAvcPacketTypeNalu, true, naluAVCC([]byte{0x65, 0x88, 0x80})))
	}
	w.Sync()
	old := w.sessions[cam.ID]
	require.NotNil(t, old)
	require.Equal(t, "alpha", old.streamID)
	feed(alpha)

	before := cam
	cam.StreamID = "beta"
	w.AttachCamera(cam)
	select {
	case item := <-sink:
		require.Equal(t, [2]string{"camera", "alpha"}, [2]string{item.CameraID, item.StreamID})
	default:
		t.Fatal("old writer did not finish before attaching beta")
	}
	replacement := w.sessions[cam.ID]
	require.NotNil(t, replacement)
	require.Equal(t, "beta", replacement.streamID)
	// Delayed attach/stop from the previous binding must not replace beta.
	w.AttachCamera(before)
	(&recSubscriber{s: old}).OnStop()
	w.onEvent(context.Background(), media.Event{Type: media.EventPublisherStopped, StreamID: "alpha"})
	w.Sync()
	require.Same(t, replacement, w.sessions[cam.ID])
	require.False(t, replacement.stopped())
	feed(beta)
	w.Close()
	select {
	case item := <-sink:
		require.Equal(t, [2]string{"camera", "beta"}, [2]string{item.CameraID, item.StreamID})
	default:
		t.Fatal("new writer did not finalize a segment")
	}
}

func TestGroupWriterAttachCannotUseAnUnpermittedIntent(t *testing.T) {
	w := NewGroupWriter(nil, nil, nil, nil, time.Hour)
	t.Cleanup(w.Close)
	w.groups = singleGroup{name: "alias", group: &fakeGroup{}}
	w.SetWriteGuard(func(string, string) bool { return false })
	w.SetStreamWriting("camera", "alias", true)
	w.AttachCamera(config.CameraConfig{
		ID: "camera", StreamID: "alias", Protocol: "rtsp", Encoding: "h264", Enabled: true,
	})
	attached, writing := w.State("camera")
	require.True(t, attached, "live subscription survives")
	require.False(t, writing, "a cached plan intent cannot bypass pause or handoff")
}

func TestIssue259LiveWhileIndexBlocked(t *testing.T) {
	store, e := storage.NewManager(t.TempDir())
	require.NoError(t, e)
	w := NewGroupWriter(store, nil, nil, nil, time.Hour)
	g := &fakeGroup{}
	w.groups = singleGroup{name: "cam", group: g}
	sink := make(recordingSink)
	w.db = sink
	w.SetShouldWrite(func(string) bool { return true })
	w.AttachCamera(config.CameraConfig{ID: "cam", Protocol: "rtsp", Encoding: "h264", Enabled: true})
	// No receiver until after the next live frame: indexing cannot finish.
	t.Cleanup(func() {
		go func() {
			for range sink {
			}
		}()
		w.Close()
		close(sink)
	})
	_, _, _, _, hub, _ := w.StreamInfo("cam")
	require.NotNil(t, hub)
	got := make(chan int64, 8)
	require.NoError(t, hub.Subscribe("live", func(pts int64, _ [][]byte) { got <- pts }))
	seq, e := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, e)
	g.push(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: seq})
	send := func(ts uint32) {
		g.push(rtmpVideo(ts, 0, base.RtmpAvcPacketTypeNalu, true, naluAVCC([]byte{0x65, 0x88, 0x80})))
	}
	send(0)
	require.Eventually(t, func() bool { return store.RecordingProgress("cam", "cam").Phase == "writing" }, time.Second, time.Millisecond)
	w.Rotate("cam")
	send(40)
	send(80)
	for _, ts := range []int64{0, 40, 80} {
		select {
		case pts := <-got:
			require.Equal(t, ts, pts)
		case <-time.After(time.Second):
			t.Fatal("live blocked by index")
		}
	}
	select {
	case rec := <-sink:
		require.NotNil(t, rec.Source)
	case <-time.After(time.Second):
		t.Fatal("expected index attempt")
	}
}

func TestIssue259BurstSnapshot(t *testing.T) {
	ctx := context.Background()
	db, e := storage.New(filepath.Join(t.TempDir(), "index.db"))
	require.NoError(t, e)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "C", "C", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "C", "A"))
	b, e := db.GetStreamBinding(ctx, "A")
	require.NoError(t, e)
	store, e := storage.NewManager(t.TempDir())
	require.NoError(t, e)
	obs := store.BeginWriter("C", "A", "embedded")
	defer obs.Release()
	s := &recSession{obs: obs, cameraID: "C", streamID: "A", db: db, store: store, segDur: time.Second, codec: "h264", sps: groupTestSPS, pps: groupTestPPS}
	send := func(i int) {
		key := i%25 == 0
		n := byte(0x41)
		if key {
			n = 0x65
		}
		s.apply(rtmpVideo(uint32(i*40), 0, base.RtmpAvcPacketTypeNalu, key, naluAVCC([]byte{n, 0x88, 0x80})))
	}
	for i := 0; i < 50; i++ {
		send(i)
	}
	require.NoError(t, db.SetCameraStream(ctx, "C", "B"))
	s.closeSegment()
	require.NoError(t, s.writeErr)
	rows, e := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "C"})
	require.NoError(t, e)
	require.Len(t, rows, 2)
	for _, r := range rows {
		require.Equal(t, "A", r.StreamID)
		require.Equal(t, 25, r.FrameCount)
		require.Equal(t, 1.0, r.Duration)
		require.NotNil(t, r.Source)
		require.Equal(t, b.Revision, r.Source.BindingRevision)
		require.Equal(t, model.TrackClock{TimebaseHz: 1000, Source: "mapped_dts", Valid: true}, r.Source.VideoClock)
		require.False(t, r.Source.AudioClock.Valid)
		require.NotEmpty(t, r.Source.TrackHash)
		require.FileExists(t, r.FilePath)
	}
	require.Equal(t, time.Second, rows[0].StartedAt.Sub(rows[1].StartedAt).Abs())
	send(50)
	require.ErrorIs(t, s.writeErr, storage.ErrCameraStreamBindingChanged)
	require.NoError(t, db.SetCameraStream(ctx, "C", "A"))
	s.writeErr = nil
	send(75)
	require.ErrorIs(t, s.writeErr, storage.ErrCameraStreamBindingChanged, "old session must not adopt new revision")
}

func TestIssue259PrerollAndWrap(t *testing.T) {
	store, e := storage.NewManager(t.TempDir())
	require.NoError(t, e)
	sink := make(recordingSink, 3)
	s := &recSession{cameraID: "A", store: store, db: sink, codec: "h264", sps: groupTestSPS, pps: groupTestPPS, segDur: 80 * time.Millisecond}
	send := func(i int) {
		key := i%2 == 0
		n := byte(0x41)
		if key {
			n = 0x65
		}
		s.handle(rtmpVideo(uint32((1<<32)-40+i*40), 0, base.RtmpAvcPacketTypeNalu, key, naluAVCC([]byte{n, 0x88, 0x80})))
	}
	send(0)
	held := s.heldAt
	send(1)
	s.writing.Store(true)
	send(2)
	send(3)
	s.closeSegment()
	require.Len(t, sink, 2)
	a, b := <-sink, <-sink
	require.Equal(t, held, a.StartedAt)
	require.Equal(t, a.EndedAt, b.StartedAt)
	require.Equal(t, .08, a.Duration)
	require.Equal(t, .08, b.Duration)
}

type reviewFrames struct {
	*stubTaskEngine
	sub *hxSub
}

func (e *reviewFrames) SubscribeFrames(context.Context, media.SubscribeFramesRequest) (media.FrameSubscription, error) {
	return e.sub, nil
}

func reviewWriter(t *testing.T, stream string) (*TaskManager, *storage.DB, *storage.Manager, *hxSub) {
	ctx := t.Context()
	db, err := storage.New(filepath.Join(t.TempDir(), "review.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "source", "source", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "source", "source"))
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	sub := &hxSub{ch: make(chan media.MediaFrame, 64), errc: make(chan error)}
	engine := &reviewFrames{&stubTaskEngine{info: &media.StreamInfo{StreamID: stream, VideoCodec: "h264", Active: true}}, sub}
	tasks := NewTaskManager(engine, store, db, nil, nil, time.Hour)
	t.Cleanup(tasks.StopAll)
	tasks.SetOwnerFunc(func(string) StreamOwner {
		return StreamOwner{CameraID: "source", Encoding: "h264", AudioEnabled: stream != "source"}
	})
	return tasks, db, store, sub
}

func feedReviewFrames(t *testing.T, sub *hxSub, store *storage.Manager, stream string) {
	sub.ch <- media.MediaFrame{ReceivedAt: time.Now(), Kind: media.FrameAudio, Codec: "aac", IsSeqHeader: true, Data: []byte{0x12, 0x10}}
	for _, nal := range [][]byte{testSPS, testPPS, testIDR} {
		sub.ch <- media.MediaFrame{ReceivedAt: time.Now(), Kind: media.FrameVideo, Codec: "h264", IsKey: true, Data: annexB(nal)}
	}
	for i := 1; i <= 12; i++ {
		ts := time.Duration(i) * 40 * time.Millisecond
		sub.ch <- media.MediaFrame{ReceivedAt: time.Now(), Kind: media.FrameAudio, Codec: "aac", PTS: ts, Data: []byte{1, 2, 3}}
		sub.ch <- media.MediaFrame{ReceivedAt: time.Now(), Kind: media.FrameVideo, Codec: "h264", IsKey: true, PTS: ts, Data: annexB(testIDR)}
	}
	require.Eventually(t, func() bool {
		p := store.RecordingProgress("source", stream)
		return p != nil && p.Route == "frames" && p.Phase == "writing"
	}, 3*time.Second, 5*time.Millisecond)
}

func TestIssue259ExplicitDerivedIndex(t *testing.T) {
	ctx := t.Context()
	tasks, db, store, sub := reviewWriter(t, "derived")
	row := storage.DerivedRecordingSource{PhysicalStreamID: "derived", SourceStreamID: "source", JobID: "job", Generation: 2, ProfileID: "profile", ProfileRevision: 1, VideoCodec: "h264", AudioCodec: "aac"}
	require.Error(t, tasks.EnsureDerived(ctx, "derived"))
	require.NoError(t, db.SaveDerivedRecordingSource(ctx, row))
	before, err := db.GetBindingByCameraID(ctx, "source")
	require.NoError(t, err)
	require.NoError(t, tasks.EnsureDerived(ctx, "derived"))
	feedReviewFrames(t, sub, store, "derived")
	require.NoError(t, tasks.Stop(ctx, "derived", "stop"))
	rows, err := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "source", StreamID: "derived"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.FileExists(t, rows[0].FilePath)
	require.True(t, rows[0].Source.AudioClock.Valid)
	require.Equal(t, "derived", rows[0].Source.Purpose)
	after, err := db.GetBindingByCameraID(ctx, "source")
	require.NoError(t, err)
	require.Equal(t, before, after)
	obs := store.BeginWriter("source", "derived", "frames")
	defer obs.Release()
	_, err = sourceAtOpen(obs, db, "source", "derived")
	require.ErrorIs(t, err, storage.ErrCameraStreamBindingChanged)
	pinned, err := db.GetDerivedRecordingSource(ctx, "derived")
	require.NoError(t, err)
	pinned.Generation++
	_, err = sourceForTask(obs, db, "source", "derived", &pinned)
	require.ErrorIs(t, err, storage.ErrCameraStreamBindingChanged)
	require.NoError(t, tasks.Ensure(ctx, "derived"))
	plan := tasks.Recorder("derived")
	require.NoError(t, tasks.EnsureDerived(ctx, "derived"))
	require.NotSame(t, plan, tasks.Recorder("derived"))
	require.NotNil(t, tasks.Recorder("derived").(*H264Recorder).cfg.derived)
}

func TestIssue259RapidWriterReturn(t *testing.T) {
	ctx := t.Context()
	tasks, db, store, sub := reviewWriter(t, "source")
	tasks.SetPlanMode(func(string) (string, bool) { return storage.RecordingModeAdaptive, true })
	w := NewGroupWriter(store, db, nil, nil, time.Hour)
	defer w.Close()
	g := &fakeGroup{}
	w.groups = singleGroup{name: "source", group: g}
	cam := config.CameraConfig{ID: "source", Protocol: "rtsp", Encoding: "h264", Enabled: true}
	w.SetLookup(func(string) (config.CameraConfig, bool) { return cam, true })
	seq, err := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, err)
	feed := func() {
		g.push(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: seq})
		for i := uint32(0); i < 4; i++ {
			g.push(queueFrame(i*40, true))
		}
		require.Eventually(t, func() bool {
			p := store.RecordingProgress("source", "source")
			return p != nil && p.Route == "embedded" && p.Phase == "writing"
		}, 2*time.Second, 5*time.Millisecond)
	}
	w.Sync()
	feed()
	old := w.sessions["source"]
	w.SetWriting("source", false)
	require.NoError(t, tasks.Ensure(ctx, "source"))
	feedReviewFrames(t, sub, store, "source")
	require.NoError(t, tasks.Stop(ctx, "source", ReasonGroupHandoff))
	w.SetWriting("source", true)
	w.Sync()
	require.Same(t, old.hub, w.sessions["source"].hub)
	feed()
	w.Close()
	rows, err := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "source", StreamID: "source"})
	require.NoError(t, err)
	require.Len(t, rows, 3)
	seen := map[uint64]string{}
	for _, row := range rows {
		seen[row.Source.WriterGeneration] = row.Source.Route
	}
	require.Equal(t, map[uint64]string{1: "embedded", 2: "frames", 3: "embedded"}, seen)
}

func TestIssue259MutedDerived(t *testing.T) {
	for _, tc := range []struct {
		name         string
		muted, stale bool
		want         int
	}{
		{"explicit mute", true, false, 1}, {"unexpected audio loss", false, false, 0}, {"wrong revision", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tasks, db, store, sub := reviewWriter(t, "derived")
			p := transcode.DefaultProfile("ffmpeg")
			p.Video = transcode.VideoSpec{Codec: "copy"}
			if tc.muted {
				p.Audio = transcode.AudioSpec{Codec: "none"}
			}
			p, err := db.SaveTranscodeProfile(ctx, p, 0)
			require.NoError(t, err)
			if tc.stale {
				p.Revision++
			}
			require.NoError(t, db.SaveDerivedRecordingSource(ctx, storage.DerivedRecordingSource{PhysicalStreamID: "derived", SourceStreamID: "source", JobID: "job", Generation: 2, ProfileID: p.ID, ProfileRevision: p.Revision, VideoCodec: "h264"}))
			require.NoError(t, tasks.EnsureDerived(ctx, "derived"))
			for i, nal := range [][]byte{testSPS, testPPS, testIDR, testIDR, testIDR, testIDR} {
				sub.ch <- media.MediaFrame{ReceivedAt: time.Now(), Kind: media.FrameVideo, Codec: "h264", IsKey: true, PTS: time.Duration(i) * 40 * time.Millisecond, Data: annexB(nal)}
			}
			require.Eventually(t, func() bool {
				p := store.RecordingProgress("source", "derived")
				return p != nil && p.Phase == "writing"
			}, 3*time.Second, 5*time.Millisecond)
			require.NoError(t, tasks.Stop(ctx, "derived", "stop"))
			rows, err := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "source", StreamID: "derived"})
			require.NoError(t, err)
			require.Len(t, rows, tc.want)
			if tc.want > 0 {
				require.FileExists(t, rows[0].FilePath)
				require.False(t, rows[0].Source.AudioClock.Valid)
			}
		})
	}
}

func TestIssue259LiveHandoff(t *testing.T)  { checkLiveHandoff(t, false, false) }
func TestIssue259AdaptiveScan(t *testing.T) { checkLiveHandoff(t, true, false) }
func TestIssue259DiskHandoff(t *testing.T)  { checkLiveHandoff(t, false, true) }
func checkLiveHandoff(t *testing.T, scan, checkDisk bool) {

	ctx := t.Context()
	tasks, db, store, sub := reviewWriter(t, "source")
	tasks.SetPlanMode(func(string) (string, bool) { return storage.RecordingModeAdaptive, true })
	g, _ := maxlogic.NewComplexGroupManager().GetOrCreateGroup(maxlogic.NewStreamKey("live", "source"), "handoff", nil, 1, 256)
	defer g.OnStop()
	w := NewGroupWriter(store, db, nil, nil, time.Hour)
	defer w.Close()
	w.groups = singleGroup{name: "source", group: g}
	w.SetLookup(func(string) (config.CameraConfig, bool) {
		return config.CameraConfig{ID: "source", Protocol: "rtsp", Encoding: "h264", Enabled: true}, true
	})
	adaptive := false
	w.SetAccept(func(config.CameraConfig) bool { return !adaptive })
	w.Sync()
	_, _, _, _, hub, _ := w.StreamInfo("source")
	got := make(chan int64, 16)
	require.NoError(t, hub.Subscribe("viewer", func(pts int64, _ [][]byte) { got <- pts }))
	seq, err := avc.BuildSeqHeaderFromSpsPps(groupTestSPS, groupTestPPS)
	require.NoError(t, err)
	g.OnMsg(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: seq})
	marker := []byte{0x65, 0x88, 0x80, 0xba, 0xcd, 0x29}
	send := func(ms uint32) {
		msg := queueFrame(ms, ms != 2040)
		if ms == 2000 && checkDisk {
			msg = rtmpVideo(ms, 0, base.RtmpAvcPacketTypeNalu, true, naluAVCC(marker))
		}
		g.OnMsg(msg)
		select {
		case pts := <-got:
			require.Equal(t, int64(ms), pts)
		case <-time.After(time.Second):
			t.Fatal("missing live frame", ms)
		}
	}
	send(0)
	adaptive = true
	w.SetWriting("source", false)
	require.NoError(t, tasks.Ensure(ctx, "source"))
	send(1000)
	feedReviewFrames(t, sub, store, "source")
	if checkDisk {
		tasks.TriggerAdaptive("source", time.Minute)
		for _, ms := range []int{2000, 2040, 2080} {
			nal := marker
			if ms != 2000 {
				nal = []byte{0x41, 0x88, 0x80}
			}
			sub.ch <- media.MediaFrame{ReceivedAt: time.Now(), Kind: media.FrameVideo, Codec: "h264", IsKey: ms == 2000, PTS: time.Duration(ms) * time.Millisecond, Data: annexB(nal)}
		}
		require.Eventually(t, func() bool { return len(sub.ch) == 0 }, time.Second, time.Millisecond)
	}
	send(2000)
	send(2040)
	if scan {
		w.Sync()
		w.Sync()
		_, _, _, _, current, _ := w.StreamInfo("source")
		require.Same(t, hub, current)
	}
	adaptive = false
	require.NoError(t, tasks.Stop(ctx, "source", ReasonGroupHandoff))
	w.SetWriting("source", true)
	w.Sync()
	send(3000)
	send(4000)
	w.Close()
	rows, err := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "source", StreamID: "source"})
	require.NoError(t, err)
	if checkDisk {
		counts := map[string]int{}
		for _, row := range rows {
			data, e := os.ReadFile(row.FilePath)
			require.NoError(t, e)
			counts[row.Source.Route] += bytes.Count(data, naluAVCC(marker))
		}
		require.Equal(t, map[string]int{"frames": 1, "embedded": 0}, counts)
	}
	for _, row := range rows {
		if row.Source.WriterGeneration == 3 && row.Source.Route == "embedded" {
			require.FileExists(t, row.FilePath)
			return
		}
	}
	t.Fatal("missing resumed segment")
}

func TestIssue259GroupEventRebind(t *testing.T) {
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	w := NewGroupWriter(store, nil, nil, nil, time.Hour)
	t.Cleanup(w.Close)
	w.groups = covFinder{names: []string{"live"}, groups: map[string]subscribeGroup{"live": &fakeGroup{}}}
	cam := config.CameraConfig{ID: "camera", StreamID: "live", Protocol: "rtsp", Encoding: "h264", Enabled: true, BindingRevision: "new"}
	old := cam
	old.BindingRevision = "old"
	w.SetBoundWriting(old, "live", true)
	w.AttachCamera(cam)
	attached, writing := w.State(cam.ID)
	require.True(t, attached)
	require.False(t, writing, "stale intent must not arm a new session")
	w.SetBoundWriting(old, "live", true)
	_, writing = w.State(cam.ID)
	require.False(t, writing, "late event must not arm an attached replacement")
	w.SetBoundWriting(cam, "live", true)
	_, writing = w.State(cam.ID)
	require.True(t, writing)
}
