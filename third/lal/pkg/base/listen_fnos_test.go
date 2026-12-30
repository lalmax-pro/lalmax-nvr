//go:build fnos_ipv4

package base

import (
	"net"
	"testing"
)

func TestFnOSMediaHTTPIsLoopbackOnly(t *testing.T) {
	// Include addresses persisted by older installations and per-route overrides.
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0", "127.0.0.1:0"} {
		t.Run(addr, func(t *testing.T) {
			ln, err := listen(LocalAddrCtx{Addr: addr})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			if got := ln.Addr().(*net.TCPAddr).IP.String(); got != "127.0.0.1" {
				t.Fatalf("lal HTTP bound to %s, want IPv4 loopback", got)
			}
		})
	}
}
