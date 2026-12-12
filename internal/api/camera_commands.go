package api

import (
	"errors"
	"net/http"

	"github.com/lalmax-pro/lalmax-nvr/internal/adapter/cameradeps"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/cameras"
)

// Older embedders attach the media engine after constructing the handler.
// Snapshot dependencies only when dispatching, never cache a second manager.
func (h *Handler) cameraCommands() cameras.Service {
	return cameras.Service{Port: cameradeps.Port{DB: h.db, Manager: h.camMgr, Engine: h.mediaEngine}}
}

func writeCameraReadError(w http.ResponseWriter, err error) bool {
	for _, missing := range []error{cameras.ErrNoStream, cameras.ErrNoCamera, cameras.ErrNoOwner, cameras.ErrNoArchive} {
		if errors.Is(err, missing) {
			writeError(w, http.StatusNotFound, missing.Error())
			return true
		}
	}
	for _, read := range []error{cameras.ErrReadStream, cameras.ErrReadCamera, cameras.ErrReadBinding, cameras.ErrReadOwner} {
		if errors.Is(err, read) {
			logger.Error(read.Error(), "err", err)
			writeError(w, http.StatusInternalServerError, read.Error())
			return true
		}
	}
	return false
}
