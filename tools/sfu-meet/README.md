# SFU Meet local signaling server

This is an early local development endpoint for [issue #93](https://github.com/lalmax-pro/lalmax-nvr/issues/93). From the repository root:

```sh
go run ./tools/sfu-meet
```

Open the printed `127.0.0.1` address in a browser and enter the randomly generated access token from the terminal. Microphone and camera are off by default. Use the preview controls to check video and microphone levels, or join without publishing media. The token lasts until restart and is exchanged via same-origin `POST /session` for an HttpOnly, SameSite=Strict session cookie. All authorized connections join one in-memory `local/demo` room. Never expose this development server to a network or reuse its shared token for production.

The UI supports microphone mute, camera mute, screen sharing, remote audio/video and automatic subscription changes as room tracks appear or disappear, and per-track subscribe/unsubscribe controls for remote audio and video. Use the call toolbar to enable a microphone or camera after joining. Open “设备设置” to select an input or opt into screen audio before sharing. If an input disconnects, select its replacement and explicitly enable it from the toolbar. Open “成员” for remote track subscriptions. Video uses H.264 constrained baseline with packetization mode 1; a compatible browser is required. Screen sharing requires browser permission and user selection. Browser autoplay policies may require the user to enable sound. Screen audio is optional and disabled by default; if selected, the browser and chosen capture source determine whether an audio track is available. Up to four tracks per participant allow microphone, camera, screen video and screen audio simultaneously.

Choose “宫格” for the default grid or “主画面” to enlarge one tile. Pin a participant or screen with the pin button and click it again to unpin. Unless you have pinned a tile, a screen share takes the main spot until sharing ends. Choose the grid during a share to keep that share in the grid. These controls affect your own stream selection and quality. When the browser reports microphone levels, a “发言中” badge marks speakers without moving their tiles.

Meet requests audio first and automatically receives up to eight videos within its share of the room subscription limit. The main tile and manual selections take priority and can exceed this local budget. Scrolling pauses offscreen cameras after a short delay. A hidden tab releases automatic video subscriptions. Use “成员” to explicitly subscribe to a paused video, keep it playing in the background, or retry a track after the room reaches its limit. Manual opt-outs take precedence over the layout.

During a call, press `M` for the microphone, `V` for the camera, `P` for the participant panel or `F` for fullscreen. Press `Esc` to close the panel or exit fullscreen. If the browser blocks fullscreen, the page hides the toolbar after a few seconds. Tap the screen or move the pointer to bring it back.

Click the connection indicator to open “网络诊断” during a meeting to sample browser-reported send/receive media payload bitrate, recent receive packet loss and selected ICE-pair RTT. Sampling stops when the panel closes or the meeting ends. Availability and counting vary by browser; these values are not a server capacity measurement.

When signaling closes or the peer connection fails, the page retries up to three times and joins the same room generation with a fresh session. A disconnected peer gets 10 seconds to recover before the page starts reconnecting; recovery during that grace period keeps the current connection. Live microphone and camera tracks retain their mute state; screen sharing must be started again. Leaving cancels pending retries and releases capture. This is a new connection, not server-side session resumption; real network interruption and long-running recovery still need validation.

The demo periodically requests upstream video keyframes to support late subscribers; this is a local-demo fallback, not subscriber RTCP feedback routing. The existing [signaling protocol](../../third/lalmax/sfu/signaling/README.md) describes its control messages and SDP renegotiation. Trickle ICE, active permission revocation and persistent rooms are not implemented. This standalone server does not provide GroupBridge or recording. The [NVR meeting page](../../docs/zh/sfu-nvr.md) uses the same UI with the current tab’s NVR login and additional room and bridge controls.

### Browser regression checks

Run from the repository root with the project Node version, FFmpeg (libx264) and Playwright. The optional browser suite serves the embedded page and synthetic media on a temporary loopback port. All NVR responses and the browser login are fixtures. No local NVR configuration, camera or microphone is used.

```sh
deps=$(mktemp -d)
npm install --prefix "$deps" playwright@1.61.1
"$deps/node_modules/.bin/playwright" install webkit
NODE_PATH="$deps/node_modules" node tools/sfu-meet/web/browser.cjs chrome
NODE_PATH="$deps/node_modules" node tools/sfu-meet/web/browser.cjs webkit
```

The Chrome command uses an installed Chrome channel. Both runs check the home page, preflight, lazy recording access, advancing to the second segment, cleanup and direct invitation entry at desktop, portrait and landscape sizes. For signaling, device and reconnect simulations, run `node --test tools/sfu-meet/web/app.test.cjs`.

The network panel can export a local JSON report during a call. It includes relative timings, subscription and recovery counters, the latest sampled network metrics and recording interruptions. Missing samples are null. No raw RTC statistics, server address, device names, room or participant identifiers are exported.
