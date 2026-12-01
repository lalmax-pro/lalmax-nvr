//go:build !linux

package upgrade

import (
	"context"
	"net"
)

func dialInstaller(context.Context, string) (net.Conn, error) {
	return nil, ErrNoInstaller
}
