// Modified for lalmax-nvr. See README.md for local changes.
package hap

import (
	"github.com/brutella/hap/accessory"

	"net/http"
)

func (srv *Server) getAccessories(res http.ResponseWriter, req *http.Request) {
	if !srv.IsAuthorized(req) {
		JsonError(res, JsonStatusInsufficientPrivileges)
		return
	}

	var as []*accessory.A
	as = append(as, srv.a)
	as = append(as, srv.as[:]...)

	p := struct {
		Accessories []*accessory.A `json:"accessories"`
	}{as}

	JsonOK(res, p)
}
