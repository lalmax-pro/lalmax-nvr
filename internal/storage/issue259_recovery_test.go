package storage

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestIssue259CrashMigration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix process kill semantics")
	}
	ctx := t.Context()
	root := os.Getenv("NVR_TEST_259_CHILD_DIR")
	now := time.Now().UTC()
	if root != "" {
		require.Equal(t, strconv.Itoa(os.Getppid()), os.Getenv("NVR_TEST_259_PARENT"))
		m, e := NewManager(root)
		require.NoError(t, e)
		tmp, path, e := m.CreateSegment("C", "h264")
		require.NoError(t, e)
		require.NoError(t, os.WriteFile(tmp, []byte("media"), 0600))
		rec := model.Recording{ID: "pending", CameraID: "C", StreamID: "A", FilePath: path, Format: model.FormatH264, StartedAt: now, EndedAt: now.Add(time.Second), Duration: 1, FrameCount: 1}
		_ = m.CommitRecording(ctx, tmp, &rec, commitIndexFunc(func(context.Context, *model.Recording) error {
			ready := os.NewFile(3, "ready")
			require.NotNil(t, ready)
			_, err := ready.Write([]byte{1})
			require.NoError(t, err)
			// Never let the index callback return and remove the journal.
			<-ctx.Done()
			return ctx.Err()
		}))
		t.Fatal("did not die")
	}
	root = t.TempDir()
	open := func() *DB {
		db, e := New(filepath.Join(root, "test.db"))
		require.NoError(t, e)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.Init(ctx))
		return db
	}
	db := open()
	require.NoError(t, db.UpsertCamera(ctx, "C", "C", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "C", "A"))
	require.NoError(t, db.InsertRecording(ctx, &model.Recording{ID: "old", CameraID: "C", StreamID: "A", FilePath: "/old.mp4", Format: model.FormatH264, StartedAt: now, EndedAt: now.Add(time.Second), Duration: 1, FileSize: 5}))
	// Simulate the schema immediately before the two additive migrations.
	for _, q := range []string{"ALTER TABLE recordings DROP COLUMN source_snapshot", "ALTER TABLE stream_bindings DROP COLUMN binding_revision"} {
		_, e := db.execContext(ctx, q)
		require.NoError(t, e)
	}
	require.NoError(t, db.Close())
	db = open()
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "C", "A"))
	r, e := db.GetRecording(ctx, "old")
	require.NoError(t, e)
	require.Equal(t, "A", r.StreamID)
	// Kill only the child, between publication and the index insert.
	childCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	defer reader.Close()
	defer writer.Close()
	cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestIssue259CrashMigration$")
	cmd.Env = append(os.Environ(), "NVR_TEST_259_PARENT="+strconv.Itoa(os.Getpid()), "NVR_TEST_259_CHILD_DIR="+root)
	cmd.ExtraFiles = []*os.File{writer}
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	writer.Close()
	var ready [1]byte
	_, readErr := io.ReadFull(reader, ready[:])
	killErr := cmd.Process.Kill()
	waitErr := cmd.Wait()
	require.NoError(t, readErr)
	require.Equal(t, byte(1), ready[0])
	require.NoError(t, killErr)
	require.EqualError(t, waitErr, "signal: killed")
	journals, err := filepath.Glob(filepath.Join(root, recordingJournalDir, "*.json"))
	require.NoError(t, err)
	require.Len(t, journals, 1)
	require.NoError(t, db.SetCameraStreamIfCurrent(ctx, "C", "B", "A"))
	require.NoError(t, db.ArchiveCameraDB(ctx, "C"))
	require.NoError(t, db.Close())
	for _, want := range []int{1, 0} {
		db = open()
		m, e := NewManager(root)
		require.NoError(t, e)
		n, e := m.RecoverPendingRecordings(ctx, db)
		require.NoError(t, e)
		require.Equal(t, want, n)
		r, e = db.GetRecording(ctx, "pending")
		require.NoError(t, e)
		require.Equal(t, "A", r.StreamID)
		require.True(t, r.Archived)
		require.NoError(t, db.Close())
	}
}
