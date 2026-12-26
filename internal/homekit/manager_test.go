package homekit

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestBridgeMembershipAndPairing(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "nvr.db"))
	require.NoError(t, err)
	defer db.Close()
	ctx := t.Context()
	require.NoError(t, db.Init(ctx))
	open := func() *Manager {
		m, err := New(ctx, db, nil, nil)
		require.NoError(t, err)
		return m
	}
	m := open()
	defer func() { m.Close() }()
	require.Equal(t, State{Accessories: []Status{}, Controllers: []Controller{}}, m.Status())
	_, err = m.Setup()
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, m.SetEnabled(ctx, true))
	before := m.Status().Bridge
	require.True(t, before.Running)
	code, err := m.OpenPairing()
	require.NoError(t, err)
	id, err := m.bridge.store.Get("uuid")
	require.NoError(t, err)
	require.NoError(t, m.bridge.store.Set("01.pairing", []byte(`{"Name":"controller","Permission":1}`)))
	_, err = m.Setup()
	require.ErrorIs(t, err, ErrConflict)

	version, err := m.bridge.store.Get("version")
	require.NoError(t, err)
	front := Config{AppName: "live", StreamID: "front", Name: "Front", Enabled: true}
	require.NoError(t, m.Save(ctx, front))
	require.ErrorIs(t, m.Save(ctx, front), ErrConflict)
	next, err := m.bridge.store.Get("version")
	require.NoError(t, err)
	require.NotEqual(t, version, next)
	front = m.Status().Accessories[0].Config
	noChange := m.bridge
	require.NoError(t, m.Save(ctx, front))
	require.Same(t, noChange, m.bridge)
	changed := front
	changed.StreamID = "other"
	require.ErrorIs(t, m.Save(ctx, changed), ErrConflict)
	require.NoError(t, m.Save(ctx, Config{AppName: "live", StreamID: "back", Name: "Back", Enabled: true}))
	behind := m.Status().Accessories[1].Config
	front.Enabled = false
	require.NoError(t, m.Save(ctx, front))
	_, err = m.Preview(ctx, front.ID)
	require.ErrorIs(t, err, ErrConflict)
	require.NotContains(t, m.bridge.streams, front.ID)
	require.Contains(t, m.bridge.streams, behind.ID)
	require.NoError(t, m.Delete(ctx, front.ID))
	require.NoError(t, m.SetEnabled(ctx, false))
	require.True(t, m.Status().Bridge.Paired)
	require.False(t, m.Status().Bridge.Running)
	m.Close()
	require.ErrorIs(t, m.SetEnabled(ctx, true), os.ErrClosed)
	m = open()
	require.NoError(t, m.SetEnabled(ctx, true))
	require.NoError(t, m.Save(ctx, Config{AppName: "live", StreamID: "side", Name: "Side", Enabled: true}))
	require.Equal(t, before.Port, m.Status().Bridge.Port)
	require.True(t, m.Status().Bridge.Paired)
	restored, err := m.bridge.store.Get("uuid")
	require.NoError(t, err)
	require.Equal(t, id, restored)
	rows, err := db.ListHomeKitRecords(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	var saved record
	require.NoError(t, json.Unmarshal([]byte(rows["bridge"]), &saved))
	require.Len(t, saved.Cameras, 2)
	require.Equal(t, behind, saved.Cameras[0].Config)
	require.Equal(t, uint64(3), saved.Cameras[0].AID)
	require.Equal(t, uint64(4), saved.Cameras[1].AID)

	st := m.bridge.store
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.Error(t, m.Reset(canceled))
	require.True(t, m.Status().Bridge.Paired)
	require.NoError(t, st.Set("sample", []byte("still here")))
	require.NoError(t, m.Reset(ctx))
	require.ErrorIs(t, st.Set("late", []byte("stale")), os.ErrClosed)
	require.False(t, m.Status().Bridge.Paired)
	require.Len(t, m.Status().Accessories, 2)
	after, err := m.OpenPairing()
	require.NoError(t, err)
	require.NotEqual(t, code.Pin, after.Pin)
	replaced, err := m.bridge.store.Get("uuid")
	require.NoError(t, err)
	require.NotEqual(t, id, replaced)
	m.Close()
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{Port: before.Port})
	require.NoError(t, err)
	defer ln.Close()
	m = open()
	require.False(t, m.Status().Bridge.Running)
	require.NotEmpty(t, m.Status().Bridge.Error)
	_, err = m.Setup()
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, ln.Close())
	require.NoError(t, m.SetEnabled(ctx, true))
	require.True(t, m.Status().Bridge.Running)
}
