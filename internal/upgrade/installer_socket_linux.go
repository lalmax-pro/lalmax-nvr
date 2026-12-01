package upgrade

import (
	"context"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

func dialInstaller(ctx context.Context, socket string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err == nil {
		var peerErr error
		err = raw.Control(func(fd uintptr) {
			peer, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
			if err != nil || peer.Uid != 0 {
				peerErr = ErrNoInstaller
			}
		})
		if err == nil && peerErr == nil {
			return conn, nil
		}
	}
	conn.Close()
	return nil, ErrNoInstaller
}
