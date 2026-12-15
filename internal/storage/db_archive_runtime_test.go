package storage

import (
	"context"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func archiveTestRecording(id, cameraID string) *model.Recording {
	now := time.Now()
	return &model.Recording{
		ID: id, CameraID: cameraID, FilePath: id + ".mp4", Format: "mp4",
		StartedAt: now.Add(-time.Minute), EndedAt: now,
	}
}

func TestArchiveRuntimeSerializesIndexPublication(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const id = "camera"
	require.NoError(t, db.UpsertCamera(ctx, id, id, "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.InsertRecording(ctx, archiveTestRecording("before", id)))

	start := make(chan struct{})
	errs := make(chan error, 3)
	go func() {
		<-start
		_, err := db.ArchiveCameraRuntime(ctx, id)
		errs <- err
	}()
	go func() {
		<-start
		errs <- db.InsertRecording(ctx, archiveTestRecording("live-finalize", id))
	}()
	go func() {
		<-start
		_, err := db.InsertOrphanRecordings(ctx, []*model.Recording{archiveTestRecording("repair", id)})
		errs <- err
	}()
	close(start)
	for range 3 {
		require.NoError(t, <-errs)
	}

	require.NoError(t, db.MergeAndReplaceRecordings(ctx, archiveTestRecording("merged", id), []string{"before"}))
	require.NoError(t, db.InsertRecording(ctx, archiveTestRecording("late", id)))
	active := false
	filter := model.RecordingFilter{CameraID: id, Archived: &active}
	rows, err := db.ListRecordings(ctx, filter)
	require.NoError(t, err)
	require.Empty(t, rows)
	archived := true
	rows, err = db.ListRecordings(ctx, model.RecordingFilter{CameraID: id, Archived: &archived})
	require.NoError(t, err)
	require.Len(t, rows, 4)

	restore := make(chan struct{})
	go func() {
		<-restore
		_, err := db.RestoreCameraRuntime(ctx, id)
		errs <- err
	}()
	go func() {
		<-restore
		_, err := db.InsertOrphanRecordings(ctx, []*model.Recording{archiveTestRecording("restore-race", id)})
		errs <- err
	}()
	close(restore)
	for range 2 {
		require.NoError(t, <-errs)
	}
	rows, err = db.ListRecordings(ctx, filter)
	require.NoError(t, err)
	require.Len(t, rows, 5)
}

func TestArchiveRuntimeRollsBackOnIndexFailure(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const id = "camera"
	require.NoError(t, db.UpsertCamera(ctx, id, id, "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.InsertRecording(ctx, archiveTestRecording("segment", id)))
	_, err := db.execContext(ctx, `CREATE TRIGGER refuse_archive BEFORE UPDATE OF archived ON recordings
		BEGIN SELECT RAISE(ABORT, 'index update refused'); END`)
	require.NoError(t, err)

	_, err = db.ArchiveCameraRuntime(ctx, id)
	require.ErrorContains(t, err, "index update refused")
	row, err := db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.False(t, row.Archived)
	rec, err := db.GetRecording(ctx, "segment")
	require.NoError(t, err)
	require.False(t, rec.Archived)
	_, err = db.execContext(ctx, "DROP TRIGGER refuse_archive")
	require.NoError(t, err)
	_, err = db.ArchiveCameraRuntime(ctx, id)
	require.NoError(t, err)
	_, err = db.execContext(ctx, `CREATE TRIGGER refuse_restore BEFORE UPDATE OF archived ON recordings
		BEGIN SELECT RAISE(ABORT, 'index update refused'); END`)
	require.NoError(t, err)

	_, err = db.RestoreCameraRuntime(ctx, id)
	require.ErrorContains(t, err, "index update refused")
	row, err = db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.True(t, row.Archived)
	rec, err = db.GetRecording(ctx, "segment")
	require.NoError(t, err)
	require.True(t, rec.Archived)

}

func TestArchiveRuntimeOfflineReleaseRollback(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const id = "offline"
	require.NoError(t, db.UpsertCamera(ctx, id, id, "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, id, id))
	require.NoError(t, db.InsertRecording(ctx, archiveTestRecording("offline-seg", id)))
	_, err := db.execContext(ctx, `CREATE TRIGGER reject_offline BEFORE UPDATE OF archived ON recordings
 BEGIN SELECT RAISE(ABORT,'archive rejected'); END`)
	require.NoError(t, err)
	_, err = db.ArchiveOfflineCamera(ctx, id)
	require.ErrorContains(t, err, "archive rejected")
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, id))
	row, err := db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.False(t, row.Archived)
}

func TestReleaseOrphanBindingRechecksCameraAndOwner(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.BindStreamToCamera(ctx, "slot", "old"))
	require.ErrorIs(t, db.ReleaseOrphanBinding(ctx, "slot", "other"), ErrCameraStreamBindingChanged)
	require.NoError(t, db.UpsertCamera(ctx, "old", "old", "rtsp", "h264", "", "", "", false, "", "", ""))
	require.ErrorIs(t, db.ReleaseOrphanBinding(ctx, "slot", "old"), ErrCameraStreamBindingChanged)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "old", "slot"))
}

func TestIssue259MergeLockRollback(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	for _, id := range []string{"original", "locked", "bucket"} {
		require.NoError(t, db.InsertRecording(ctx, archiveTestRecording(id, "C")))
	}
	require.NoError(t, db.SetRecordingLocked(ctx, "locked", true))
	ids := []string{"original", "locked"}
	require.Error(t, db.MergeAndReplaceRecordings(ctx, archiveTestRecording("replacement", "C"), ids))
	require.Error(t, db.GrowMergedRecording(ctx, archiveTestRecording("bucket", "C"), ids))
	for _, id := range ids {
		row, e := db.GetRecording(ctx, id)
		require.NoError(t, e)
		require.NotNil(t, row)
	}
	row, e := db.GetRecording(ctx, "replacement")
	require.NoError(t, e)
	require.Nil(t, row)
}

func TestIssue259ArchiveRestoreFence(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.UpsertCamera(ctx, "cam", "Test", "rtsp", "", "rtsp://localhost/test", "", "", true, "", "", ""))
	for _, id := range []string{"one", "two"} {
		require.NoError(t, db.InsertRecording(ctx, archiveTestRecording(id, "cam")))
	}
	_, err := db.ArchiveCameraRuntime(ctx, "cam")
	require.NoError(t, err)
	ids := []string{"one", "two"}
	replacement := archiveTestRecording("new", "cam")
	replacement.Archived = true
	require.NoError(t, db.SetRecordingLocked(ctx, "two", true))
	require.Error(t, db.MergeAndReplaceRecordings(ctx, replacement, ids))
	require.NoError(t, db.SetRecordingLocked(ctx, "two", false))
	_, err = db.RestoreCameraRuntime(ctx, "cam")
	require.NoError(t, err)
	require.Error(t, db.MergeAndReplaceRecordings(ctx, replacement, ids))
	for _, id := range ids {
		rec, err := db.GetRecording(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, rec)
		require.False(t, rec.Archived)
	}
}

func TestIssue259RestoredRevision(t *testing.T) {
	db := newTestDB(t)
	ctx := t.Context()
	const id = "offline"
	require.NoError(t, db.UpsertCamera(ctx, id, id, "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, id, id))
	_, err := db.ArchiveOfflineCamera(ctx, id)
	require.NoError(t, err)
	cam, err := db.RestoreCameraRuntime(ctx, id)
	require.NoError(t, err)
	b, err := db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, b)
	require.NotEmpty(t, b.Revision)
	require.Equal(t, b.Revision, cam.BindingRevision)
}
