package merge

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestHourWindowUTC(t *testing.T) {
	at := time.Date(2026, 5, 1, 14, 37, 11, 0, time.UTC)
	start, end := hourWindowUTC(at)
	require.Equal(t, time.Date(2026, 5, 1, 14, 0, 0, 0, time.UTC), start)
	require.Equal(t, time.Date(2026, 5, 1, 15, 0, 0, 0, time.UTC), end)
}

func TestMergeWindowUTC(t *testing.T) {
	at := time.Date(2026, 5, 1, 14, 37, 11, 0, time.UTC)
	start, end := mergeWindowUTC(at, 30*time.Minute)
	require.Equal(t, time.Date(2026, 5, 1, 14, 30, 0, 0, time.UTC), start)
	require.Equal(t, time.Date(2026, 5, 1, 15, 0, 0, 0, time.UTC), end)

	start, end = mergeWindowUTC(at, 2*time.Hour)
	require.Equal(t, time.Date(2026, 5, 1, 14, 0, 0, 0, time.UTC), start)
	require.Equal(t, time.Date(2026, 5, 1, 16, 0, 0, 0, time.UTC), end)
}

func TestMergeHour_AppendsPendingToBucket(t *testing.T) {
	env := newMergeTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	hour := time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC)
	camID := "cam-roll"
	require.NoError(t, env.db.UpsertCamera(ctx, camID, "Roll", "rtsp", "h264", "rtsp://x", "", "", true, "", "", "", "tcp"))

	src := &model.RecordingSource{SessionID: "original"}
	p1 := env.insertMergeableRecording(t, "p1", camID, hour.Add(1*time.Minute), hour.Add(90*time.Second), src)
	p2 := env.insertMergeableRecording(t, "p2", camID, hour.Add(90*time.Second), hour.Add(120*time.Second), &model.RecordingSource{SessionID: "original", TailEstimated: true})
	_ = p1
	_ = p2
	first, err := env.db.GetRecording(ctx, "p1")
	require.NoError(t, err)
	first.GapReason = "queue_overflow"
	first.ReconnectedAt = first.StartedAt
	require.NoError(t, env.db.UpdateRecording(ctx, first))

	cfg := config.MergeConfig{Enabled: true, MinSegmentsToMerge: 3, BatchLimit: 100, MinSegmentAge: "10m"}
	mgr := newTestMergeManager(env.db, env.store, cfg, []config.CameraConfig{{ID: camID, Enabled: true}})

	require.NoError(t, mgr.MergeHour(ctx, camID, hour.Add(3*time.Minute)))

	recs, err := env.db.ListRecordings(ctx, model.RecordingFilter{CameraID: camID})
	require.NoError(t, err)
	require.Len(t, recs, 1)
	require.True(t, recs[0].Merged)
	require.Equal(t, first.GapReason, recs[0].GapReason)
	require.True(t, first.ReconnectedAt.Equal(recs[0].ReconnectedAt))
	require.True(t, recs[0].Source.TailEstimated, "merged tail belongs to p2")
	bucketID := recs[0].ID
	// Legacy merged rows did not store the default stream explicitly.
	_, err = env.db.DB().ExecContext(ctx, "UPDATE recordings SET stream_id='' WHERE id=?", bucketID)
	require.NoError(t, err)
	bucketPath := recs[0].FilePath
	infoBefore, err := ParseSegmentTables(bucketPath)
	require.NoError(t, err)
	require.Greater(t, infoBefore.MoovOffset, infoBefore.MdatOffset)
	before, err := os.ReadFile(bucketPath)
	require.NoError(t, err)
	payloadStart := int(infoBefore.MdatOffset + 8)
	payloadEnd := int(infoBefore.MdatOffset + infoBefore.MdatSize)
	require.Greater(t, payloadEnd, payloadStart)

	env.insertMergeableRecording(t, "p3", camID, hour.Add(120*time.Second), hour.Add(150*time.Second), src)
	require.NoError(t, mgr.MergeHour(ctx, camID, hour.Add(5*time.Minute)))

	recs, err = env.db.ListRecordings(ctx, model.RecordingFilter{CameraID: camID})
	require.NoError(t, err)
	require.Len(t, recs, 1)
	require.True(t, recs[0].Merged)
	require.Equal(t, first.GapReason, recs[0].GapReason)
	require.True(t, first.ReconnectedAt.Equal(recs[0].ReconnectedAt))
	require.False(t, recs[0].Source.TailEstimated, "appended tail belongs to p3")
	require.Equal(t, bucketID, recs[0].ID)
	require.Equal(t, bucketPath, recs[0].FilePath)
	require.Equal(t, 6, recs[0].FrameCount)
	after, err := os.ReadFile(bucketPath)
	require.NoError(t, err)
	require.Greater(t, len(after), len(before))
	require.Equal(t, before[payloadStart:payloadEnd], after[payloadStart:payloadEnd])
}

