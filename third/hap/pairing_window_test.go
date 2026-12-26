package hap

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/tlv8"
	"github.com/stretchr/testify/require"
)

func bridgeServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(NewMemStore(), accessory.NewBridge(accessory.Info{Name: "NVR"}).A)
	require.NoError(t, err)
	s.Pin = "03145278"
	return s
}

func pairingRequest(t *testing.T, h http.HandlerFunc, peer string, data pairSetupPayload) byte {
	t.Helper()
	body := []byte{0, 1, data.Method, 6, 1, data.State}
	if data.Identifier != "" {
		body = append(body, 1, byte(len(data.Identifier)))
		body = append(body, data.Identifier...)
	}
	if data.PublicKey != nil {
		body = append(body, 3, byte(len(data.PublicKey)))
		body = append(body, data.PublicKey...)
	}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.RemoteAddr = peer
	w := httptest.NewRecorder()
	h(w, req)
	var response pairSetupPayload
	require.NoError(t, tlv8.Unmarshal(w.Body.Bytes(), &response))
	return response.Error
}

func TestPairingClosedByDefault(t *testing.T) {
	s := bridgeServer(t)
	require.Equal(t, byte(TlvErrorUnavailable), pairingRequest(t, s.pairSetup, "phone", pairSetupPayload{State: M1}))
}

func TestOnlyAdminCanListControllers(t *testing.T) {
	s := bridgeServer(t)
	s.setSession("guest", &session{Pairing: Pairing{Name: "guest", Permission: PermissionUser}})
	require.Equal(t, byte(TlvErrorAuthentication), pairingRequest(t, s.pairings, "guest", pairSetupPayload{State: M1, Method: MethodListPairings}))
}

func TestPairingWindowExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := bridgeServer(t)
		w := new(PairingWindow)
		s.Window = w
		m1 := pairSetupPayload{State: M1}
		require.Equal(t, byte(TlvErrorUnavailable), pairingRequest(t, s.pairSetup, "phone", m1))
		first, ok := w.Open()
		require.True(t, ok)
		require.Equal(t, 5*time.Minute, time.Until(first))
		time.Sleep(4 * time.Minute)
		again, ok := w.Open()
		require.True(t, ok)
		require.Equal(t, first, again)
		require.Zero(t, pairingRequest(t, s.pairSetup, "phone", m1))
		for range 5 {
			require.Equal(t, byte(TlvErrorBusy), pairingRequest(t, s.pairSetup, "other", m1))
		}
		time.Sleep(time.Minute)
		until, locked := w.Status()
		require.Zero(t, until)
		require.Zero(t, locked)
		require.Equal(t, byte(TlvErrorUnavailable), pairingRequest(t, s.pairSetup, "phone", pairSetupPayload{State: M3}))
		w.Open()
		require.Equal(t, byte(TlvErrorUnavailable), pairingRequest(t, s.pairSetup, "phone", pairSetupPayload{State: M3}))
		require.Zero(t, pairingRequest(t, s.pairSetup, "other", m1))
		w.Close()
		require.Equal(t, byte(TlvErrorUnavailable), pairingRequest(t, s.pairSetup, "other", pairSetupPayload{State: M5}))
	})
}

func TestPairingThrottleAcrossListeners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := new(PairingWindow)
		var events []string
		attempt := func() byte {
			t.Helper()
			s := bridgeServer(t)
			s.Window = w
			s.Audit = func(event, controller string) { events = append(events, event) }
			require.Zero(t, pairingRequest(t, s.pairSetup, "phone", pairSetupPayload{State: M1}))
			return pairingRequest(t, s.pairSetup, "phone", pairSetupPayload{State: M3})
		}
		w.Open()
		require.Equal(t, byte(TlvErrorAuthentication), attempt())
		time.Sleep(5 * time.Minute)
		for range 4 {
			w.Close()
			_, ok := w.Open()
			require.True(t, ok)
			require.Equal(t, byte(TlvErrorAuthentication), attempt())
		}
		require.Equal(t, byte(TlvErrorMaxTries), attempt())
		require.Equal(t, "pairing_locked", events[len(events)-1])
		w.Close()
		until, locked := w.Status()
		require.Zero(t, until)
		require.Equal(t, 5*time.Minute, time.Until(locked))
		_, ok := w.Open()
		require.False(t, ok)
		s := bridgeServer(t)
		s.Window = w
		require.Equal(t, byte(TlvErrorMaxTries), pairingRequest(t, s.pairSetup, "new", pairSetupPayload{State: M1}))
		time.Sleep(5 * time.Minute)
		until, locked = w.Status()
		require.Zero(t, until)
		require.Zero(t, locked)
		_, ok = w.Open()
		require.True(t, ok)
		require.Equal(t, byte(TlvErrorAuthentication), attempt())
	})
}

func TestRemoveControllerDisconnectsOnlyOwner(t *testing.T) {
	s := bridgeServer(t)
	a := Pairing{Name: "owner", Permission: PermissionAdmin}
	b := Pairing{Name: "guest", Permission: PermissionUser}
	require.NoError(t, s.savePairing(a))
	require.NoError(t, s.savePairing(b))
	s.setSession("phone", &session{Pairing: a})
	local, remote := net.Pipe()
	defer remote.Close()
	conn := newConn(local)
	defer conn.Close()
	s.connStateEvent(conn, http.StateNew)
	addr := conn.RemoteAddr().String()
	s.setSession(addr, &session{Pairing: b})
	require.Equal(t, "guest", s.Controller(addr))
	var disconnected []string
	s.OnDisconnect = func(key string) { disconnected = append(disconnected, key) }
	var events []string
	s.Audit = func(event, controller string) { events = append(events, event+" "+controller) }
	require.Zero(t, pairingRequest(t, s.pairings, "phone", pairSetupPayload{State: M1, Method: MethodDeletePairing, Identifier: b.Name}))
	s.connStateEvent(conn, http.StateClosed)
	require.Equal(t, []string{addr}, disconnected)
	require.Equal(t, []string{"controller_removed guest"}, events)
	require.Empty(t, s.Controller(addr))
	require.Equal(t, "owner", s.Controller("phone"))
	require.Equal(t, []Pairing{a}, s.st.Pairings())
}

func TestMalformedVerificationIsAudited(t *testing.T) {
	s := bridgeServer(t)
	var events []string
	s.Audit = func(event, controller string) { events = append(events, event+" "+controller) }
	s.setSession("phone", &pairVerifySession{})
	require.Equal(t, byte(TlvErrorAuthentication), pairingRequest(t, s.pairVerify, "phone", pairSetupPayload{State: M3}))
	require.Equal(t, []string{"verify_failed "}, events)
	require.Empty(t, s.Controller("phone"))
}
