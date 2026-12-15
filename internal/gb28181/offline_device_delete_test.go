package gb28181

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestDeleteOfflineDeviceWhilePeerIgnoresBYE(t *testing.T) {
	for _, receiverFails := range []bool{false, true} {
		name := "receiver_stopped"
		if receiverFails {
			name = "receiver_stop_failed"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, err := storage.New(filepath.Join(t.TempDir(), "offline-cleanup.db"))
			require.NoError(t, err)
			defer db.Close()
			require.NoError(t, db.Init(ctx))

			f := newCleanupFixture(t)
			stream := f.stream
			deviceID, channelID := stream.DeviceID, stream.ChannelID
			key := playStreamKey(deviceID, channelID)
			f.api.store.db = db
			dev, ok := f.api.store.Load(deviceID)
			require.True(t, ok)
			require.NoError(t, f.api.store.SaveDevice(deviceID, dev))
			f.api.streams = globalStreams
			globalStreams.storeStream(key, stream)
			defer globalStreams.deleteStream(key)
			if receiverFails {
				f.media.stopRTPErr = errors.New("local receiver could not be closed")
			}

			f.api.logout(deviceID)
			bye := cleanupReceive(t, f.requests) // Deliberately send no response.
			require.Equal(t, sip.BYE, bye.request.Method)
			require.Equal(t, []string{"receiver-A"}, f.media.stopped)
			observer := &Server{store: f.api.store, gb: f.api, db: db}
			device := observer.ListDevices()[0]
			channel := device["channels"].([]map[string]interface{})[0]
			require.Equal(t, false, device["is_online"])
			require.Equal(t, false, channel["dialog_closed"])
			require.Equal(t, !receiverFails, channel["media_stopped"])

			if receiverFails {
				require.ErrorIs(t, f.api.store.DeleteOfflineDevice(deviceID), ErrDeviceHasActiveStream)
				require.True(t, globalStreams.hasTrackedSession(deviceID, channelID))
				_, err = db.GetGB28181Device(ctx, deviceID)
				require.NoError(t, err)
				return
			}

			done := stream.stopDone
			require.NoError(t, f.api.store.DeleteOfflineDevice(deviceID))
			cleanupReceive(t, done) // The transaction should be canceled, not timed out.
			require.False(t, stream.dialogClosed.Load(), "deletion did not receive a remote confirmation")
			require.False(t, globalStreams.hasTrackedSession(deviceID, channelID))
			_, err = db.GetGB28181Device(ctx, deviceID)
			require.ErrorIs(t, err, sql.ErrNoRows)

			replacement := &Streams{DeviceID: deviceID, ChannelID: channelID, CallID: "replacement"}
			globalStreams.storeStream(key, replacement)
			late := sip.NewResponseFromRequest(bye.request, 200, "OK", nil)
			require.False(t, f.api.handleLatePlayByeResponse(late))
			current, ok := globalStreams.loadStream(key)
			require.True(t, ok)
			require.Same(t, replacement, current)
		})
	}
}

func TestDeleteOfflineGB28181DevicePreservesOnlineRegistration(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	if err := db.Init(context.Background()); err != nil { t.Fatal(err) }
	store := NewDeviceStore(db, nil)

	const onlineID = "34020000001320000001"
	const offlineID = "34020000001320000002"
	online := &Device{DeviceID: onlineID, IsOnline: true}
	offline := &Device{DeviceID: offlineID, IsOnline: false}
	store.Store(onlineID, online)
	store.Store(offlineID, offline)
	if err := store.SaveDevice(onlineID, online); err != nil { t.Fatal(err) }
	if err := store.SaveDevice(offlineID, offline); err != nil { t.Fatal(err) }

	if err := store.DeleteOfflineDevice(onlineID); !errors.Is(err, ErrDeviceOnline) {
		t.Fatalf("online deletion result = %v", err)
	}
	if _, ok := store.Load(onlineID); !ok { t.Fatal("online device removed from cache") }
	if row, err := db.GetGB28181Device(context.Background(), onlineID); err != nil || row == nil {
		t.Fatalf("online device removed from DB: row=%v err=%v", row, err)
	}
	if err := store.DeleteOfflineDevice(offlineID); err != nil { t.Fatal(err) }
	if _, ok := store.Load(offlineID); ok { t.Fatal("offline device remains in cache") }
	if row, err := db.GetGB28181Device(context.Background(), offlineID); !errors.Is(err, sql.ErrNoRows) || row != nil {
		t.Fatalf("offline device remains in DB: row=%v err=%v", row, err)
	}
	if err := store.DeleteOfflineDevice(offlineID); !errors.Is(err, ErrDeviceNotExist) {
		t.Fatalf("repeat delete = %v, want not found", err)
	}
}


