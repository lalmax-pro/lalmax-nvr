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
- Replace mDNS advertisements when the pairing flag changes. The original
  in-place TXT update races with concurrent queries in dnssd v1.2.14.
- Preserve assigned service and characteristic IDs when adding services,
  propagate migration failures, and omit PIN values from error messages.

Run `go test -race ./third/hap ./internal/homekit` when updating this package.
Also verify pairing, encrypted requests, stream negotiation and restart
with an independent controller.
