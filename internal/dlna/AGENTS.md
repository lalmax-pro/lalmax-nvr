# lalmax-nvr — DLNA

## Discovery and catalog

- [Service.Apply](service.go) stops the old service and restarts it when enabled. Check cleanup after partial startup, including the HTTP listener, multicast membership and [separate SSDP sender](ssdp.go). Send replies and NOTIFY from the sender socket.
- Keep the advertised address consistent across SSDP LOCATION, the device description and item URLs. Preserve [XML escaping](xml.go) for both DIDL and the outer SOAP response. Test titles with XML metacharacters and stream IDs requiring path escaping.
- The live catalog adds active streams after registered cameras and deduplicates by stream ID. The recording query applies `MaxBrowseCount` before Browse pagination. Check total matches and returned count independently.

## HTTP delivery

Keep all routes behind the service enablement and CIDR guard. Directory
visibility controls affect browsing. Check direct media requests separately.
Live and recording GETs share viewer capacity. Release it on every exit and
keep HEAD probes outside the limiter.

Preserve raw MPEG-TS framing when hijacking a live connection and the
flushing fallback for other writers. Recordings use `storage.ValidatePath`
and `http.ServeFile` for range support. Cover both paths in the
[HTTP tests](service_coverage_test.go). See the [DLNA workflow](../../.agents/skills/lalmax-nvr-dlna/SKILL.md)
for discovery and playback checks.
