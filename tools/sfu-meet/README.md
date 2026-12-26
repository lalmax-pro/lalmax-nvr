# SFU Meet local signaling server

This is an early local development endpoint for [issue #93](https://github.com/lalmax-pro/lalmax-nvr/issues/93). From the repository root:

```sh
go run ./tools/sfu-meet
```

Open the printed `127.0.0.1` address in a browser and enter the randomly generated access token from the terminal. Microphone and camera are off by default. Use the preview controls to check video and microphone levels, or join without publishing media. The token lasts until restart and is exchanged via same-origin `POST /session` for an HttpOnly, SameSite=Strict session cookie. All authorized connections join one in-memory `local/demo` room. Never expose this development server to a network or reuse its shared token for production.

The UI supports microphone mute, camera mute, screen sharing, remote audio/video and automatic subscription changes as room tracks appear or disappear, and per-track subscribe/unsubscribe controls for remote audio and video. Use the call toolbar to enable a microphone or camera after joining. Open “设备设置” to select an input or opt into screen audio before sharing. If an input disconnects, select its replacement and explicitly enable it from the toolbar. Open “成员” for remote track subscriptions. Video uses H.264 constrained baseline with packetization mode 1; a compatible browser is required. Screen sharing requires browser permission and user selection. Browser autoplay policies may require the user to enable sound. Screen audio is optional and disabled by default; if selected, the browser and chosen capture source determine whether an audio track is available. Up to four tracks per participant allow microphone, camera, screen video and screen audio simultaneously.

Click the connection indicator to open “网络诊断” during a meeting to sample browser-reported send/receive media payload bitrate, recent receive packet loss and selected ICE-pair RTT. Sampling stops when the panel closes or the meeting ends. Availability and counting vary by browser; these values are not a server capacity measurement.

When signaling closes or the peer connection fails, the page retries up to three times and joins the same room generation with a fresh session. A disconnected peer gets 10 seconds to recover before the page starts reconnecting; recovery during that grace period keeps the current connection. Live microphone and camera tracks retain their mute state; screen sharing must be started again. Leaving cancels pending retries and releases capture. This is a new connection, not server-side session resumption; real network interruption and long-running recovery still need validation.

The demo periodically requests upstream video keyframes to support late subscribers; this is a local-demo fallback, not subscriber RTCP feedback routing. The existing [signaling protocol](../../third/lalmax/sfu/signaling/README.md) describes its control messages and SDP renegotiation. Trickle ICE, active permission revocation and persistent rooms are not implemented. This standalone server does not provide GroupBridge or recording. The [NVR meeting page](../../docs/zh/sfu-nvr.md) uses the same UI with the current tab’s NVR login and additional room and bridge controls.
