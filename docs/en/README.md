# Documentation

[中文](../zh/README.md) · [Project README](../../README.md)

For a first installation, [start the NVR](getting-started.md), [connect a source](media-sources.md) and [create a recording plan](recording-plans.md). For an existing installation, compare the [example configuration](../../config/config.example.yaml) with the API reference bundled at `/docs/`.

## Getting started and operations

| Guide | Covers |
|-------|--------|
| [Getting started](getting-started.md) | Install, start, and add a first camera |
| [Deployment](deployment.md) | Docker, binary deployment, and reverse proxies |
| [Configuration](configuration.md) | Main settings and examples; compare with the configuration example above |
| [Troubleshooting](troubleshooting.md) | Common runtime issues |
| [Architecture](architecture.md) | The NVR, media engine, and common ingest paths |
| [Project structure](project-structure.md) | Locate use cases, adapters, protocol engines and storage |
| [Database migration](database-migration.md) | PostgreSQL/MySQL setup and live migration from SQLite |

## Media sources and playback

| Guide | Covers |
|-------|--------|
| [Cameras](camera-guide.md) | RTSP and HTTP cameras, codecs |
| [ONVIF](onvif-guide.md) | Discovery, stream access, and PTZ |
| [GB28181](gb28181-guide.md) | GB28181 device ingest and operations |
| [VoIP](voip.md) | SIP endpoints and PBX, Web outbound calls, WebRTC duplex talk, and call history |
| [JT1078 / JT808](configuration.md#jt1078-ingest-configuration) | `:1078` media ingest and optional `:808` signaling |
| [JT simulator coverage](jtt-interoperability.md) | Tested paths and hardware limitations |
| [Media Inputs overview](media-sources.md) | Unified entry for devices, live URLs, IPTV, Emby, and encoder push |
| [IPTV](iptv.md) | Import and probe M3U, play in the browser, publish to NVR for other protocols, or create recording plans |
| [Emby Library](emby.md) | Browse movies and episodes and publish them as live streams; stop at the end or loop |
| [Xiaomi cameras](xiaomi-setup.md) | Xiaomi camera ingest |
| [MediaMTX](mediamtx-guide.md) | Optional camera ingest through MediaMTX |
| [DLNA](dlna.md) | Discover and play live streams and recordings on LAN players |

## Recording and integrations

| Guide | Covers |
|-------|--------|
| [Recording plans](recording-plans.md) | Continuous, scheduled, and event recording for streams |
| [Recording flow](recording-flow.md) | How the group writer subscribes to the lalmax group, and how plans flip disk writing |
| [API reference](api-reference.md) | REST API usage; the OpenAPI spec is [`openapi.yaml`](../../internal/docsportal/openapi.yaml) |
| [Events](events.md) | Filter, follow, and acknowledge health, recorder, AI, and MQTT events |
| [MQTT](mqtt-integration.md) | Event-triggered recording |
| [WebDAV](webdav-integration.md) / [FTP](ftp-integration.md) | Browse stored files; FTP uses the global account and supports bcrypt hashes |
| [AI detection](ai-setup-guide.md) | Deploy and configure detection services |
| [HomeKit](homekit.md) | Pairing, snapshots and live camera previews in Apple Home |
| [Home Assistant](home-assistant.md) | Publication, live video, snapshots and playback |
| [Releases](releases.md) | Automatic builds and packages |

## Development and project history

- [Project structure](project-structure.md) · [Wiki publishing](../GITHUB_WIKI.md)
- [Security](../zh/security.md), [code boundaries](../zh/code-architecture.md) and [recording lifecycle](../recording-lifecycle.md) in Chinese
- [Design proposals and validation records](../README.md) with their original scope and version
