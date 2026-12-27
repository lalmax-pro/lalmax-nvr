---
name: lalmax-nvr-home-assistant
description: Trace the lalmax-nvr Home Assistant custom integration across NVR publication, Python entities, SSE events, media, actions and HACS packaging. 适用于 HA 实体不可用、事件丢失、低延迟播放、云台与录像控制、集成安装包问题。
---

# Follow one published stream

Start with the NVR instance ID, HA config entry, stream ID and selected
variant. The [catalog](../../../internal/api/handlers_home_assistant.go) can
contain playback credentials. Compare sanitized fields only.

## Match the symptom

- **Missing or unavailable camera.** Compare the integration switch and publication in NVR settings with the catalog, then [coordinator refresh](../../../custom_components/lalmax_nvr/coordinator.py) and [entity discovery](../../../custom_components/lalmax_nvr/camera.py). Camera identity uses the instance and stream IDs. Keep it stable through renames, disconnects and republishing. Check that revocation stops old media workers.
- **No picture.** Check the RTSP address from HA's network and the selected variant. For low latency, [the WebRTC provider](../../../custom_components/lalmax_nvr/webrtc.py) also checks the entry option, active stream, matching source and `webrtc_supported`. With TURN and an incomplete offer lacking a relay, it briefly waits for the first valid UDP relay candidate and submits one offer. Check [HA WHEP sessions](../../../internal/api/handlers_home_assistant_webrtc.go) separately from dashboard playback.
- **Missing or repeated automation.** Compare [SSE scope and replay](../../../internal/api/handlers_home_assistant_events.go) with the coordinator's instance-specific checkpoint and deduplication by event ID and stream. Replayed events fire `lalmax_nvr_event_replayed` separately from live `lalmax_nvr_event`. For clips, follow [event media](../../../custom_components/lalmax_nvr/event_media.py) and [media source](../../../custom_components/lalmax_nvr/media_source.py).
- **Actions denied or ineffective.** Check [route permissions](../../../internal/api/handler.go) and current publication. A per-stream PTZ grant can allow a regular user to move that camera. Talk and recording control require operate permission. [Recording commands](../../../internal/api/handlers_home_assistant_recording_control.go) distinguish manual demand from enabling an existing plan. Stopping manual demand can leave a plan active.

## Verify both sides

Use Python 3.14 with [the integration test dependencies](../../../tests/home_assistant/requirements.txt)
in an isolated environment, as in [CI](../../../.github/workflows/home-assistant.yml).

```sh
go test ./internal/api -run 'Test(HomeAssistant|HAPreload|DerivedWHEP)'
ruff check custom_components/lalmax_nvr tests/home_assistant
python -m pytest -q tests/home_assistant
npm --prefix web test -- HomeAssistantSettings.test.ts
```

The Python suite includes ZIP layout checks. For a requested HACS artifact,
use [the packager](../../../scripts/package_home_assistant.py) and verify
`manifest.json` at the ZIP root. The separate `live_*.py` tools can exercise
real devices. Choose them only for the intended test environment and action.