func TestMergeHour_SPSChangeOpensNewBucket(t *testing.T) {
	env := newMergeTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	hour := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	camID := "cam-sps"
	require.NoError(t, env.db.UpsertCamera(ctx, camID, "SPS", "rtsp", "h264", "rtsp://x", "", "", true, "", "", "", "tcp"))

	env.insertMergeableRecording(t, "a1", camID, hour.Add(1*time.Minute), hour.Add(90*time.Second))
	env.insertMergeableRecording(t, "a2", camID, hour.Add(90*time.Second), hour.Add(120*time.Second))

	cfg := config.MergeConfig{Enabled: true, MinSegmentsToMerge: 3, BatchLimit: 100}
	mgr := newTestMergeManager(env.db, env.store, cfg, []config.CameraConfig{{ID: camID, Enabled: true}})
	require.NoError(t, mgr.MergeHour(ctx, camID, hour.Add(3*time.Minute)))

	// Different SPS/PPS — must not append onto the existing hour file.
	sps := []byte{0x67, 0x42, 0x00, 0x1e, 0xe2, 0x40, 0x40, 0x04, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0xc8, 0x40}
	pps := []byte{0x68, 0xce, 0x38, 0x81}
	other := createTestH264SegmentWithParams(t, env.dir, sps, pps)
	tempPath, finalPath, err := env.store.CreateSegment(camID, "h264")
	require.NoError(t, err)
	data, err := os.ReadFile(other)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tempPath, data, 0644))
	require.NoError(t, env.store.CloseSegment(tempPath, finalPath))
	fi, err := os.Stat(finalPath)
	require.NoError(t, err)
	require.NoError(t, env.db.InsertRecording(ctx, &model.Recording{
		ID: "b1", CameraID: camID, FilePath: finalPath, Format: model.FormatH264,
		StartedAt: hour.Add(120 * time.Second), EndedAt: hour.Add(150 * time.Second),
		Duration: 30, FileSize: fi.Size(), FrameCount: 2,
	}))

	require.NoError(t, mgr.MergeHour(ctx, camID, hour.Add(5*time.Minute)))
	recs, err := env.db.ListRecordings(ctx, model.RecordingFilter{CameraID: camID})
	require.NoError(t, err)
	require.Len(t, recs, 2, "incompatible SPS should leave a separate pending/merged file")
}

