# Local patches

Upstream: git@github.com:q191201771/lal.git
Pinned commit: 8e5eb173ec80f806ed37cd9d02177a1e1e567206

This file records local changes made to `third/lal` for lalmax-nvr.

## Current patches

### fnOS IPv4 listeners

In the fnOS build, the native lal HTTP manager binds only to IPv4 loopback. This keeps FLV, WebSocket and shared HTTP media handlers behind the NVR proxy for network clients. The bind override preserves each port and also covers saved configurations and per-protocol overrides. Local processes remain trusted. See `pkg/base/listen_fnos_test.go`.

The HTTP manager and RTSP server share the listen networks in `pkg/base/listen_*.go`. The fnOS package selects IPv4 even with pre-existing wildcard addresses. Other builds retain Go’s default family selection. Test with `go test -tags fnos_ipv4 ./pkg/base ./pkg/rtsp` and repeat without the tag.

### Video-only RTSP startup

- SDP without an audio media line leaves its payload type at zero, which also identifies PCMU. Check for the media line before accepting the audio codec in `pkg/sdp/parse_logic.go`.
- An unnecessary audio/video queue delayed a 12 fps video-only stream by up to 128 frames. Confirm that real static and explicit PCMU audio remain available with `go test ./pkg/sdp ./pkg/rtsp ./pkg/rtprtcp ./pkg/remux` in this module.

### RTSP H.264 access units

- A two-slice RTSP stream reproduced one-frame recordings. When an IDR continuation slice (`first_mb_in_slice > 0`) arrived as a separate sample, the recorder rejected it as an invalid random access unit and closed the segment. Reassemble the picture while the original RTP timestamp, sequence and marker are still available.
- RTSP ingest groups H.264 slices by RTP timestamp and marker before remuxing. This keeps one picture in one AVCC sample even with mixed single NAL, STAP-A and FU-A packets. The generic unpacker keeps its per-NAL callback.
- Files include `pkg/rtprtcp/avc_access_unit.go`, `pkg/rtprtcp/rtp_unpacker_avc_hevc.go` and `pkg/rtsp/base_in_session.go`.
- Run `go test ./pkg/rtprtcp ./pkg/rtsp ./pkg/remux` from this module. When updating lal, also record a two-slice H.264 RTSP source and decode a complete MP4 segment to check for premature splits.

### Audio conversion and clocks

- `pkg/audiopipe` uses go-audiokit v0.2.0 for G.711 to AAC-LC and AAC to Opus. It owns resampling, priming, timestamp unwrapping, gap handling and sample clocks. The default policy is disabled.
- Attach a shared audio frame before TS and hook dispatch. RtmpMsg.Clone preserves the frame reference so readers can replay immutable encoded packets. End the publisher before disposing remuxers to drain delayed AAC once.
- `pkg/remux` adapts raw packets to FLV framing and keeps MPEG-TS audio and video on a shared epoch. Drain cached converted audio preceding an IDR before opening the next segment. Refresh the PMT when AAC appears or conversion is disabled.
- RTSP publishers drain the interleaving queue before removal so the last audio or video packets reach recording and live outputs.
- Cold readers encode pending input in source order from the earliest announced GOP. Weak references allow older snapshots to remain readable across ring wrap without retaining discarded GOPs. Export a per-source snapshot of encoder and reader counts through group statistics.
- Run `LAL_AUDIO_SOAK=2h go test -count=1 -run TestAudioClockSoak -v ./pkg/audiopipe` for an accelerated two-hour media timeline, including timestamp wrap.
- Run `go test ./pkg/audiopipe ./pkg/remux ./pkg/rtsp`. Recheck AAC encoder delay when upgrading AudioKit.

### customize-publisher-statistics

- Reason: Audio-only VoIP/custom publishers were reported as inactive because their session statistics had no ID or protocol. Use the same session ID for statistics and publisher control.
- Files: `pkg/base/basic_session_stat.go`, `pkg/base/basic_session_stat_test.go`, `pkg/logic/customize_pubsession.go`, `pkg/logic/customize_pubsession_test.go`.
- Upstreamable: Yes.
- Test: `go test ./pkg/base ./pkg/logic`; NVR's audio-only custom publisher stream-list regression also covers the statistics API mapping.

## Patch template

### patch-name

- Reason:
- Files:
- Upstreamable:
- Test:

### embedded-concurrent-lifecycle

Serialize global/prefixed logger initialization with writes and synchronize HTTP listener admission/close. Keep runtime log changes while preventing races during media restarts. Files: `pkg/base/logger.go`, `pkg/base/http_server.go` and regression tests. Test: `go test -race -count=1 ./pkg/base ./pkg/logic`.

### customize-publisher-track-reset

- Reason: Refresh SDP/remux tracks and GOP caches when a VoIP call changes codecs or adds/removes video while retaining its stream name.
- Files: `pkg/logic/customize_pubsession.go`, `pkg/logic/group__in.go`.
- Test: `go test -race -count=1 ./pkg/logic ./pkg/base`; NVR media replacement regression and Linphone video upgrade.

### rtmp-listener-lifecycle

- Reason: Serialize RTMP/RTMPS listener creation and disposal so a shutdown racing startup cannot race on the listener or leave a new listener open after shutdown.
- Files: `pkg/rtmp/server.go`, `pkg/rtmp/server_lifecycle_test.go`.
- Upstreamable: Yes.
- Test: `go test -race ./pkg/rtmp -run '^TestServerListenDisposeRace$' -count=3`.
