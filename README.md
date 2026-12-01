# lalmax-nvr

[![GitHub Release](https://img.shields.io/github/v/release/lalmax-pro/lalmax-nvr?style=flat&label=Release)](https://github.com/lalmax-pro/lalmax-nvr/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/lalmax-pro/lalmax-nvr/build.yml?style=flat&label=CI)](https://github.com/lalmax-pro/lalmax-nvr/actions/workflows/build.yml)
[![Go coverage](https://codecov.io/gh/lalmax-pro/lalmax-nvr/branch/main/graph/badge.svg)](https://app.codecov.io/gh/lalmax-pro/lalmax-nvr)
[![Go](https://img.shields.io/badge/Go-00ADD8?style=flat&logo=go&logoColor=white)](https://go.dev/)
[![Svelte](https://img.shields.io/badge/Svelte-FF3E00?style=flat&logo=svelte&logoColor=white)](https://svelte.dev/)
[![Databases](https://img.shields.io/badge/SQLite%20%7C%20PostgreSQL%20%7C%20MySQL-003B57?style=flat)](docs/en/database-migration.md)
[![Docker](https://img.shields.io/badge/Docker-2496ED?style=flat&logo=docker&logoColor=white)](https://www.docker.com/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow?style=flat)](LICENSE)

A lightweight Network Video Recorder built on the [lal](https://github.com/q191201771/lal) / [lalmax](https://github.com/q191201771/lalmax) media stack. The core service ships as a single binary without CGO; optional transcoding and media tooling can use FFmpeg / GStreamer.

This project was inspired by MiBeeNVR, and has since been developed into a dedicated NVR focused on the `lal` / `lalmax` media stack.

[**Product website**](https://lalmax-pro.github.io/lalmax-nvr/) · [**API docs**](https://lalmax-pro.github.io/lalmax-nvr/docs/) (`/docs/` on a running NVR)

[**中文**](README.zh.md)

## Home Assistant / HACS

**Home Assistant integration is supported.** Publish selected NVR streams as HA camera entities with live video, snapshots and availability, plus detection events and automations, recording browsing/playback, PTZ controls and optional WebRTC. HA connects to the NVR; camera credentials stay in the NVR.

In HACS, search for **lalmax-nvr**, open it and download the latest stable release, then restart Home Assistant (2026.10.2 or newer). HACS installs the HA integration only; run the NVR separately. In the NVR, select streams under **Settings → Home Assistant**, then add **lalmax-nvr** under HA **Settings → Devices & services**. HTTP and RTSP credentials are configured separately. [Setup, playback, events and PTZ guide](docs/en/home-assistant.md) · [中文](docs/zh/home-assistant.md).

If **lalmax-nvr** is not yet visible in your HACS catalog, use **⋮ → Custom repositories** to add `https://github.com/lalmax-pro/lalmax-nvr` with type **Integration** as a fallback, then download it and restart HA.

H.264/H.265 playback depends on client codec support; HEVC WebRTC requires an NVR build after V1.0.2. Use HLS for AAC audio. PTZ depends on the device's supported commands; no automatic transcoding is performed.

## Screenshots

These screenshots show the light-theme interface using demo cameras and recordings.

<table>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/login-light.png"><img src="docs/images/login-light.png" alt="Login" width="100%"></a>
      <br><strong>Login</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/dashboard-light.jpg"><img src="docs/images/dashboard-light.jpg" alt="Monitoring" width="100%"></a>
      <br><strong>Monitoring</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/ai-detection-live.png"><img src="docs/images/ai-detection-live.png" alt="Live AI detection with bounding boxes, people count and object categories" width="100%"></a>
      <br><strong>Live AI detection</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/ai-multimodal-analysis.png"><img src="docs/images/ai-multimodal-analysis.png" alt="Multimodal analysis of a pedestrian frame with the risk level undetermined" width="100%"></a>
      <br><strong>Multimodal analysis</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/stats-light.png"><img src="docs/images/stats-light.png" alt="Statistics" width="100%"></a>
      <br><strong>Statistics</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/devices-light.png"><img src="docs/images/devices-light.png" alt="Device manager" width="100%"></a>
      <br><strong>Device manager</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/live-light.jpg"><img src="docs/images/live-light.jpg" alt="Live preview" width="100%"></a>
      <br><strong>Live preview</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/recordings-light.jpg"><img src="docs/images/recordings-light.jpg" alt="Recordings" width="100%"></a>
      <br><strong>Recordings</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/events-light.png"><img src="docs/images/events-light.png" alt="Events" width="100%"></a>
      <br><strong>Events</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/streams-light.png"><img src="docs/images/streams-light.png" alt="Streams" width="100%"></a>
      <br><strong>Streams</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/users-light.png"><img src="docs/images/users-light.png" alt="Users" width="100%"></a>
      <br><strong>Users</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/settings-light.png"><img src="docs/images/settings-light.png" alt="Settings" width="100%"></a>
      <br><strong>Settings</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/transcoding-capabilities-light.png"><img src="docs/images/transcoding-capabilities-light.png" alt="FFmpeg capability check" width="100%"></a>
      <br><strong>FFmpeg capability check</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/transcoding-light.jpg"><img src="docs/images/transcoding-light.jpg" alt="Transcoded stream preview" width="100%"></a>
      <br><strong>Transcoded stream preview</strong>
    </td>
  </tr>
</table>

## Architecture

lalmax-nvr uses the embedded [lalmax](https://github.com/q191201771/lalmax) media engine by default. Sources ingested into lalmax can share one stream group across live playback and recording.

```mermaid
flowchart LR
  Cam[RTSP / ONVIF / Xiaomi cameras] -->|pull| Group[lalmax group]
  GB[GB28181] -->|RTP push after INVITE| Group
  JT[JT1078] -->|TCP/UDP :1078| Group
  Push[RTMP / SRT / WHIP / RTSP publish] --> Group
  Sources[IPTV / Emby] -->|ingest| Group

  Phone[SIP phone / video door station] -->|REGISTER / INVITE| VoIPSIP[VoIP SIP signaling]
  VoIPSIP <-->|REGISTER / outbound calls| PBX[Upstream SIP PBX]
  Phone <-->|RTP / SRTP| VoIPMedia[VoIP media bridge]
  VoIPMedia -->|publish call stream| Group
  Browser[Web browser] -->|dial / answer / DTMF| API[NVR Web API]
  API --> VoIPSIP
  Browser <-->|WebRTC microphone / audio| Talk[WebRTC talk bridge]
  Talk <-->|duplex audio| VoIPMedia

  Group --> Live[HLS / FLV / WebRTC / fMP4 / RTSP]
  Group -->|AddSubscriber| Rec[Group writer]
  Plan[Recording plan] -->|write switch| Rec
  Rec --> Disk[(Recording files)]
  Rec -->|recording index| DB[(SQLite / PostgreSQL / MySQL)]
  VoIPSIP -->|call history| DB
  Disk --> VOD[File playback / continuous VOD]
  DB --> VOD
```

- **NVR service** manages camera lifecycle, ONVIF discovery, GB28181 and JT808 signaling, recording plans, segment merging, monitoring, and the Web UI.
- **Recording paths** use a group subscriber for eligible H.264/H.265 streams in embedded mode. External lalmax (`media.mode: http`) and adaptive plans use recording tasks. MJPEG, HTTP JPEG, and timelapse use dedicated collectors.
- **Integrations** include SIP VoIP, optional SFU meetings, and Home Assistant access to published cameras, events, and recordings. IPTV browser preview can use the HLS proxy before a channel enters lalmax for publication or recording.

[Detailed architecture and ports](docs/en/architecture.md) · [Recording flow](docs/en/recording-flow.md) · [VoIP](docs/en/voip.md) · [Home Assistant](docs/en/home-assistant.md) · [Database guide](docs/en/database-migration.md)

## Streaming Protocols

| Protocol | Backend | Video | Audio |
|----------|---------|-------|-------|
| **WebCodecs** (WebSocket) | Builtin WS | H.264, H.265 | AAC, G.711 |
| **fMP4** (MSE) | lalmax | H.264, H.265 | AAC |
| **WebRTC** (WHEP) | lalmax | H.264, H.265 | G.711, Opus |
| **HTTP-FLV** | lal (`:18080`) | H.264, H.265 | AAC, G.711, Opus |
| **WS-FLV** | lal (`:18080`) | H.264, H.265 | AAC, G.711, Opus |
| **HLS** (MPEG-TS) | lal (`:18080`) | H.264, H.265 | AAC, Opus |
| **LL-HLS** (fMP4) | lalmax | H.264, H.265 | AAC, Opus |
| **RTSP** | lal (`:15544`) | H.264, H.265 | AAC, G.711, Opus |
| **RTMP** | lal (`:11935`) | H.264, H.265 | AAC, G.711, Opus |

G.711 covers both A-law (PCMA) and µ-law (PCMU). Audio codecs not listed for a protocol are not muxed into that output.

## Core Features

- **Media Engine**: lalmax-powered relay — unified ingest, no duplicate camera pulls
- **Camera Protocols**: RTSP (H.264/H.265/MJPEG), HTTP JPEG, ONVIF discovery & management
- **GB28181**: SIP platform (上级); devices REGISTER then **push PS/RTP** after INVITE; cascade, recording query & playback with timeline, multi-protocol streaming (ws-flv, flv, hls, webrtc, etc.), playback control (pause/resume/speed/seek), batch download, platform event history, voice broadcast/intercom (SIP INVITE, UDP/TCP)
- **SIP VoIP**: Register SIP phones and video door stations, or register the NVR to an upstream PBX and call its extensions from the Web UI. Browser-to-terminal duplex talk uses WebRTC; call status, DTMF, and persistent call history are available separately from GB28181 intercom. See the [VoIP guide](docs/en/voip.md)
- **Recording**: embedded H.264/H.265 subscribes to the lalmax group. A plan (`continuous` / `scheduled` / `event` / `off`) only turns disk writing on or off; the pull or push stays up. `adaptive` and `media.mode: http` still use a record task. Promoting a stream to a device does not start recording. Retention, AAC + G.711 audio. Details: [Recording flow](docs/en/recording-flow.md)
- **Recording Playback**: 24h timeline, hour zoom, single-file player, or **continuous VOD** (HLS fMP4 across a day, seek across gaps)
- **Live View**: WebCodecs, fMP4, WebRTC, HTTP-FLV, WS-FLV, HLS, LL-HLS, copyable **RTSP** (`:15544`) and **RTMP** (`:11935`)
- **RTMP / SRT / WHIP Ingest**: Accept pushed streams from cameras or encoders (WHIP: `http://host:12090/webrtc/whip?streamid={id}`)
- **JT1078 ingest (experimental)**: embedded lalmax accepts JT/T 1078 on TCP/UDP `:1078` as `{sim}_{channel}` (H.264/H.265, AAC/G.711). Optional JT808 signaling covers registration, live play, playback, resource query, FTP upload, PTZ, and talk downlink; once enabled, only granted channels may publish. See [configuration](docs/en/configuration.md)

  > **Experimental feature**: JT1078/JT808 has only been validated with simulated terminals and automated tests. It has not been tested with real vehicle devices; device compatibility and operational stability still require validation.

- **Segment Merge**: Periodic backfill plus **rolling merge** into the current UTC hour file
- **ONVIF**: WS-Discovery / Hello, PTZ, imaging, stream URI, encoding detect, IP self-heal, optional sub-stream
- **Stream Management**: Runtime stream inventory, camera binding, optional **register as device** (does not start recording)
- **Media Inputs**: Configure cameras, live URLs, IPTV, Emby, and encoder push from one place, with a source overview. Stream management also provides a separate uploaded-video (`local_video`) path; Jellyfin, Plex, and general NAS media libraries are not supported yet ([overview](docs/en/media-sources.md) · [IPTV guide](docs/en/iptv.md) · [Emby guide](docs/en/emby.md))
- **DLNA**: Optional UPnP MediaServer — discover the NVR on the LAN and browse live streams and recordings on TVs or other DLNA players; configure `dlna.enabled` and the dedicated HTTP port (default `8200`) in `lalmax-nvr.yaml`
- **Web UI**: Dark/light theme, responsive, i18n (EN/ZH), Chart.js dashboards
- **AI zone intrusion** uses the optional `ai-detector` service to read lalmax RTSP, detect people entering configured zones, and archive the trigger frame in the event center. See the [setup guide](docs/zh/ai-setup-guide.md#独立-ai-区域布控).
- **Home Assistant**: Camera entities for selected streams, detection events and automations, recording playback, PTZ and optional WebRTC; install the HA integration through HACS ([guide](docs/en/home-assistant.md))
- **Smart home and file access**: MQTT recording triggers, WebDAV storage browsing, and [FTP with global-account bcrypt authentication](docs/en/ftp-integration.md)
- **Health Monitoring**: Multi-layer camera health detection, auto-remediation, connection quality metrics (uptime, MTBF)
- **Single-Binary Core**: Embedded SPA and `CGO_ENABLED=0`; optional transcoding, snapshots, and media inspection can use FFmpeg / GStreamer tools
- **Xiaomi Support**: CS2 P2P protocol, cloud auth (community-driven)

<details>
  <summary>Zone intrusion alarm and snapshot</summary>

  ![Zone intrusion alarms in the NVR event list](docs/images/ai-events.png)

  ![Zone intrusion event and its snapshot in the NVR event center](docs/images/ai-intrusion.png)

</details>

<details>
  <summary>AI detection history, bounding boxes and mobile layout</summary>

  ![Latest AI detection frame, per-frame counts and recent history](docs/images/ai-detection-history.png)

  ![Detection preview with bounding boxes, confidence scores and tracking IDs](docs/images/ai-detection-webhook.png)

  <img src="docs/images/ai-detection-mobile.png" alt="AI detection preview and per-frame counts on mobile" width="390">

</details>

The AI screenshots use fixed-camera pedestrian footage by Taurus Media Technik, released under CC0 1.0. [Test footage](https://commons.wikimedia.org/wiki/File:Video_Codec_Test_pedestrian_area_1080p25.y4m.webm)

## Quick Start

### Option 1: Docker

```bash
docker compose up -d
```

Open `http://localhost:9090` and complete the setup wizard in the browser.

See [`docker-compose.yml`](docker-compose.yml) for volume mounts and environment variables.

### Option 2: Build from Source

```bash
git clone https://github.com/lalmax-pro/lalmax-nvr.git
cd lalmax-nvr
./scripts/unix/build.sh
./scripts/unix/start.sh
```

Open `http://localhost:9090`.

Other scripts:

```bash
./scripts/unix/stop.sh        # Stop background process
./scripts/unix/restart.sh     # Restart
./scripts/unix/status.sh      # Show PID and health check
./scripts/unix/logs.sh        # Follow logs
./scripts/unix/run.sh         # Run in foreground
./scripts/unix/test.sh        # Run all Go tests
```

See [`scripts/README.md`](scripts/README.md) for environment variable overrides.

## Configuration

Key config section for the media engine:

```yaml
media:
  mode: embedded    # Use lalmax media engine (recommended); "http" for external lalmax
```

With `media.mode: embedded` (or `http`):
- H.264/H.265 RTSP/ONVIF cameras are pulled through lalmax
- GB28181 devices **push** PS/RTP after SIP INVITE (the NVR is the SIP platform, not an RTSP client)
- HLS/FLV/WebRTC/fMP4 playback is served by lalmax
- Embedded recording subscribes to that same lalmax group. The plan flips the write switch. `http` mode falls back to a record task
- Set `media.lalmax_public_url` to a hostname clients can reach (RTSP URLs otherwise show `127.0.0.1`)
- MJPEG and HTTP/JPEG cameras still pull directly (lalmax limitation)

See [Configuration](docs/en/configuration.md) for full reference.

## Documentation

Full catalog: **[docs/en/README.md](docs/en/README.md)** · **[Technical specification (Chinese)](docs/zh/README.md)** · **[GitHub Wiki](https://github.com/lalmax-pro/lalmax-nvr/wiki)** ([publishing guide](docs/GITHUB_WIKI.md)).

| Document | Description |
|----------|-------------|
| [Architecture](docs/en/architecture.md) | Layers, ingest (pull, GB push, JT1078), VOD, ports, modules |
| [Media and stream specification](docs/zh/media-sources.md) | Source model, stream IDs, ingest and playback contracts (Chinese) |
| [Security](docs/zh/security.md) · [Development](docs/zh/development.md) | Access boundaries, code-change rules, and verification (Chinese) |
| [Live transcoding](docs/zh/transcoding-deployment.md) | Setup, job lifecycle, and derived outputs (Chinese) |
| [Recording plans](docs/en/recording-plans.md) · [Recording flow](docs/en/recording-flow.md) | When a stream is written, and how the group writer subscribes |
| [Getting Started](docs/en/getting-started.md) | Install, first camera |
| [Configuration](docs/en/configuration.md) | YAML reference |
| [API Reference](docs/en/api-reference.md) | REST API |
| [GB28181](docs/en/gb28181-guide.md) | National-standard devices, playback, talk |
| [VoIP](docs/en/voip.md) | SIP endpoints and PBX, Web outbound calls, WebRTC duplex talk, and call history |
| [JT1078 / JT808](docs/en/configuration.md#jt1078-ingest-configuration) | `:1078` media ingest and optional `:808` signaling |
| [ONVIF](docs/en/onvif-guide.md) | Discovery, PTZ |
| [Camera Guide](docs/en/camera-guide.md) | RTSP / HTTP setup |
| [Home Assistant / HACS](docs/en/home-assistant.md) | Installation, stream publication, events, recordings, PTZ and WebRTC |
| [Deployment](docs/en/deployment.md) | Reverse proxy, cross-compile |
| [MQTT](docs/en/mqtt-integration.md) · [WebDAV](docs/en/webdav-integration.md) · [FTP](docs/en/ftp-integration.md) | Integrations |
| [Troubleshooting](docs/en/troubleshooting.md) | Common issues |

## Project Structure

```
cmd/lalmax-nvr/        # Entry point
internal/              # Core packages
  ai/                  # AI inference
  api/                 # REST API handlers + stream proxy
  auth/                # Shared HTTP and media authentication policies
  autodiscover/        # ONVIF WS-Discovery / Hello
  ban/                 # Stream ban management
  camera/              # Camera lifecycle manager
  cleanup/             # Data cleanup tasks
  civilcode/           # GB28181 administrative-division / industry codes
  config/              # YAML config
  dlna/                # UPnP MediaServer (LAN discovery, live streams, recordings)
  docsportal/          # Embedded API docs (`/docs/`)
  emby/                # Emby library browsing and stream ingestion
  event/               # Event bus
  ftp/                 # FTP server
  gb28181/             # GB28181 SIP server (device mgmt, cascade, playback, intercom)
  health/              # Camera health monitoring
  iptv/                # M3U import, HLS proxy, and channel publish
  jt808/               # JT/T 808 signaling (register, live, playback, query, upload, PTZ)
  linkage/             # Alarm-rule actions (record, PTZ preset, webhook)
  media/               # lalmax engine adapter
  merge/               # Periodic + rolling segment merge
  metrics/             # Prometheus metrics
  middleware/          # HTTP middleware
  model/               # Data models
  mqtt/                # MQTT client
  muxer/               # MP4 muxer
  observability/       # OpenTelemetry traces and metrics
  onvif/               # ONVIF client adapter (NVR-side)
  recorder/            # lalmax group writer; record tasks; MJPEG/HTTP-JPEG collectors
  rediscovery/         # Rediscover ONVIF device IPs by serial
  relay/               # Stream relay
  sfubridge/           # Bridges SFU tracks and lal media groups
  sfumeetui/           # Embedded SFU Meet web assets
  storage/             # SQLite / PostgreSQL / MySQL + file manager
  streamhistory/       # Stream history tracking
  transcode/           # Transcoding profiles, jobs, and derived streams
  ui/                  # Embedded SPA static files
  upload/              # File upload handling
  vod/                 # Continuous VOD (HLS fMP4)
  voip/                # SIP VoIP signaling, registration, calls, and WebRTC talk integration
  webdav/              # WebDAV server
  wsstream/            # WebSocket stream manager (WebCodecs)
  xiaomi/              # Xiaomi camera support
onvif/                 # Standalone ONVIF library (SOAP, discovery, PTZ, imaging, events)
third/
  lal/                 # Vendored lal media library
  lalmax/              # Vendored lalmax (lal + extensions)
    jt1078/            # JT/T 1078 TCP/UDP ingest
    sfu/               # WebRTC SFU media and signaling
tools/
  jtsim/               # JT808 terminal simulator that also publishes JT1078
  sfu-meet/            # Local SFU Meet demo server
web/                   # Svelte 5 frontend
site/                  # Product website
custom_components/
  lalmax_nvr/          # Home Assistant integration distributed via HACS
config/                # config.example.yaml (copy to lalmax-nvr.yaml)
scripts/               # Build and management scripts
docker/                # Docker build assets
tests/                 # Integration tests
docs/                  # Technical specs, task guides, and GitHub Wiki sources (EN/ZH)
```

> Playback (HLS, LL-HLS, HTTP-FLV, WS-FLV, WebRTC, fMP4, RTSP, RTMP) and
> RTMP/SRT/WHIP ingest are served by the embedded lalmax engine. JT1078
> media ingest is in `third/lalmax/jt1078`, and JT808 signaling is in
> `internal/jt808`. The browser’s WebCodecs player is in `web/` and receives
> media over the WebSocket transport in `internal/wsstream`.

## Contributing

1. Run `go vet ./...` before submitting
2. Run `python3 scripts/check_docs.py` for documentation changes
3. Add tests for new features
4. Write clear commit messages

## License

[MIT License](LICENSE)