func TestRollingCoordinator_DebounceBatches(t *testing.T) {
	env := newMergeTestEnv(t)
	defer env.close(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hour := time.Now().UTC().Truncate(time.Hour)
	camID := "cam-deb"
	require.NoError(t, env.db.UpsertCamera(ctx, camID, "Deb", "rtsp", "h264", "rtsp://x", "", "", true, "", "", "", "tcp"))
	env.insertMergeableRecording(t, "d1", camID, hour.Add(1*time.Minute), hour.Add(90*time.Second))
	env.insertMergeableRecording(t, "d2", camID, hour.Add(90*time.Second), hour.Add(120*time.Second))

	enabled := true
	cfg := config.MergeConfig{Enabled: true, RollingEnabled: &enabled, RollingDebounce: "20ms", MinSegmentsToMerge: 3, BatchLimit: 100}
	mgr := newTestMergeManager(env.db, env.store, cfg, []config.CameraConfig{{ID: camID, Enabled: true}})
	bus := event.NewEventBus(8)
	coord := NewRollingCoordinator(mgr, func() config.MergeConfig { return cfg }, bus)

	done := make(chan struct{})
	go func() {
		coord.Start(ctx)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)

	bus.Publish(ctx, event.TopicSegmentCompleted, event.SegmentCompleted{
		CameraID: camID, StartedAt: hour.Add(1 * time.Minute).Format(time.RFC3339Nano),
	})
	bus.Publish(ctx, event.TopicSegmentCompleted, event.SegmentCompleted{
		CameraID: camID, StartedAt: hour.Add(2 * time.Minute).Format(time.RFC3339Nano),
	})

	require.Eventually(t, func() bool {
		recs, err := env.db.ListRecordings(ctx, model.RecordingFilter{CameraID: camID})
		return err == nil && len(recs) == 1 && recs[0].Merged
	}, 2*time.Second, 20*time.Millisecond)

	cancel()
	<-done
}

func TestMergeHour_HonorsWindowSize(t *testing.T) {
	env := newMergeTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	hour := time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC)
	camID := "cam-win"
	require.NoError(t, env.db.UpsertCamera(ctx, camID, "Win", "rtsp", "h264", "rtsp://x", "", "", true, "", "", "", "tcp"))

	env.insertMergeableRecording(t, "w1", camID, hour.Add(1*time.Minute), hour.Add(90*time.Second))
	env.insertMergeableRecording(t, "w2", camID, hour.Add(90*time.Second), hour.Add(120*time.Second))
	env.insertMergeableRecording(t, "w3", camID, hour.Add(40*time.Minute), hour.Add(41*time.Minute))

	cfg := config.MergeConfig{Enabled: true, WindowSize: "30m", MinSegmentsToMerge: 2, BatchLimit: 100}
	mgr := newTestMergeManager(env.db, env.store, cfg, []config.CameraConfig{{ID: camID, Enabled: true}})

	require.NoError(t, mgr.MergeHour(ctx, camID, hour.Add(5*time.Minute)))

	recs, err := env.db.ListRecordings(ctx, model.RecordingFilter{CameraID: camID})
	require.NoError(t, err)
	require.Len(t, recs, 2)
	var merged, pending int
	for _, r := range recs {
		if r.Merged {
			merged++
		} else {
			pending++
			require.Equal(t, "w3", r.ID)
		}
	}
	require.Equal(t, 1, merged)
	require.Equal(t, 1, pending)
}

func TestIssue259MergeGap(t *testing.T) {
	env := newMergeTestEnv(t)
	defer env.close(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	const id = "gap"
	require.NoError(t, env.db.UpsertCamera(ctx, id, id, "rtsp", "h264", "rtsp://x", "", "", true, "", "", ""))
	env.insertMergeableRecording(t, "x", id, base, base.Add(time.Minute))
	env.insertMergeableRecording(t, "y", id, base.Add(2*time.Minute), base.Add(3*time.Minute))
	cfg := config.MergeConfig{Enabled: true, MinSegmentsToMerge: 2, BatchLimit: 100, MinSegmentAge: "0s"}
	m := newTestMergeManager(env.db, env.store, cfg, []config.CameraConfig{{ID: id, Enabled: true}})
	require.NoError(t, m.MergeHour(ctx, id, base))
	rows, e := env.db.ListRecordings(ctx, model.RecordingFilter{CameraID: id})
	require.NoError(t, e)
	require.Len(t, rows, 2)
	for _, r := range rows {
		require.False(t, r.Merged)
		require.FileExists(t, r.FilePath)
	}
}
