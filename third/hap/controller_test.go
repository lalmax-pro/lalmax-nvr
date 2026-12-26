package hap

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/chacha20poly1305"
	"github.com/brutella/hap/curve25519"
	"github.com/brutella/hap/hkdf"
	"github.com/brutella/hap/tlv8"
	"github.com/stretchr/testify/require"
)

// A paired controller must verify on each new connection, even when pairing
// is closed. Exercise the switch from plain HTTP to encrypted HAP in place.
func TestControllerReconnect(t *testing.T) {
	cam := accessory.NewCamera(accessory.Info{Name: "Front"})
	s, err := NewServer(NewMemStore(), accessory.NewBridge(accessory.Info{Name: "NVR"}).A, cam.A)
	require.NoError(t, err)
	require.NoError(t, s.prepare())
	pub, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	owner := Pairing{Name: "owner", PublicKey: pub, Permission: PermissionAdmin}
	require.NoError(t, s.st.SavePairing(owner))
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	serverDone := make(chan error, 1)
	go func() { serverDone <- s.ss.Serve(&listener{ln}) }()
	defer func() { s.ss.Close(); require.ErrorIs(t, <-serverDone, http.ErrServerClosed) }()
	transport, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
	require.NoError(t, err)
	c := newConn(transport)
	defer c.Close()
	require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	input := bufio.NewReader(c)
	exchange := func(method, path string, data []byte, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+ln.Addr().String()+path, bytes.NewReader(data))
		require.NoError(t, err)
		require.NoError(t, req.Write(c))
		resp, err := http.ReadResponse(input, req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, status, resp.StatusCode)
		return body
	}
	denied := exchange("GET", "/accessories", nil, http.StatusBadRequest)
	require.NotContains(t, string(denied), "Front")
	verify := func(state byte, msg any) pairVerifyPayload {
		t.Helper()
		data, err := tlv8.Marshal(msg)
		require.NoError(t, err)
		var reply pairVerifyPayload
		require.NoError(t, tlv8.Unmarshal(exchange("POST", "/pair-verify", data, http.StatusOK), &reply))
		require.Equal(t, state+1, reply.State)
		return reply
	}
	ephemeral, private := curve25519.GenerateKeyPair()
	reply := verify(M1, struct {
		State     byte   `tlv8:"6"`
		PublicKey []byte `tlv8:"3"`
	}{M1, ephemeral[:]})
	require.Len(t, reply.PublicKey, 32)
	shared := curve25519.SharedSecret(private, [32]byte(reply.PublicKey))
	encKey, err := hkdf.Sha512(shared[:], []byte("Pair-Verify-Encrypt-Salt"), []byte("Pair-Verify-Encrypt-Info"))
	require.NoError(t, err)
	n := len(reply.EncryptedData) - 16
	require.Positive(t, n)
	data, err := chacha20poly1305.DecryptAndVerify(encKey[:], []byte("PV-Msg02"), reply.EncryptedData[:n], [16]byte(reply.EncryptedData[n:]), nil)
	require.NoError(t, err)
	var bridge pairVerifyPayload
	require.NoError(t, tlv8.Unmarshal(data, &bridge))
	require.Equal(t, s.uuid, bridge.Identifier)
	require.True(t, ed25519.Verify(s.Key.Public, bytes.Join([][]byte{reply.PublicKey, []byte(s.uuid), ephemeral[:]}, nil), bridge.Signature))

	proof := ed25519.Sign(key, bytes.Join([][]byte{ephemeral[:], []byte(owner.Name), reply.PublicKey}, nil))
	data, err = tlv8.Marshal(struct {
		Identifier string `tlv8:"1"`
		Signature  []byte `tlv8:"10"`
	}{owner.Name, proof})
	require.NoError(t, err)
	sealed, tag, err := chacha20poly1305.EncryptAndSeal(encKey[:], []byte("PV-Msg03"), data, nil)
	require.NoError(t, err)
	verify(M3, struct {
		State         byte   `tlv8:"6"`
		EncryptedData []byte `tlv8:"5"`
	}{M3, append(sealed, tag[:]...)})
	peer, err := newSession(shared, owner)
	require.NoError(t, err)
	peer.encryptKey, peer.decryptKey = peer.decryptKey, peer.encryptKey
	c.ss = peer
	var list struct {
		Accessories []struct {
			ID uint64 `json:"aid"`
		}
	}
	body := exchange("GET", "/accessories", nil, http.StatusOK)
	require.Greater(t, len(body), packetLengthMax)
	require.NoError(t, json.Unmarshal(body, &list))
	require.Len(t, list.Accessories, 2)
	require.Equal(t, cam.Id, list.Accessories[1].ID)
	require.Equal(t, owner.Name, s.Controller(c.LocalAddr().String()))
	require.NoError(t, c.Close())
	require.Eventually(t, func() bool { return len(s.conns()) == 0 && len(s.sessions()) == 0 }, time.Second, time.Millisecond)
}
