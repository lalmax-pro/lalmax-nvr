//go:build !linux

package main

import (
	"errors"
	"net/http"
)

func serveOTAProbe(string, http.Handler) (func(), error) {
	return nil, errors.New("the OTA probe requires Linux")
}
