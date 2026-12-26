// Modified for lalmax-nvr. See README.md for local changes.
package hap

import (
	"bytes"
	"net/http"

	"github.com/brutella/hap/tlv8"
)

type pairingPayload struct {
	Identifier string `tlv8:"1"`
	PublicKey  []byte `tlv8:"3"`
	Permission byte   `tlv8:"11"`
}

func (srv *Server) pairings(res http.ResponseWriter, req *http.Request) {
	if !srv.IsAuthorized(req) {
		JsonError(res, JsonStatusInsufficientPrivileges)
		return
	}
	d := struct {
		Method     byte   `tlv8:"0"`
		Identifier string `tlv8:"1,optional"`
		PublicKey  []byte `tlv8:"3,optional"`
		Permission byte   `tlv8:"11,optional"`
		State      byte   `tlv8:"6"`
	}{}
	if err := tlv8.UnmarshalReader(req.Body, &d); err != nil || d.State != M1 {
		srv.audit("access_denied", srv.Controller(req.RemoteAddr))
		tlv8Error(res, M2, TlvErrorInvalidRequest)
		return
	}

	srv.pairMu.Lock()
	defer srv.pairMu.Unlock()
	ss, err := srv.getSession(req.RemoteAddr)
	if err != nil || ss.Pairing.Permission != PermissionAdmin {
		srv.audit("access_denied", srv.Controller(req.RemoteAddr))
		tlv8Error(res, M2, TlvErrorAuthentication)
		return
	}
	ok := struct {
		State byte `tlv8:"6"`
	}{State: M2}
	switch d.Method {
	case MethodAddPairing:
		if d.Identifier == "" || len(d.PublicKey) != 32 || d.Permission > PermissionAdmin {
			srv.audit("access_denied", ss.Pairing.Name)
			tlv8Error(res, M2, TlvErrorInvalidRequest)
			return
		}
		prev, err := srv.st.Pairing(d.Identifier)
		if err == nil && !bytes.Equal(prev.PublicKey, d.PublicKey) {
			srv.audit("access_denied", ss.Pairing.Name)
			tlv8Error(res, M2, TlvErrorAuthentication)
			return
		}
		p := Pairing{Name: d.Identifier, PublicKey: d.PublicKey, Permission: d.Permission}
		demote := err == nil && prev.Permission == PermissionAdmin && p.Permission == PermissionUser
		if demote && !srv.otherAdmin(p.Name) {
			srv.audit("access_denied", ss.Pairing.Name)
			tlv8Error(res, M2, TlvErrorAuthentication)
			return
		}
		if err := srv.savePairing(p); err != nil {
			tlv8Error(res, M2, TlvErrorUnknown)
			return
		}
		srv.audit("controller_added", p.Name)
		tlv8OK(res, ok)
		if demote {
			_ = http.NewResponseController(res).Flush()
			srv.disconnectController(p.Name)
		}
	case MethodDeletePairing:
		p, err := srv.st.Pairing(d.Identifier)
		if err != nil {
			srv.audit("access_denied", ss.Pairing.Name)
			tlv8Error(res, M2, TlvErrorUnknownPeer)
			return
		}
		// Remove dependents first so even a partial storage failure keeps an admin.
		if p.Permission == PermissionAdmin && !srv.otherAdmin(p.Name) {
			for _, other := range srv.st.Pairings() {
				if other.Name == p.Name {
					continue
				}
				if srv.deletePairing(other) != nil {
					tlv8Error(res, M2, TlvErrorUnknown)
					return
				}
				srv.audit("controller_removed", other.Name)
				srv.disconnectController(other.Name)
			}
		}
		if srv.deletePairing(p) != nil {
			tlv8Error(res, M2, TlvErrorUnknown)
			return
		}
		srv.audit("controller_removed", p.Name)
		tlv8OK(res, ok)
		_ = http.NewResponseController(res).Flush()
		srv.disconnectController(p.Name)
	case MethodListPairings:
		ps := srv.st.Pairings()
		resp := make([]pairingPayload, len(ps))
		for i, p := range ps {
			resp[i] = pairingPayload{Identifier: p.Name, PublicKey: p.PublicKey, Permission: p.Permission}
		}
		tlv8OK(res, resp)
	default:
		srv.audit("access_denied", ss.Pairing.Name)
		tlv8Error(res, M2, TlvErrorInvalidRequest)
	}
}

func (srv *Server) otherAdmin(name string) bool {
	for _, p := range srv.st.Pairings() {
		if p.Name != name && p.Permission == PermissionAdmin {
			return true
		}
	}
	return false
}

func (srv *Server) disconnectController(name string) {
	for addr, c := range srv.conns() {
		if srv.Controller(addr) == name {
			srv.connStateEvent(c, http.StateClosed)
			c.Close()
		}
	}
}
