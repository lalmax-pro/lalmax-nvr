---
name: lalmax-nvr-dlna
description: Diagnose LAN DLNA MediaServer discovery, UPnP catalog browsing, HTTP-TS live streams and MP4 recordings. 适用于电视搜不到 NVR、DLNA 目录为空、直播打不开或录像拖动失败。
---

# Trace one DLNA playback request

Identify the first failure in discovery, directory browsing or media delivery.
Use the selected interface and advertised address from the [LAN guide](../../../docs/zh/dlna.md).
Keep access scoped to the trusted network.

## Follow the request

1. **No device.** Inspect [settings apply](../../../internal/api/handlers_system.go) for `dlna_error` and [startup](../../../cmd/lalmax-nvr/app_lifecycle.go) for listener errors. Compare the [SSDP interface](../../../internal/dlna/ssdp.go) and advertised LOCATION with the player's network. SSDP uses UDP 1900. The device XML and media use a separate HTTP listener on `dlna.port`.
2. **Device but empty catalog.** Follow `/dlna/device.xml` to ContentDirectory Browse in [the service](../../../internal/dlna/service.go). Check client CIDRs, include flags, object ID, pagination and recording limit. Compare the [DIDL response](../../../internal/dlna/xml.go) and escaped resource URLs with the catalog.
3. **Live fails.** A listed camera may be offline. Check active stream state and the engine's `httpts` URL. HEAD checks availability without fetching the upstream body. For a GET returning 503, distinguish viewer exhaustion (`Retry-After`) from an unavailable upstream. For slow first video check keyframe spacing and GOP cache settings.
4. **Recording fails.** Compare the recording ID with the indexed file and storage root. Verify byte ranges using a temporary MP4. Follow [recording recovery](../lalmax-nvr-recording/SKILL.md) for a missing row or file.

## Local checks

```sh
go test ./internal/dlna -run 'Test(DLNACatalog|DLNAMedia|DLNAPort|ActivePushes|DIDL|ParseST|CIDR|DeviceDescription|Notify|SearchAll|WriteLiveHeader)'
```

These checks cover packet formatting and HTTP behavior. They cannot confirm
multicast delivery or decoding on a particular TV.
