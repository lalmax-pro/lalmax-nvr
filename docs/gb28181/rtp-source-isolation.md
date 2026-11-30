# GB28181 RTP session isolation

In the 2026-11-30 production incident, the camera ID, dashboard assignment and
WebRTC request pointed to the same GB28181 channel. A different sender reached
the allocated UDP receiver first and acquired publisher ownership before RTP
from the intended endpoint arrived. The dynamic receiver found its stream by
port and did not compare incoming SSRC against the SIP offer.

For platform-initiated live play and playback, allocate the SSRC before opening
the RTP receiver. The receiver and the SIP SDP/Subject use the same value.
The bundled media engine checks it before taking publisher ownership and before
feeding each packet or updating media activity. Incorrect and zero SSRC values
cannot claim a session that has a nonzero expected SSRC. If no matching media
arrives, the existing receiver inactivity timeout applies.

This separates accidental/stale traffic with a different SSRC. SSRC is not
sender authentication; equal SSRCs are not distinguished by this check. A device
that sends a different SSRC than the offer will not play under this policy.
Existing callers without an expected SSRC (for example independent generic RTP
publishers) retain their existing behavior. Deploy both the NVR and bundled
media engine changes together.

The separate missing-preview report had no saved device-list response at the
time of the incident. The integrated lifecycle branch allows the device-page
preview link for an active SIP session or active media. Confirm that behavior
against the production device after rollout; do not infer it from Play HTTP 200.

### External lalmax upgrade order

With `media.mode: http`, upgrade lalmax **before** upgrading NVR. The minimum
compatible lalmax build for GB28181 peers that change the SDP answer's SSRC is
a build containing commit `d8b61d1` (or an equivalent backport that exposes
`POST /api/ctrl/update_rtp_pub_ssrc` with `session_id` and `expected_ssrc`).
For tagged releases, use the lalmax bundled with this NVR release or newer.
The embedded media engine is upgraded together with the NVR binary.

If the peer keeps the offered SSRC, NVR does not call this endpoint. If the
peer negotiates another SSRC and an older server returns 404, NVR reports a
negotiation error and uses its normal dialog/receiver cleanup path. It does
not disable SSRC filtering to work around a mixed-version deployment.
