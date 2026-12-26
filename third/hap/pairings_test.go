package hap

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/brutella/hap/tlv8"
	"github.com/stretchr/testify/require"
)

func TestManageBridgeControllers(t *testing.T) {
	s := bridgeServer(t)
	require.Equal(t, "1", s.txtRecords()["sf"])
	owner := Pairing{Name: "owner", PublicKey: bytes.Repeat([]byte{1}, 32), Permission: PermissionAdmin}
	require.NoError(t, s.savePairing(owner))
	s.setSession("phone", &session{Pairing: owner})
	advert := s.txtRecords()
	require.Equal(t, "0", advert["sf"])
	require.Equal(t, "2", advert["ci"])

	post := func(method byte, controller pairingPayload) []byte {
		t.Helper()
		body := []byte{0, 1, method, 6, 1, M1}
		if method == MethodAddPairing {
			payload, err := tlv8.Marshal(controller)
			require.NoError(t, err)
			body = append(body, payload...)
		}
		req := httptest.NewRequest(http.MethodPost, "/pairings", bytes.NewReader(body))
		req.RemoteAddr = "phone"
		w := httptest.NewRecorder()
		s.ss.Handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, HTTPContentTypePairingTLV8, w.Header().Get("Content-Type"))
		return w.Body.Bytes()
	}
	add := func(p pairingPayload, code byte) {
		t.Helper()
		var response pairSetupPayload
		require.NoError(t, tlv8.Unmarshal(post(MethodAddPairing, p), &response))
		require.Equal(t, M2, response.State)
		require.Equal(t, code, response.Error)
	}

	key := bytes.Repeat([]byte{2}, 32)
	add(pairingPayload{"hub", key[:31], PermissionUser}, TlvErrorInvalidRequest)
	add(pairingPayload{"hub", key, 2}, TlvErrorInvalidRequest)
	add(pairingPayload{owner.Name, key, PermissionAdmin}, TlvErrorAuthentication)
	add(pairingPayload{owner.Name, owner.PublicKey, PermissionUser}, TlvErrorAuthentication)
	require.Equal(t, []Pairing{owner}, s.st.Pairings())

	hub := pairingPayload{"hub", key, PermissionAdmin}
	add(hub, 0)
	listed := post(MethodListPairings, pairingPayload{})
	for _, want := range []pairingPayload{{owner.Name, owner.PublicKey, PermissionAdmin}, hub} {
		entry, err := tlv8.Marshal(want)
		require.NoError(t, err)
		require.True(t, bytes.Contains(listed, entry), "missing controller %s", want.Identifier)
	}

	local, remote := net.Pipe()
	defer remote.Close()
	conn := newConn(local)
	defer conn.Close()
	s.connStateEvent(conn, http.StateNew)
	addr := conn.RemoteAddr().String()
	s.setSession(addr, &session{Pairing: Pairing{Name: hub.Identifier, PublicKey: key, Permission: PermissionAdmin}})
	hub.Permission = PermissionUser
	add(hub, 0)
	require.Empty(t, s.Controller(addr))
	require.Equal(t, owner.Name, s.Controller("phone"))
	stored, err := s.st.Pairing(hub.Identifier)
	require.NoError(t, err)
	require.Equal(t, PermissionUser, stored.Permission)

	remove := func(id string) byte {
		t.Helper()
		return pairingRequest(t, s.pairings, "phone", pairSetupPayload{State: M1, Method: MethodDeletePairing, Identifier: id})
	}
	require.Equal(t, byte(TlvErrorUnknownPeer), remove("missing"))
	require.Zero(t, remove(owner.Name))
	require.Empty(t, s.st.Pairings())
	require.Equal(t, "1", s.txtRecords()["sf"])
	require.Equal(t, advert["sh"], s.txtRecords()["sh"])
}