// blockingDeleteGB28181Repository exposes the interval between acquiring the
// store lifecycle lock and completing the persistent device deletion.
type blockingDeleteGB28181Repository struct {
	storage.GB28181DeviceStoreRepository
	deleteStarted chan struct{}
	allowDelete   chan struct{}
}

func (r *blockingDeleteGB28181Repository) DeleteGB28181Device(ctx context.Context, deviceID string) error {
	close(r.deleteStarted)
	<-r.allowDelete
	return r.GB28181DeviceStoreRepository.DeleteGB28181Device(ctx, deviceID)
}

func TestREGISTERAfterConcurrentOfflineDeleteRecreatesPersistedDevice(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "register-delete-race.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	if err := db.Init(context.Background()); err != nil { t.Fatal(err) }
	repo := &blockingDeleteGB28181Repository{
		GB28181DeviceStoreRepository: db,
		deleteStarted: make(chan struct{}),
		allowDelete: make(chan struct{}),
	}
	store := NewDeviceStore(repo, nil)
	const id = "34020000001320000991"
	dev := &Device{DeviceID: id, IsOnline: false, GBVersion: GBVersionUnknown}
	store.Store(id, dev)
	if err := store.SaveDevice(id, dev); err != nil { t.Fatal(err) }

	deleteDone := make(chan error, 1)
	go func() { deleteDone <- store.DeleteOfflineDevice(id) }()
	<-repo.deleteStarted
	registerStarted := make(chan struct{})
	registerDone := make(chan struct{})
	req := sip.NewRequest(sip.REGISTER, sip.Uri{Host: "127.0.0.1"})
	req.SetSource("127.0.0.1:5060")
	req.SetTransport("UDP")
	api := &GB28181API{store: store, cfg: &Config{StandardVersion: "2016"}}
	go func() {
		close(registerStarted)
		api.login(req, id)
		close(registerDone)
	}()
	<-registerStarted
	select {
	case <-registerDone:
		t.Fatal("REGISTER login escaped while deletion held lifecycle lock")
	case <-time.After(25 * time.Millisecond):
	}
	close(repo.allowDelete)
	if err := <-deleteDone; err != nil { t.Fatalf("delete: %v", err) }
	select {
	case <-registerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("REGISTER login did not finish after deletion")
	}
	registered, ok := store.Load(id)
	if !ok || !registered.IsOnline {
		t.Fatalf("REGISTER completed but online device is absent: present=%v dev=%+v", ok, registered)
	}
	row, err := db.GetGB28181Device(context.Background(), id)
	if err != nil || row == nil || !row.IsOnline {
		t.Fatalf("REGISTER state not persisted after delete: row=%+v err=%v", row, err)
	}
}


// A heartbeat arriving after an offline deletion must not UPSERT the device
// back into the database. This protects against stale NOTIFY/MESSAGE traffic.
func TestKeepaliveAfterConcurrentOfflineDeleteDoesNotResurrectDevice(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "keepalive-delete-race.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	if err := db.Init(context.Background()); err != nil { t.Fatal(err) }
	repo := &blockingDeleteGB28181Repository{
		GB28181DeviceStoreRepository: db,
		deleteStarted: make(chan struct{}),
		allowDelete: make(chan struct{}),
	}
	store := NewDeviceStore(repo, nil)
	const id = "34020000001320000992"
	dev := &Device{
		DeviceID: id,
		IsOnline: false,
		Address: "127.0.0.1:5060",
		LastRegisterAt: time.Now(),
		GBVersion: GBVersion2016,
	}
	store.Store(id, dev)
	if err := store.SaveDevice(id, dev); err != nil { t.Fatal(err) }
	api := &GB28181API{store: store}

	deleteDone := make(chan error, 1)
	go func() { deleteDone <- store.DeleteOfflineDevice(id) }()
	<-repo.deleteStarted

	keepaliveStarted := make(chan struct{})
	keepaliveDone := make(chan struct{})
	go func() {
		close(keepaliveStarted)
		api.handleKeepalive(id, "127.0.0.1:5099", "ON")
		close(keepaliveDone)
	}()
	<-keepaliveStarted
	select {
	case <-keepaliveDone:
		t.Fatal("keepalive completed while deletion held the lifecycle lock")
	case <-time.After(25 * time.Millisecond):
	}

	close(repo.allowDelete)
	if err := <-deleteDone; err != nil { t.Fatalf("delete: %v", err) }
	select {
	case <-keepaliveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive did not finish after deletion")
	}
	if _, ok := store.Load(id); ok {
		t.Fatal("keepalive recreated the deleted in-memory device")
	}
	row, err := db.GetGB28181Device(context.Background(), id)
	if !errors.Is(err, sql.ErrNoRows) || row != nil {
		t.Fatalf("keepalive resurrected deleted DB row: row=%+v err=%v", row, err)
	}
}
