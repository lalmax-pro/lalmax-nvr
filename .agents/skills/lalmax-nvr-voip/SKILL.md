---
name: lalmax-nvr-voip
description: Diagnose NVR VoIP SIP registration, inbound calls, PBX dialing, browser talk, DTMF and renegotiation. 适用于 SIP 门禁呼入、人工接听、外呼分机、单向声音、对讲掉线或挂断异常。
---

# Follow one VoIP call

Start with the [VoIP page](../../../web/src/routes/VoIP.svelte). Record direction,
transport, call state and a redacted call ID. For a GB28181 camera INVITE
use the [GB live workflow](../lalmax-nvr-gb-live/SKILL.md).

## Follow the first failed transition

1. **Service or registration.** Check [runtime restart](../../../cmd/lalmax-nvr/voip.go), embedded media and transport listeners. Distinguish a [local registration](../../../internal/voip/registrar.go) from [upstream PBX registration](../../../internal/voip/upstream_registration.go). Applying changed settings can end active calls.
2. **Ringing or dialing.** On [inbound INVITE](../../../internal/voip/server.go), check manual answer, timeout, SDP negotiation and ACK. On [outbound calls](../../../internal/voip/outbound.go), check destination selection, provisional and final responses and the negotiated RTP peer. Correlate with [API call history](../../../internal/api/handlers_voip.go).
3. **Connected but silent.** Compare audio negotiation on the SIP leg with microphone access, WebRTC offer/answer and remote audio in [voipTalk.ts](../../../web/src/lib/voipTalk.ts). An inbound browser claims a talk token on an established audio call. Outbound dial returns the token. Check attachment and keepalive for the same call ID. Never log the token or raw SDP.
4. **Unexpected disconnect.** [Inbound detach](../../../internal/voip/inbound_talk.go) releases the browser and keeps the SIP call. Browser teardown with notification hangs up an outbound call. For loss after hold or resume check [session replacement](../../../internal/voip/renegotiation.go) and whether the browser needs to reattach. For keypad failures check RFC 4733 negotiation.

## Local checks

```sh
go test ./internal/voip -run 'Test(ManualIncoming|InboundWebRTC|OutboundWebRTC|Renegotiation|RejectedRenegotiation|UpstreamPBXDigest|LostInvite|CancelAfterFinal|DialogIdentity|InboundCallTermination|OutboundCallFinish)'
go test ./internal/api -run 'Test(VoIP|InboundVoIP)'
go test ./cmd/lalmax-nvr -run 'Test(VoIP|RestartVoIP)'
npm --prefix web test -- VoIP
```
