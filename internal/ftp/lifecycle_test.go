package ftp

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

type blockingIndex struct {
	storage.RecordingRepository
	started chan struct{}
	release chan struct{}
	err     error
}

func (idx blockingIndex) InsertRecording(ctx context.Context, rec *model.Recording) error {
	if idx.started != nil {
		close(idx.started)
		select {
		case <-idx.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if idx.err != nil {
		return idx.err
	}
	return idx.RecordingRepository.InsertRecording(ctx, rec)
}

func TestFTPDrainWaitsForUploadIndexAndRefusesNewWrites(t *testing.T) {
	s, db := newTestServer(t)
	idx := blockingIndex{RecordingRepository: db, started: make(chan struct{}), release: make(chan struct{})}
	s.db = idx
	driver := &clientDriver{server: s}
	ft, err := driver.GetHandle("/camera/data.mp4", os.O_WRONLY|os.O_CREATE, 0)
	require.NoError(t, err)
	payload := []byte("camera recording")
	_, err = ft.Write(payload)
	require.NoError(t, err)

	var maintenance atomic.Bool
	s.SetMaintenance(maintenance.Load)
	maintenance.Store(true)
	_, err = s.AuthUser(&mockClientContext{}, "admin", "secret")
	require.ErrorIs(t, err, errFTPMaintenance)
	_, err = driver.GetHandle("/camera/new.mp4", os.O_WRONLY|os.O_CREATE, 0)
	require.ErrorIs(t, err, errFTPMaintenance)
	require.ErrorIs(t, driver.RemoveAll("/camera"), errFTPMaintenance)

	closed := make(chan error, 1)
	go func() { closed <- ft.Close() }()
	select {
	case <-idx.started:
	case <-time.After(time.Second):
		t.Fatal("upload did not start index finalization")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, s.Drain(ctx), context.Canceled)
	close(idx.release)
	require.NoError(t, <-closed)

	maintenance.Store(false)
	require.NoError(t, s.Drain(context.Background()))
	_, err = driver.GetHandle("/camera/new.mp4", os.O_WRONLY|os.O_CREATE, 0)
	require.ErrorIs(t, err, errFTPMaintenance)
	recordings, err := db.ListRecordings(context.Background(), model.RecordingFilter{CameraID: "camera"})
	require.NoError(t, err)
	require.Len(t, recordings, 1)
	require.EqualValues(t, len(payload), recordings[0].FileSize)
}

func TestFTPDrainReportsUploadFinalizationFailure(t *testing.T) {
	s, db := newTestServer(t)
	indexErr := errors.New("index failed")
	s.db = blockingIndex{RecordingRepository: db, err: indexErr}
	driver := &clientDriver{server: s}
	ft, err := driver.GetHandle("/camera/data.mp4", os.O_WRONLY|os.O_CREATE, 0)
	require.NoError(t, err)
	_, err = ft.Write([]byte("camera recording"))
	require.NoError(t, err)

	s.Close()
	require.ErrorIs(t, ft.Close(), indexErr)
	require.ErrorIs(t, s.Drain(context.Background()), indexErr)
}

func TestFTPInterruptedUploadDoesNotEnterRecordingIndex(t *testing.T) {
	s, db := newTestServer(t)
	driver := &clientDriver{server: s}
	ft, err := driver.GetHandle("/camera/partial.mp4", os.O_WRONLY|os.O_CREATE, 0)
	require.NoError(t, err)
	_, err = ft.Write([]byte("partial"))
	require.NoError(t, err)
	s.Close()
	transferErr := errors.New("transfer interrupted")
	ft.(*uploadFileTransfer).TransferError(transferErr)
	require.ErrorIs(t, ft.Close(), transferErr)
	require.ErrorIs(t, s.Drain(context.Background()), transferErr)
	recordings, err := db.ListRecordings(context.Background(), model.RecordingFilter{CameraID: "camera"})
	require.NoError(t, err)
	require.Empty(t, recordings)
}
