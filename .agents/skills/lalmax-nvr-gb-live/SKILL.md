---
name: lalmax-nvr-gb-live
description: Diagnose or implement GB28181 live play in lalmax-nvr, including WHEP, RTSP and RTMP missing-stream hooks, SIP session reuse and recording without viewers. 适用于国标实时点播黑屏、重复 INVITE、通道别名和断线恢复。
---

# Trace GB28181 live play

Track the device ID, channel ID, requested stream ID, resolved stream ID and
SSRC together. The default channel key is `deviceID:channelID`. A bound alias
may be the only valid playback address.

## Identify the trigger

- **Manual HTTP play** starts at `handleGB28181Play` in `internal/api/handlers_gb28181.go`. Trace `ensure` into `Service.Manual` in `internal/application/gbplay/live.go`. Manual play can synchronize camera state. Historical playback uses the separate `handleGB28181Playback` path.
- **Missing live stream** starts at `GBOnDemand.OnHookEvent` in `internal/adapter/streamhook/gb_on_demand.go`. Check the hook event, app, schema and exact requested stream. WHEP, RTSP and RTMP share per-channel deduplication and cooldown. Follow `Candidate` and `OnDemand` through `cmd/lalmax-nvr/gb28181_live_wiring.go`. This path revalidates the binding without creating a camera.
- **Recording with no viewer** starts in `cmd/lalmax-nvr/gb28181_recording.go`. Trace the plan and `EnsureRecording` before investigating browser requests.

## Separate signaling from media

1. For a missing or duplicate INVITE, check online state, alias resolution and dialog reuse. Follow the adapter in `internal/adapter/gbplaydeps/` into `internal/gb28181/` for SIP ownership. If a binding changes mid-INVITE, rollback may dispose only the dialog created for that request.
2. For a successful INVITE with black video, inspect `Media.Ready` in `internal/adapter/gbplaydeps/deps.go`. Check for an active publisher and video FPS or a recent frame. With `ensure=true`, HTTP success can still report `starting`. Compare the actual publisher app and resolved stream with the URL used by the player.
3. For reload or reconnect failures, check the borrowed server lifetime and `recoveryGuard` in the wiring file. Recovery consults persisted bindings without taking the App reload lock while shutdown waits for workers.

## Focused checks

```sh
go test ./internal/application/gbplay ./internal/adapter/streamhook
go test ./internal/api -run 'Test(GBOnDemand|GB28181Play|GB28181ControlRoutePermissions)'
go test ./cmd/lalmax-nvr -run 'Test(RecoveryGuard|GBRecording|GBRuntime)'
```

For a reuse regression, exercise two protocols requesting one channel or
change the binding during INVITE. Check which dialog survives. These tests
do not establish that a physical device is sending decodable RTP.
