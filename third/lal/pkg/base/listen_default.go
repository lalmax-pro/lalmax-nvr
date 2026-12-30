//go:build !fnos_ipv4

package base

// Keep Go's normal address-family selection outside the native fnOS package.
const (
	NetworkTcp     = "tcp"
	NetworkUdp     = "udp"
	localMediaHTTP = false
)
