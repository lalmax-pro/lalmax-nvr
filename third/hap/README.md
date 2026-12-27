# HAP server transport

This directory contains the Go server package and tests from
[brutella/hap v0.0.35](https://github.com/brutella/hap/tree/v0.0.35),
under the [Apache 2.0 license](LICENSE). The accessory, characteristic, RTP,
TLV and cryptographic packages still come from the pinned module.

Local changes for the NVR

- Accept an already bound listener and limit HTTP headers and write time.
- Keep active connections and notifications local to each server.
  Synchronize session upgrades and writes, flush the unpair response before
  closing connections, and read characteristic values through the accessor.
- Preserve pending HTTP reads across the Pair-Verify switch. Buffer and verify
  one HAP frame at a time, retaining partial frames across read deadlines.
- Replace mDNS advertisements when the pairing flag changes. The original
  in-place TXT update races with concurrent queries in dnssd v1.2.14.
- Preserve assigned service and characteristic IDs when adding services,
  propagate migration failures, and omit PIN values from error messages.
- Keep initial setup closed until the host opens a five-minute pairing window.
  Check the window for each handshake step and before saving the controller.
  Five failures within five minutes lock the bridge for five minutes. Reopening
  the window or replacing the listener cannot clear the in-memory cooldown.
- Restrict controller management to paired administrators. Notify the host
  when a connection closes so it can stop any associated media sessions.
- Send audit events to the host for redaction instead of logging pairing
  payloads, identifiers or notification bodies.

Run `go test -race ./third/hap ./internal/homekit` when updating this package.
Also verify pairing, encrypted requests, stream negotiation and restart
with an independent controller.
