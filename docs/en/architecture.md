# lalmax-nvr Architecture

The default deployment runs the NVR and its lal / lalmax media engine in one process. **Live playback and recording have separate lifetimes.** A camera can be registered without publishing media. A stream can be live without a recording plan.

## Layers

[![Embedded ingest, recording control and playback](../images/architecture.en.svg)](https://lalmax-pro.github.io/lalmax-nvr/architecture.en.html)

[Interactive diagram](https://lalmax-pro.github.io/lalmax-nvr/architecture.en.html) · [Project structure](project-structure.md) · [Configuration](configuration.md) · [Deployment](deployment.md)

| Responsibility | Owner | What to check |
|---|---|---|
| Devices and bindings | NVR API and camera manager | The current `camera_id` to `stream_id` binding |
| Delivery | Media engine and stream groups | Publisher, latest frames, codecs and `play_urls` |
| Recording policy | Planner, scheduler and recording decision | Stream state, active plan and event window |
| Storage | Recorder and storage manager | Finalized files and their index entries |
| Playback | Recording API and VOD | Time range, selected files and player support |

With `media.mode: http`, the NVR controls an external lalmax through `media.lalmax_http_addr`. It cannot subscribe to an in-process group there. External recording uses a record task and requires a reachable, supported media route. Set `media.lalmax_public_url` to the base URL reachable by players. Embedded-only integrations need separate verification before switching modes.

A managed device typically publishes to `live/{stream_id}`. A pushed stream can have a recording plan without a camera. A stored record has its own ID and source identity. Do not derive its file path from the current device name or binding.

## Ingest paths: pull vs push

How a stream enters the group differs by protocol. GB28181 is not RTSP pull.

| Source | Signaling | Media direction | Details |
|--------|-----------|-----------------|---------|
| RTSP | none (URL) | NVR **pulls** RTSP | [Camera Guide](camera-guide.md) |
| ONVIF | SOAP: discovery / `GetStreamUri` | resolve RTSP, then **pull** | [ONVIF Guide](onvif-guide.md) |
| GB28181 | SIP: device REGISTER, platform INVITE | device **pushes** PS/RTP to `media_ip` | [GB28181 Guide](gb28181-guide.md) |
| SIP VoIP | SIP: terminal registration and inbound call; NVR can also call through a PBX | terminal sends RTP/SRTP, bridged by NVR into a live stream; Web talk uses WebRTC | [VoIP guide](voip.md) |
| RTMP / SRT / WHIP | encoder connects in | encoder **publishes** | `rtmp` / `srt` / `whip` in config |
| JT1078 | optional JT808: after register/auth, 0x9101 live or 0x9201 playback | terminal **publishes** TCP/UDP frames to `:1078`. With signaling enabled, ungranted channels are rejected | [configuration](configuration.md) |
| Xiaomi CS2 | cloud auth + P2P | NVR fetches frames, injects lalmax | [Xiaomi](xiaomi-setup.md) |
| IPTV / Emby | Catalog or library APIs | IPTV preview can use a proxy. Publication sends media into a stream group. | [IPTV](iptv.md) · [Emby](emby.md) |

## Live ingest and fan-out

The publisher feeds a group keyed by application and stream name. Live sessions can reuse a complete cached GOP. A truncated snapshot requires a fresh keyframe. Each viewer still has its own connection and packet delivery.

- Use `GET /api/streams/{stream_id}` to inspect the actual publisher and returned `play_urls`. The source codec and the player’s decoder both matter.
- Browsers can use the NVR’s HTTP proxies. WebRTC media also needs a reachable ICE candidate. External players such as VLC can use a returned RTSP URL.
- [VoIP](voip.md) uses SIP signaling and a separate RTP/SRTP bridge. [GB28181](gb28181-guide.md) and [JT808](jtt-interoperability.md) have their own signaling paths.
- MJPEG, HTTP JPEG and timelapse use dedicated collectors. An IPTV browser preview can stay outside the media engine until publication.

## Recording and continuous VOD

1. The embedded group writer can subscribe to a supported H.264/H.265 source before writing begins. The scheduler checks the [plan](recording-plans.md) and eligible event windows. Pausing writes keeps the live subscription available.
2. The recorder starts video segments at a keyframe. On completion it closes the muxer, publishes the file, then indexes it. The storage manager records a commit intent so an interrupted publication can be reconciled. See [recording lifecycle](../recording-lifecycle.md).
3. Optional rolling and periodic merge process closed segments. Retention and storage cleanup operate on the resulting files and index entries.
4. VOD locates overlapping files by time and serves an HLS fMP4 playlist. Gaps and file boundaries can require discontinuities. MJPEG uses single-file playback.

Adaptive plans and external media engines use other recording paths. See [Recording flow](recording-flow.md) for exact routing and [Troubleshooting](troubleshooting.md) for an empty timeline.

## In-process modules

The [entry point](../../cmd/lalmax-nvr/main.go) wires services and owns teardown. HTTP handlers and incoming media events call use cases. The [application packages](../../internal/application/) define camera operations, GB playback and recording decisions. [Adapters](../../internal/adapter/) connect those operations to the running camera manager, signaling stack, media engine and database. The recorder owns actual subscriptions and writes. The [dependency test](../../internal/application/architecture_test.go) guards the application boundary.

The [code map](project-structure.md) lists packages by responsibility, including the standalone website, the embedded management UI and the two local Go media modules.

## Default ports

| Port | Use |
|------|-----|
| **9090** | Web UI and NVR API |
| **12090** | lalmax HTTP (LL-HLS, WHIP/WHEP, fMP4, HTTP-FLV proxy) |
| **4888** | WebRTC ICE mux (WHIP/WHEP) |
| **15544** | lal RTSP playback |
| **18080** | lal HTTP (HLS-TS, HTTP-FLV, WS-FLV) |
| **11935** | RTMP ingest (when enabled) |
| **19000** | SRT ingest (when enabled) |
| **1078/tcp, 1078/udp** | JT1078 single-port ingest (enabled by default in embedded mode) |
| **808/tcp** | JT808 signaling (when configured) |
| **2121** | FTP |
| **5060** | GB28181 SIP |
| **5070/udp** | VoIP SIP (default listener; enable VoIP and map it for deployment) |
| **41000–42000/udp** | VoIP RTP/SRTP media range (default, configurable) |
| **8200** | DLNA HTTP (when enabled; discovery also needs UDP 1900 multicast; see [DLNA](dlna.md)) |

```mermaid
flowchart TB
  subgraph nvrPort [NVR]
    P9090[":9090 Web / API / WebDAV"]
    P808[":808 JT808 signaling"]
    P2121[":2121 FTP"]
    P5060[":5060 GB28181 SIP"]
    P5070[":5070 VoIP SIP (when enabled)"]
    PVoIPRTP["UDP 41000–42000 VoIP RTP / SRTP"]
  end
  subgraph lalPort [lalmax / lal]
    P12090[":12090 WHIP / WHEP / LL-HLS / fMP4"]
    P4888[":4888 ICE mux"]
    P18080[":18080 HLS-TS / HTTP-FLV"]
    P15544[":15544 RTSP"]
    P11935[":11935 RTMP"]
    P19000[":19000 SRT"]
    P1078[":1078 JT1078"]
  end
```

Publish only the ports needed for enabled features. For ONVIF multicast discovery, use `network_mode: host` or a multicast-capable network.

## On-disk layout

```
{storage.root_dir}/
  lalmax-nvr.db             # SQLite: cameras, recording index, events
  {encoded-source-id}/      # MP4 segments and merged files, directly under the root
  config/                   # generated lalmax config, etc.
```

The web UI is compiled into the binary (`internal/ui`). Core runtime uses `CGO_ENABLED=0`; optional transcoding, snapshots, and media inspection may require external FFmpeg/GStreamer tools.
