---
name: lalmax-nvr-webrtc
description: Diagnose lalmax-nvr WebRTC playback from WHEP offer through ICE, first video frame and session teardown. 适用于网页直播黑屏、只有声音、首帧超时、反复重连或切流后旧会话残留。
---

# Trace one WHEP viewer

Identify the caller, requested camera or stream, resolved stream, app, quality
and connection attempt. Compare a failing attempt with one working path using
the same publisher. Keep credentials, raw SDP and session URLs out of reports.

## Locate the first failure

1. **Offer rejected.** The [dashboard player](../../../web/src/components/WebRTCPlayer.svelte) can override its default camera URL. Check the actual POST and `Content-Type: application/sdp`. The [NVR proxy](../../../internal/api/handlers_webrtc.go) resolves quality and checks stream and camera routes differently. A stream-route 404 can occur before lalmax ever sees the offer. Direct `/webrtc/whep` uses the [lalmax RTC router](../../../third/lalmax/server/router_rtc.go). WHIP controls publishing.
2. **No SDP answer.** Inspect `waitStreamReady` and `whepMediaReadyForStream` in [rtc/server.go](../../../third/lalmax/rtc/server.go). Distinguish a missing group from a publisher still waiting for codec headers. Only the former triggers the missing-stream hook. For a missing GB28181 INVITE follow [GB live play](../lalmax-nvr-gb-live/SKILL.md).
3. **Answer received, ICE stalled.** Compare advertised candidates, selected candidate pair and reachable RTC mux ports from the viewer's network. The HTTP proxy can succeed while the media path is unreachable. For HA low-latency playback, check its [provider and TURN handling](../lalmax-nvr-home-assistant/SKILL.md).
4. **Connected, no picture.** Check [video expectations](../../../web/src/lib/whep-readiness.ts), answer direction and port, then inbound RTP bytes, decoded frames and the first rendered frame. Audio-only VoIP can legitimately have no video. For codec switches or slow viewers inspect [whepsession.go](../../../third/lalmax/rtc/whepsession.go). A negotiated track cannot switch codecs in place.
5. **Leaks on retry or switch.** Pair each successful POST with its returned `Location`. Resolve relative values against the response URL. Verify a late response releases its own session, leaving the new peer intact. HA and [SFU bridges](../../../internal/api/handlers_sfu_whep.go) use separate session handlers.

## Focused checks

```sh
go test ./internal/api -run 'Test(WHEP|SFU.*WHEP|HomeAssistantWHEP)'
go test ./internal/media -run 'Test(InProcessPlayTransport|LalmaxHTTPBuildPlayURL_WebRTC)'
(cd third/lalmax && go test ./rtc -run 'TestWHEP(MediaReady|GB28181|CodecSwitch|Queue|Delete|CachedReplay)')
npm --prefix web test -- whep-readiness.test.ts playback-urls.test.ts
```

For a live reproduction, report the last successful stage and what was
observed in the viewer. Separate simulated negotiation from verified playback.
