---
name: lalmax-nvr-media-sources
description: Diagnose IPTV M3U import, channel refresh, HLS proxy playback, Emby library publishing and shared HLS pulls. 适用于 IPTV 频道导入或刷新、能预览却不能录像、Emby 发布失败、片尾循环或拉流未停止。
---

# Trace a library source into the NVR

Start at [Media Sources](../../../web/src/routes/MediaSources.svelte) with
the source type, channel or item ID and NVR stream ID. Redact upstream URLs,
headers, proxy query strings and credentials.

## Identify the playback path

- **IPTV catalog.** Follow [import and commit](../../../internal/api/handlers_iptv.go) through the [IPTV service](../../../internal/iptv/service.go). Check the selected entries, probe status and external IDs. Refresh updates matching saved channels. A new playlist entry still needs import.
- **IPTV browser playback.** Inspect the first failing manifest, child playlist, segment or key in the [same-origin proxy](../../../internal/iptv/hls_proxy.go). Check relative URL resolution after redirects, request headers and Range handling. Browser preview can work with no active NVR publisher.
- **IPTV publishing or recording.** Follow the [scheduler hookup](../../../cmd/lalmax-nvr/recording_wiring.go) to `ReconcileSources`. An enabled, recordable channel needs one pull while manual publication, a desired recording or an active event requires it. If the stream is already active, continue with [recording](../lalmax-nvr-recording/SKILL.md).
- **Emby.** Follow [item publication](../../../internal/api/handlers_emby.go) to [PlaybackInfo and master playlist creation](../../../internal/emby/service.go). Check the media source ID and session renewal on repeat. Compare persisted loop and publish flags after natural completion, explicit stop and recovery.
- **Both sources stall.** [Application wiring](../../../cmd/lalmax-nvr/extension_wiring.go) shares one [HLS pull manager](../../../internal/media/hls_pull.go). Check embedded publishing support, the shared `IPTV.MaxConcurrentPulls` limit, duplicate stream IDs and track support before changing either client.

## Local checks

```sh
go test -short ./internal/iptv ./internal/emby
go test ./internal/api -run 'Test(IPTV|Api2IOIPTV|EmbyAPI)'
go test ./internal/media -run 'Test(HLSPull|HeaderClient|ClassifyHLSTracks|AttachHLSTracks|SanitizeHLSPull)'
go test ./internal/storage -run 'Test(CovIPTV|IPTVImportAndChannelRoundTrip|EmbyRecoveryListingSQLite)'
```

Keep short mode for local IPTV checks to skip third-party playlist probes.
