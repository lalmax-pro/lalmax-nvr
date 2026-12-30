# Local patches

Upstream: git@github.com:q191201771/lalmax.git
Pinned commit: ffdfe24e1a84d1b97e4ed50a527833e4f7efb283

This file records local changes made to `third/lalmax` for lalmax-nvr.

## Current patches

### fnOS IPv4 listeners

Use the shared lal listen networks for the embedded HTTP server and both ICE muxes. A wildcard address alone does not prevent IPv6 listeners. Run `go test -tags fnos_ipv4 ./rtc ./server` and repeat without the tag. The packaged socket checks live in `packaging/fnos/smoke.sh` at the repository root.

### Optional audio conversion

- HTTP-fMP4 and fMP4 HLS adapt G.711 through the local lal AAC bridge. Keep a common clock for both tracks and preserve AAC sample counts across fragments.
- WHEP negotiates Opus for AAC when offered by the viewer. Readers reuse the same encoded Opus packets for the lifetime of a publisher. Native G.711 and Opus retain their own packetizers.
- HTTP-fMP4 and WHEP subscribe atomically with a GOP snapshot. Announce the first audio frame under the group lock before the viewer starts replay. Keep replay and live delivery ordered, with bounded per-viewer queues. Forward shared audio statistics for both single-group and list queries. Truncated GOPs must wait for a fresh keyframe.
- `go test ./fmp4/... ./rtc` with loopback UDP available. The root module also tests muxed files with FFmpeg in `internal/muxer`.

### gb28181-h26x-whep-frame-marker

- GB28181 PS demux still delivers one NAL at a time. It now carries the
  already-buffered access unit's boundary through the in-process remux so
  WHEP sets the RTP marker only on its last transmitted NAL's last packet.
- No video payload, RTP timestamp, PS/RTSP packetization, or buffering change.
  H.264/H.265 publishers without the in-process hint keep their existing behavior.
- The hint uses the PS demuxer's existing PTS grouping; it does not detect
  picture boundaries independently when a source omits or reuses PTS.
- Live smoke on `0650d05`: H.264/H.265 had one trailing marker per complete
  timestamp group (722/723 respectively), LAN RTSP decoded both, and the
  operator confirmed both browser streams played normally.
- Test: `go test ./rtc -run TestGB28181VideoMarkerFollowsAccessUnit`.

### sfu-room-foundation

- Reason: Start the standalone SFU room model for issue #93.
- Files: `sfu/`.
- Scope: Room state, RTP routing foundations and opt-in control-only WebSocket signaling; full conference signaling is not implemented.
- Dependencies: `github.com/gorilla/websocket` for the optional control handler.
- `sfu/webrtcbridge/header_copy.go`: isolate RTP headers between Pion's NACK cache and TWCC mutation. Registration order matters: add this interceptor after TWCC and before the default NACK responder, so concurrent retransmissions cannot mutate one cached header and each gets a new transport sequence.
- `sfu/bridge/av_queue.go`: interleave audio and video using separate progress watermarks; retain a bounded queue and a 500 ms wait for a stalled track before draining. This reduces frame loss when track clocks have an offset, but frames later than the bound may still be dropped.
- Test: `go test -race ./sfu/...`.

### embed-lifecycle

- Reason: lalmax-nvr embeds lalmax as an in-process media engine and needs explicit start, readiness and shutdown hooks.
- Files:
  - `server/server.go`
  - `srt/server.go`
  - `rtc/server.go`
  - `gb28181/rtppub/manager.go`
  - `server/zlm_compat_ffmpeg.go`
- Upstreamable: Yes, as a generic embedded lifecycle API.
- Test: `go test ./server ./srt ./rtc ./gb28181/rtppub`

### udp-ts-customize-pub

- Reason: Pull UDP (unicast/multicast) MPEG-TS into lalmax via CustomizePub. Demux uses go-astits so PAT/PMT program_number can be selected (URL `?program=` or JSON `program_id`); gomedia OnFrame has no program id. AAC still uses gomedia go-codec like SRT.
- Files:
  - `udpts/`
  - `server/server.go`
  - `server/router_ctrl.go`
  - `server/router_zlm_compat.go`
- Upstreamable: Yes.
- Test: `go test ./udpts ./server`

### voip-media

- Reason: NVR SIP inbound calls need RTP/SRTP receive, SDP negotiation and publish sessions without signaling dependencies inside lalmax.
- Files: `voip/`.
- Supported codecs: Opus, AAC, PCMA/PCMU, H264/H265; AV1 is excluded because lal does not support it.
- Test: `go test -race -count=1 ./voip/...`

### pion-dependencies

- Reason: Keep the standalone lalmax module and the NVR module on the same Pion versions for WebRTC and VoIP media.
- Files: `go.mod`, `go.sum`, `rtc/peerConnection_test.go`.
- Versions: WebRTC v4.2.23, ICE v4.4.7, DTLS v3.1.10, SRTP v3.1.3, RTP v1.10.5; related Pion dependencies are updated together.
- Test: `go test -race -count=1 ./rtc ./voip/...`; the RTC test receives real RTP over DTLS/SRTP and verifies that the shared ICE UDP port can be reused after a call closes.

## Patch template

### patch-name

- Reason:
- Files:
- Upstreamable:
- Test:

### embedded-config-and-hook-snapshots

Detach global/server configuration snapshots and synchronize dynamic hook configuration/client replacement with dispatch. Files: `config/`, `server/`. Test: `go test -race -count=1 ./config ./server`.

### voip-media-renegotiation

- Reason: Preserve verified DTLS-SRTP keys/replay counters across track changes; suppress held media and defer held-track timeouts.
- Files: `voip/pub_session.go`, `voip/media/`, `voip/sdp/`.
- Test: `go test -race -count=1 ./voip/...`; real Linphone audio-to-video upgrade and FFmpeg decode.

### voip-web-duplex-audio

- Reason: Bridge browser WebRTC microphone and terminal RTP/SRTP in both directions with the selected audio codec, shared RTC ICE configuration and independent sender SSRC/sequence numbers.
- Files: `rtc/talksession.go`, `server/server.go`, `voip/pub_session.go`, `voip/media/`, `voip/sdp/talk.go`.
- Supported codecs: Opus, PCMA, PCMU; terminal media supports RTP, SDES-SRTP and active/passive DTLS-SRTP.
- Test: `go test -race -count=1 ./rtc ./server ./voip/...`; NVR `TestOutboundSecureMediaAndCodecs` covers both audio directions for all codec/security combinations.

### recording-private-audio-and-ps-discontinuities

- Embedded recorders can subscribe to explicitly configured PS audio type
  0x96 or reassembled JT1078 audio PT 8. No private FLV codec mapping.
- GB RTP sequence gaps discard buffered PS/PES and video fragments. Resume
  at a new pack and require parameter sets plus AVC IDR or HEVC IRAP before
  releasing video. Sources never repeating parameter sets may need a new
  session after loss. This does not detect intact but invalid coded pictures.
- Run the parent repository's scripts/unix/verify-recording-v4.sh, including
  the nested module tests, after updating the vendored server.
