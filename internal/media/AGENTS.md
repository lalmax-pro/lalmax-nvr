# lalmax-nvr — Media engine

## Engine boundary

- Check [Engine and optional interfaces](types.go) against both [embedded lalmax](lalmax_embedded.go) and [HTTP mode](lalmax_http.go). Keep engine-specific features explicit. HTTP frame subscriptions return `ErrFramesNotSupported` so callers can fall back to RTSP.
- For stream lookup, preserve the app name and resolved stream ID. Use [substream helpers](substream.go) for main/sub selection. Build playback addresses through the engine so protocol paths and auth stay consistent.
- [In-process playback](inproc_transport.go) routes eligible WebRTC and HLS paths to the current embedded handler. Re-read it per request across restarts. HTTP-fMP4 under `/live/m4s/` requires connection hijacking and uses the network transport.
- For listener restarts, check hook registration and rebind in [lalmax_embedded.go](lalmax_embedded.go). Exercise [hook survival](embedded_hook_restart_test.go) and [transport fallback](inproc_transport_test.go).

## Frame delivery

[OnMsg](frames_subscribe.go) clones publisher data and enqueues without blocking.
On overflow, mark the next accepted message as having a gap. Preserve the
arrival time captured before queueing. A publisher stop may signal
`ErrStreamStopped` before the converter drains and closes the frame channel.

In [MediaFrame](frames.go), zero DTS is valid when `HasDTS` is set.
Access-unit subscribers receive H.264/H.265 slices together in `NALUs`.
Use [subscription tests](frames_subscribe_unit_test.go) for loss, close,
wraparound and cancellation.
