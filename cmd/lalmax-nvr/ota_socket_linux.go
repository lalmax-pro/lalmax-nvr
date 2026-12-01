//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
)

type rootPeerListener struct{ *net.UnixListener }

func (l rootPeerListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		var peer *syscall.Ucred
		raw, err := conn.SyscallConn()
		if err == nil {
			var credentialErr error
			err = raw.Control(func(fd uintptr) {
				peer, credentialErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
			})
			if err == nil && credentialErr == nil && peer != nil && peer.Uid == 0 {
				return conn, nil
			}
		}
		_ = conn.Close()
	}
}

func serveOTAProbe(path string, handler http.Handler) (func(), error) {
	if info, err := os.Lstat(path); err == nil {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if info.Mode()&os.ModeSocket == 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
			return nil, errors.New("OTA probe path must be an NVR-owned Unix socket")
		}
		conn, dialErr := net.DialTimeout("unix", path, 250*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("OTA probe is already listening")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("check previous OTA probe socket: %w", dialErr)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second,
		WriteTimeout: 75 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096,
	}
	go func() {
		if err := server.Serve(rootPeerListener{listener}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("OTA probe stopped", "error", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if server.Shutdown(ctx) != nil {
			_ = server.Close()
		}
	}, nil
}
