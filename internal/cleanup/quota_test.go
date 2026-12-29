package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/stretchr/testify/require"
)

func TestQuotaOldestAcrossCameras(t *testing.T) {
	e := newTestEnv(t)
	defer e.close(t)
	ctx := context.Background()
	require.NoError(t, e.db.UpsertCamera(ctx, "cam2", "Second", "rtsp", "", "rtsp://localhost/2", "", "", true, "", "", ""))
	cfg := defaultCleanupConfig()
	cfg.DiskThresholdPercent = 101
	cm, err := NewCleanupManager(e.db, e.store, cfg)
	require.NoError(t, err)
	for i, id := range []string{"archive", "locked", "old", "middle", "new"} {
		camera := "cam1"
		if id == "old" {
			camera = "cam2"
		}
		e.insertTestRecording(t, id, camera, camera+"/"+id+".mp4", time.Now().Add(time.Duration(i-7)*time.Hour), false)
	}
	_, err = e.db.DB().Exec("UPDATE recordings SET archived=1 WHERE id='archive'")
	require.NoError(t, err)
	require.NoError(t, e.db.SetRecordingLocked(ctx, "locked", true))
	e.insertRecordingWithNullEnded(t, "active")
	_, err = e.db.DB().Exec("UPDATE recordings SET file_size=5000 WHERE id='active'")
	require.NoError(t, err)
	size, err := e.db.RecordingBytes(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 4096, size)
	require.NoError(t, cm.RunOnce(ctx)) // omitted
	cm.maxRecordingBytes = size
	require.NoError(t, cm.RunOnce(ctx)) // exactly at capacity
	require.FileExists(t, filepath.Join(e.store.RootDir(), "cam2", "old.mp4"))
	cm.maxRecordingBytes = size - 1
	require.NoError(t, cm.RunOnce(ctx))
	require.NoFileExists(t, filepath.Join(e.store.RootDir(), "cam2", "old.mp4"))
	require.FileExists(t, filepath.Join(e.store.RootDir(), "cam1", "middle.mp4"))
	cm.maxRecordingBytes = 2048
	require.NoError(t, cm.RunOnce(ctx))
	for _, id := range []string{"old", "middle"} {
		r, err := e.db.GetRecording(ctx, id)
		require.NoError(t, err)
		require.Nil(t, r)
	}
	for _, id := range []string{"locked", "new", "archive", "active"} {
		r, err := e.db.GetRecording(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, r)
		require.FileExists(t, r.FilePath)
	}
}

func TestQuotaRechecksLockAndRetriesUnlink(t *testing.T) {
	e := newTestEnv(t)
	defer e.close(t)
	ctx := context.Background()
	cfg := defaultCleanupConfig()
	cfg.MaxRecordingGB = 1
	cm, err := NewCleanupManager(e.db, e.store, cfg)
	require.NoError(t, err)
	require.EqualValues(t, 1_000_000_000, cm.maxRecordingBytes)
	e.insertTestRecording(t, "old", "cam1", "cam1/old.mp4", time.Now(), false)
	r, err := e.db.GetRecording(ctx, "old")
	require.NoError(t, err)
	require.NoError(t, e.db.SetRecordingLocked(ctx, r.ID, true))
	deleted, err := e.db.DeleteQuotaRecording(ctx, *r, func() error { t.Fatal("locked clip removed"); return nil })
	require.NoError(t, err)
	require.False(t, deleted)
	cm.maxRecordingBytes = 1023
	require.ErrorContains(t, cm.quotaCleanup(ctx), "no eligible")
	require.NoError(t, e.db.SetRecordingLocked(ctx, r.ID, false))
	require.NoError(t, os.Remove(r.FilePath))
	require.NoError(t, os.Mkdir(r.FilePath, 0755))
	child := filepath.Join(r.FilePath, "busy")
	require.NoError(t, os.WriteFile(child, []byte("busy"), 0600))
	require.Error(t, cm.quotaCleanup(ctx))
	kept, err := e.db.GetRecording(ctx, r.ID)
	require.NoError(t, err)
	require.NotNil(t, kept)
	require.False(t, kept.Locked)
	require.NoError(t, os.Remove(child))
	require.NoError(t, os.Remove(r.FilePath))
	require.NoError(t, cm.quotaCleanup(ctx)) // missing file still clears index
	kept, err = e.db.GetRecording(ctx, r.ID)
	require.NoError(t, err)
	require.Nil(t, kept)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, cm.quotaCleanup(cancelled), context.Canceled)
}

func TestQuotaConfigBounds(t *testing.T) {
	for _, n := range []int64{-1, config.MaxRecordingGB + 1} {
		cfg := defaultCleanupConfig()
		cfg.MaxRecordingGB = n
		_, err := NewCleanupManager(nil, nil, cfg)
		require.Error(t, err)
	}
}
