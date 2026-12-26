# lalmax-nvr

[![GitHub Release](https://img.shields.io/github/v/release/lalmax-pro/lalmax-nvr?style=flat&label=Release)](https://github.com/lalmax-pro/lalmax-nvr/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/lalmax-pro/lalmax-nvr/build.yml?style=flat&label=CI)](https://github.com/lalmax-pro/lalmax-nvr/actions/workflows/build.yml)
[![Go coverage](https://codecov.io/gh/lalmax-pro/lalmax-nvr/branch/main/graph/badge.svg)](https://app.codecov.io/gh/lalmax-pro/lalmax-nvr)
[![Go](https://img.shields.io/badge/Go-00ADD8?style=flat&logo=go&logoColor=white)](https://go.dev/)
[![Svelte](https://img.shields.io/badge/Svelte-FF3E00?style=flat&logo=svelte&logoColor=white)](https://svelte.dev/)
[![Databases](https://img.shields.io/badge/SQLite%20%7C%20PostgreSQL%20%7C%20MySQL-003B57?style=flat)](docs/en/database-migration.md)
[![Docker](https://img.shields.io/badge/Docker-2496ED?style=flat&logo=docker&logoColor=white)](https://www.docker.com/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow?style=flat)](LICENSE)

**lalmax-nvr** is an open-source network video recorder built on [lal](https://github.com/q191201771/lal) and [lalmax](https://github.com/q191201771/lalmax). Connect cameras or publish streams, watch live video, schedule recordings and play back a time range across multiple files in your browser.

[中文](README.zh.md) · [Website](https://lalmax-pro.github.io/lalmax-nvr/) · [Quick start](#quick-start) · [Architecture](#architecture) · [Documentation](docs/en/README.md) · [API](https://lalmax-pro.github.io/lalmax-nvr/docs/) · [Releases](https://github.com/lalmax-pro/lalmax-nvr/releases)

The Go binary embeds the Svelte UI and media engine and supports `CGO_ENABLED=0`. SQLite is the default database. PostgreSQL and MySQL are also supported.

## Quick Start

Run Docker Compose from the repository root. The default [Compose file](docker-compose.yml) mounts the host’s `./data` at `/data`. Make sure the container can write there.

```sh
git clone https://github.com/lalmax-pro/lalmax-nvr.git
cd lalmax-nvr
docker compose up -d
```

1. Open the [Web UI](http://localhost:9090) and complete initial setup.
2. Add an RTSP camera or publish a stream. Verify live playback in the stream details and note its `stream_id`. If Docker bridge networking blocks ONVIF discovery, enter the address manually.
3. Create a continuous plan for that stream under **Recording plans**. Once the first segment closes and is indexed, open the timeline to play it back.

**Adding a camera or publishing a stream does not create a recording plan.** See [Getting started](docs/en/getting-started.md), [Release binaries](docs/QUICKSTART.md) and [Deployment](docs/en/deployment.md).

<details>
<summary>Build from source on Linux or macOS</summary>

Use the Go version in [go.mod](go.mod), Node.js 22 and npm. From the repository root run

```sh
./scripts/unix/build.sh
./scripts/unix/run.sh
```

See the [script guide](scripts/README.md) for background startup, logs, Windows and environment variables.

</details>

## Architecture

In the default embedded mode, live viewers and eligible H.264/H.265 recordings share the same input through a stream group. **Recording can stop while live playback continues.**

[![Live distribution, recording control, media files and index](docs/images/architecture.en.svg)](https://lalmax-pro.github.io/lalmax-nvr/architecture.en.html)

- **Control** belongs to the NVR. The Web API manages devices and plans. The scheduler evaluates stream status, plans and event windows to control writing.
- **Media** flows through lal / lalmax. The engine typically pulls RTSP, while GB28181 devices send PS/RTP after a SIP INVITE.
- **Playback** looks up the recording index in the database and reads the corresponding files from disk. Back up the configuration, database and recordings together.

External engines (`media.mode: http`) and adaptive plans use separate recording paths. Dedicated collectors handle MJPEG, HTTP JPEG and timelapse.

[Interactive diagram](https://lalmax-pro.github.io/lalmax-nvr/architecture.en.html) · [Diagram source](docs/architecture.en.archify.json) · [Architecture and ports](docs/en/architecture.md) · [Recording flow](docs/en/recording-flow.md)

## Core Features

| Area | Capabilities and guides |
|---|---|
| Cameras | [RTSP, MJPEG and HTTP JPEG](docs/en/camera-guide.md), [ONVIF discovery and PTZ](docs/en/onvif-guide.md), [Xiaomi P2P](docs/en/xiaomi-setup.md) |
| Devices and signaling | [GB28181 registration, cascading, playback and talk](docs/en/gb28181-guide.md), [SIP VoIP and PBX](docs/en/voip.md), [JT1078 media and JT808 signaling](docs/en/jtt-interoperability.md) |
| Media sources | [RTMP / SRT / WHIP publishing](docs/en/media-sources.md), [IPTV / M3U](docs/en/iptv.md), [Emby](docs/en/emby.md) and uploaded video |
| Recording | [Continuous, scheduled, event and adaptive plans](docs/en/recording-plans.md), MP4 segments, merging, retention, locking and continuous VOD |
| Events | [AI detection and zone intrusion](docs/en/ai-setup-guide.md), [event history](docs/en/events.md), [MQTT triggers](docs/en/mqtt-integration.md), health checks and recovery |
| Integrations | [HomeKit](docs/en/homekit.md), [Home Assistant](docs/en/home-assistant.md), [DLNA](docs/en/dlna.md), [WebDAV](docs/en/webdav-integration.md) and [FTP](docs/en/ftp-integration.md) |
| Operations | [Database migration](docs/en/database-migration.md), [Prometheus and OpenTelemetry](docs/en/deployment.md), [security settings (Chinese)](docs/zh/security.md) |

See the [JT1078/JT808 simulator results](docs/en/jtt-interoperability.md) for tested paths. Verify individual hardware and control commands separately.

## Streaming Protocols

| Protocol | Backend | Video | Audio |
|----------|---------|-------|-------|
| **WebCodecs** (WebSocket) | Builtin WS | H.264, H.265 | AAC, G.711 |
| **fMP4** (MSE) | lalmax | H.264, H.265 | AAC |
| **WebRTC** (WHEP) | lalmax | H.264, H.265 | G.711, Opus |
| **HTTP-FLV** | lal (`:18080`) | H.264, H.265 | AAC, G.711, Opus |
| **WS-FLV** | lal (`:18080`) | H.264, H.265 | AAC, G.711, Opus |
| **HLS** (MPEG-TS) | lal (`:18080`) | H.264, H.265 | AAC, Opus |
| **HLS / LL-HLS** (fMP4) | lalmax | H.264, H.265 | AAC, Opus |
| **RTSP** | lal (`:15544`) | H.264, H.265 | AAC, G.711, Opus |
| **RTMP** | lal (`:11935`) | H.264, H.265 | AAC, G.711, Opus |

The table lists output codecs. G.711 covers PCMA and PCMU. Use the `play_urls` from stream details and check the player’s codec support. For video without sound, see [audio settings](docs/en/configuration.md#mediaaudio_transcode) and [troubleshooting](docs/en/troubleshooting.md).

## Home Assistant / HACS

**Home Assistant integration is supported.** Publish selected NVR streams as HA camera entities with live video, snapshots and availability, plus detection events and automations, recording browsing/playback, PTZ controls and optional WebRTC. HA connects to the NVR; camera credentials stay in the NVR.

In HACS, search for **lalmax-nvr**, open it and download the latest stable release, then restart Home Assistant (2026.10.2 or newer). HACS installs the HA integration only; run the NVR separately. In the NVR, select streams under **Settings → Home Assistant**, then add **lalmax-nvr** under HA **Settings → Devices & services**. HTTP and RTSP credentials are configured separately. [Setup, playback, events and PTZ guide](docs/en/home-assistant.md) · [中文](docs/zh/home-assistant.md).

If **lalmax-nvr** is not yet visible in your HACS catalog, use **⋮ → Custom repositories** to add `https://github.com/lalmax-pro/lalmax-nvr` with type **Integration** as a fallback, then download it and restart HA.

HEVC playback depends on the client. Use HLS to retain AAC audio.

## Screenshots

<details>
<summary>View the dashboard, media sources and recordings</summary>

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

</details>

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

## Configuration

The default config path is `config/lalmax-nvr.yaml`. Set `media.lalmax_public_url` to a full URL that players can reach. See the [configuration guide](docs/en/configuration.md) and [example YAML](config/config.example.yaml) for engine modes and ports.

## Documentation

[English guides](docs/en/README.md) · [中文知识库](docs/zh/README.md) · [Troubleshooting](docs/en/troubleshooting.md) · [API and permissions](docs/en/api-reference.md) · [GitHub Wiki](https://github.com/lalmax-pro/lalmax-nvr/wiki) · [Documentation and historical records](docs/README.md)

## Project Structure

| Entry points | Responsibilities |
|---|---|
| [`cmd/lalmax-nvr`](cmd/lalmax-nvr/) | Startup, configuration, wiring and lifecycle |
| [`internal/api`](internal/api/) · [`internal/application`](internal/application/) · [`internal/adapter`](internal/adapter/) | HTTP handlers, camera and GB use cases, recording policy and adapters |
| [`internal/camera`](internal/camera/) · [`internal/media`](internal/media/) | Camera lifecycle, engine adapters and frame subscriptions |
| [`third/lal`](third/lal/) · [`third/lalmax`](third/lalmax/) | Embedded media engine, protocols, stream groups and playback |
| [`internal/recorder`](internal/recorder/) · [`internal/muxer`](internal/muxer/) · [`internal/storage`](internal/storage/) | Scheduling, muxing, file and index commits |
| [`internal/merge`](internal/merge/) · [`internal/vod`](internal/vod/) · [`internal/g726`](internal/g726/) · [`cmd/g726-export`](cmd/g726-export/) | Merging, VOD, G.726 archives and export |
| [`web`](web/) · [`internal/ui`](internal/ui/) · [`internal/docsportal`](internal/docsportal/) | Svelte console, embedded assets and runtime OpenAPI |
| [`site`](site/) · [`docs`](docs/) · [`custom_components/lalmax_nvr`](custom_components/lalmax_nvr/) | Product website, guides and Wiki sources, Home Assistant integration |
| [`config`](config/) · [`scripts`](scripts/) · [`docker`](docker/) · [`tests`](tests/) · [`tools`](tools/) | Examples, build and deployment, integration tests and simulators |

[Full code map](docs/en/project-structure.md) · [Dependency rules (Chinese)](docs/zh/code-architecture.md) · [Development (Chinese)](docs/zh/development.md)

## Contributing

Run `go vet ./...` and the relevant tests. For documentation changes, run `python3 scripts/check_docs.py`. The [Wiki](docs/GITHUB_WIKI.md) is generated from repository files.

Originally inspired by MiBeeNVR.

## License

[MIT License](LICENSE)
