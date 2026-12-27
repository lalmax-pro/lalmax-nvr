---
name: lalmax-nvr-sfu
description: Diagnose integrated SFU meeting admission, guest invitations, WebSocket signaling, visible track subscriptions and NVR bridges. 适用于会议入会失败、邀请审批、同名房间重建、共享屏幕残留、订阅无声无画面或桥接播放失败。
---

# Trace one SFU participant and publication

Start with the [embedded meeting page](../../../internal/sfumeetui/web/app.js)
at `/sfu-meet/`. Record room ID and generation, participant, publication IDs
and bridge state. Redact invitation links, query strings, tickets and playback credentials.

## Follow the first failed operation

- **Cannot join.** Check `sfu.enabled`, the embedded engine, same-tab NVR login and [room generation](../../../cmd/lalmax-nvr/sfu_rooms.go). Super admins request `/api/sfu/ticket`. For guests follow [application and approval](../../../internal/api/handlers_sfu_invites.go) to `/api/sfu/admission/ticket`. [Invitations and grants](../../../internal/sfuinvite/store.go) have separate lifetimes. Verify the current grant and [sharing permission](../../../internal/sfuinvite/moderation.go) on the affected device.
- **WebSocket rejected.** Compare Origin and Host including the port at [runtime admission](../../../cmd/lalmax-nvr/sfu_runtime.go). Send only the ticket in the `/api/sfu/ws` query. [Tickets](../../../cmd/lalmax-nvr/sfu_tickets.go) expire in 30 seconds and are consumed once. Reconnect with a fresh ticket.
- **Joined but missing media.** Match the publication ID in the room snapshot to `desiredSubscriptions` in the page. Check RTP readiness, disabled tracks, tab and tile visibility, manual selection and the participant's video budget after audio. For a requested track, inspect [signaling](../../../third/lalmax/sfu/signaling/), negotiation and ICE. If sharing ends mid-publish, confirm the late publication is removed without leaving the room.
- **Bridge creation timed out.** Query `GET /api/sfu/bridge-requests` with the original `Idempotency-Key` and principal. A 202 means pending. A 404 can precede a late request. Reconcile with the [owner's list](../../../internal/api/handlers_sfu_bridge.go) before retrying. Check [room routing](../../../cmd/lalmax-nvr/sfu_bridge_router.go) and [bridge lifecycle](../../../internal/sfubridge/AGENTS.md).
- **Bridge visible but no playback.** Check negotiated codecs and publisher readiness, then the [authorized WHEP handler](../../../internal/api/handlers_sfu_whep.go). Test stop and room close with another room still active. See [meeting behavior](../../../docs/zh/sfu-nvr.md).

## Focused checks

```sh
go test ./internal/api -run 'TestSFU'
go test ./cmd/lalmax-nvr -run 'Test(SFUTickets|NVRSFURoom|NVRSFUGuest|NVRSFULiveModeration|NVRSFUDeviceCommand|NVRSFUOrigin|NVRSFUBridgeRouter|BridgeIdempotency|BridgeRequestLookup)'
go test ./internal/sfuinvite ./internal/sfubridge
go -C third/lalmax test ./sfu/access ./sfu/signaling
node --test tools/sfu-meet/web/app.test.cjs
```
