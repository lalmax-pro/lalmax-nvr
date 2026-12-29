---
name: lalmax-nvr-homekit
description: Trace Apple HomeKit camera sharing, HAP bridge pairing, thumbnails and SRTP preview. 适用于 Apple 家庭搜不到网桥、配对窗口异常、摄像头共享失败、缩略图或实时画面缺失。
---

# Trace an Apple Home camera

Start with the [bridge settings](../../../web/src/lib/components/HomeKitSettings.svelte),
accessory ID, app name and stream ID. Keep pairing codes, QR images, keys and
raw controller IDs out of reports. Use the [setup guide](../../../docs/zh/homekit.md)
for LAN prerequisites.

## Locate the failure

- **Unavailable or missing bridge.** [StartHomeKit](../../../internal/api/handlers_homekit.go) needs a database and an engine supporting `SubscribeHomeKit`. Distinguish manager initialization failure from an enabled bridge with no running listener. Check the saved port, LAN discovery and [bridge startup](../../../internal/homekit/server.go) before considering any pairing changes.
- **Code disappeared.** Compare UI visibility with the server's pairing window. At `/api/settings/homekit/setup`, POST opens, GET reads and DELETE closes it. Check the paired state, expiry and lockout for 409 or 429. Reset replaces the bridge identity and revokes all controllers.
- **Cannot share a stream.** Compare the exact app and stream with the API summary. Check internal stream and substream exclusions and any configured playback token map. A saved accessory can still be disabled while offline.
- **Thumbnail only.** Check [exact group lookup](../../../internal/media/frames_subscribe.go), [session negotiation](../../../internal/homekit/negotiation.go), H.264 keyframes, optional Opus and UDP feedback. After a long suspension, open a new session.
- **Live only.** Follow `homeKitSnapshot` in the API. A matching live camera main stream uses its configured snapshot source. Other streams try the keyframe path then a stream preview. Compare the same accessory in the settings preview.

## Local checks

```sh
go test ./internal/homekit -run 'Test(PairingWindow|Audit|Snapshot|Preview|Stream|InvalidStream|ConcurrentStreams|PendingStream|SuspendedStream|Disconnect|SendMedia|SuspendResume)'
go test ./internal/api -run 'TestHomeKitSnapshot'
go test ./internal/media -run 'TestHomeKitExactStream'
npm --prefix web test -- HomeKitSettings.test.ts
```

These exercise simulated sessions and settings. Discovery and pairing with a
physical controller need a separate LAN check.
