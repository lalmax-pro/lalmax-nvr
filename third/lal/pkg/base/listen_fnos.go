//go:build fnos_ipv4

package base

// Go may create dual-stack sockets even for 0.0.0.0. Select the family
// at bind time so existing wildcard configurations also upgrade safely.
const (
	NetworkTcp = "tcp4"
	NetworkUdp = "udp4"
	// Native lal HTTP playback is an upstream of the authenticated NVR proxy.
	localMediaHTTP = true
)
