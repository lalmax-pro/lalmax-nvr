package hap

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/brutella/hap/accessory"
	"github.com/stretchr/testify/require"
)

func TestFsStoreMigratesOnceAndPreservesRevocation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bridge")
	store := NewFsStore(dir)
	bridgeKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	phoneKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{2}, ed25519.SeedSize))
	bridge := entity{Name: "NVR", PublicKey: bridgeKey.Public().(ed25519.PublicKey), PrivateKey: bridgeKey}
	phone := entity{Name: "phone", PublicKey: phoneKey.Public().(ed25519.PublicKey)}
	for _, e := range []entity{bridge, phone, {Name: "incomplete"}} {
		b, err := json.Marshal(e)
		require.NoError(t, err)
		require.NoError(t, store.Set(keyForName(e.Name), b))
	}
	restart := func() *Server {
		t.Helper()
		s, err := NewServer(NewFsStore(dir), accessory.NewBridge(accessory.Info{Name: bridge.Name}).A)
		require.NoError(t, err)
		require.NoError(t, s.prepare())
		return s
	}

	first := restart()
	require.Equal(t, KeyPair{Public: bridge.PublicKey, Private: bridge.PrivateKey}, first.Key)
	require.Equal(t, []Pairing{{Name: phone.Name, PublicKey: phone.PublicKey, Permission: PermissionAdmin}}, first.st.Pairings())
	require.Equal(t, "0", first.txtRecords()["sf"])

	restored := restart()
	require.Equal(t, first.uuid, restored.uuid)
	require.Equal(t, first.Key, restored.Key)
	require.Equal(t, first.txtRecords(), restored.txtRecords())
	p, err := restored.st.Pairing(phone.Name)
	require.NoError(t, err)
	require.NoError(t, restored.deletePairing(p))

	// The legacy entity still exists. A restart must not import it again.
	revoked := restart()
	require.Equal(t, "1", revoked.txtRecords()["sf"])
	_, err = revoked.st.Pairing(phone.Name)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, revoked.st.DeleteKeyPair(bridge.Name))
	rotated := restart()
	require.NotEqual(t, bridge.PublicKey, rotated.Key.Public)
	require.Equal(t, rotated.Key, restart().Key)
}

func TestFsStoreMalformedLegacyRecordCanBeRetried(t *testing.T) {
	store := NewFsStore(t.TempDir())
	require.NoError(t, store.Set("broken.entity", []byte("{")))
	_, err := NewServer(store, accessory.NewBridge(accessory.Info{Name: "NVR"}).A)
	var syntax *json.SyntaxError
	require.ErrorAs(t, err, &syntax)
	_, err = store.Get("schema")
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, store.Delete("broken.entity"))
	require.NoError(t, migrate(&storer{store}))
	schema, err := store.Get("schema")
	require.NoError(t, err)
	require.Equal(t, "1", string(schema))
}
