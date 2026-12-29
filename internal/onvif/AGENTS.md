# lalmax-nvr — ONVIF

This package adapts the repository's [ONVIF library](../../onvif/) to NVR
interfaces. For a SOAP parsing or serialization issue, trace the wrapper
into that library before changing camera-specific behavior.

## Where to look

- [discovery.go](discovery.go) handles multicast discovery, direct probes and Hello messages. Preserve context deadlines and distinguish discovery errors from a successful probe returning no devices.
- [client.go](client.go) owns connection state, capabilities and controller creation. Call `Connect` before device operations. Follow the existing locking around client state and serialized SOAP requests. Some cameras reject concurrent calls.
- [Recorder setup](../recorder/onvif.go) selects a profile and calls `GetStreamURIWithTransport` or `GetStreamURI`. Keep explicit profile and encoding overrides. Missing encoding may need RTSP DESCRIBE.
- [ptz.go](ptz.go) uses a profile token. For [imaging](imaging.go), resolve the physical video source token with `ResolveVideoSourceToken`. Avoid hardcoded tokens.
- For event renewals, snapshots, device administration or recorded media, see [events.go](events.go), [snapshot.go](snapshot.go), [device_mgmt.go](device_mgmt.go) and [recording.go](recording.go).

## Tests

Use [interfaces.go](interfaces.go) and [mocks.go](mocks.go) for callers.
[Service tests](service_coverage_test.go) cover disconnected clients and local
devices. [Interop tests](interop_2606_test.go) exercise token selection,
subscription recovery and recording pagination without a physical camera.
