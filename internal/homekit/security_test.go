package homekit

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/third/hap"
	"github.com/stretchr/testify/require"
)

func TestControllerRevocation(t *testing.T) {
	ctx := t.Context()
	db, err := storage.New(filepath.Join(t.TempDir(), "test.db"))
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	m, err := New(ctx, db, nil, nil)
	require.NoError(t, err)
	defer func() { m.Close() }()
	require.NoError(t, m.SetEnabled(ctx, true))
	require.NoError(t, m.Save(ctx, Config{Name: "Front", AppName: "live", StreamID: "front", Enabled: true}))
	st := m.bridge.store
	add := func(name string, permission byte) {
		t.Helper()
		p, err := json.Marshal(hap.Pairing{Name: name, Permission: permission, PublicKey: make([]byte, 32)})
		require.NoError(t, err)
		require.NoError(t, st.Set(hex.EncodeToString([]byte(name))+".pairing", p))
	}
	add("owner-secret", hap.PermissionAdmin)
	add("other-admin", hap.PermissionAdmin)
	add("guest-secret", hap.PermissionUser)
	s := m.Status()
	require.Len(t, s.Controllers, 3)
	data, err := json.Marshal(s)
	require.NoError(t, err)
	require.NotContains(t, string(data), "secret")
	require.NotContains(t, string(data), "PublicKey")
	require.ErrorIs(t, m.Revoke(ctx, "missing", false), ErrMissing)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.Error(t, m.Revoke(cancelled, controllerID("guest-secret"), false))
	require.Len(t, m.Status().Controllers, 3)
	previous := m.bridge.ctx
	require.NoError(t, m.Revoke(ctx, controllerID("other-admin"), false))
	require.ErrorIs(t, previous.Err(), context.Canceled)
	require.Len(t, m.Status().Controllers, 2)
	require.ErrorIs(t, m.Revoke(ctx, controllerID("owner-secret"), false), ErrConflict)
	require.NoError(t, m.SetEnabled(ctx, false))
	require.NoError(t, m.Revoke(ctx, controllerID("guest-secret"), false))
	m.Close()
	m, err = New(ctx, db, nil, nil)
	require.NoError(t, err)
	require.Equal(t, []Controller{{ID: controllerID("owner-secret"), Admin: true}}, m.Status().Controllers)
	require.NoError(t, m.Revoke(ctx, controllerID("owner-secret"), true))
	require.Empty(t, m.Status().Controllers)
	require.False(t, m.Status().Bridge.Paired)
	require.Len(t, m.Status().Accessories, 1)
	require.NoError(t, m.SetEnabled(ctx, true))
	_, err = m.Setup()
	require.ErrorIs(t, err, ErrConflict)
}

func TestPairingWindowLifetime(t *testing.T) {
	b := &bridge{ctx: t.Context(), store: &store{record: record{Enabled: true, Pin: "12345679", SetupID: "ABCD"}}}
	m := Manager{bridge: b}
	_, err := m.Setup()
	require.ErrorIs(t, err, ErrConflict)
	before := time.Now()
	code, err := m.OpenPairing()
	require.NoError(t, err)
	require.WithinDuration(t, before.Add(5*time.Minute), code.ExpiresAt, time.Second)
	require.Equal(t, code.ExpiresAt, m.Status().Bridge.PairingUntil)
	same, err := m.OpenPairing()
	require.NoError(t, err)
	require.Equal(t, code.ExpiresAt, same.ExpiresAt)
	m.ClosePairing()
	_, err = m.Setup()
	require.ErrorIs(t, err, ErrConflict)
	require.True(t, m.Status().Bridge.PairingUntil.IsZero())
}

func TestAuditRedactsAndBoundsHistory(t *testing.T) {
	var m Manager
	for i := range 110 {
		m.audit.add("snapshot", "private-controller", fmt.Sprint(i))
	}
	events := m.Events()
	require.Len(t, events, 100)
	require.Equal(t, "109", events[0].StreamID)
	require.Equal(t, "10", events[99].StreamID)
	require.Equal(t, controllerID("private-controller"), events[0].Controller)
	data, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-controller")
	events[0].Event = "changed"
	require.Equal(t, "snapshot", m.Events()[0].Event)
}
