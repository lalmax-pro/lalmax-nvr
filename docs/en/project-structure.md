# Project structure and entry points

Start with the behavior you want to change. See [architecture](architecture.md) for runtime flows and [dependency rules](../zh/code-architecture.md) for the application boundary.

For a plan with missing recordings, check the inputs to [Decide](../../internal/application/recording/decision.go), the actions of the [scheduler](../../internal/recorder/scheduler.go), then [file finalization and indexing](../../internal/storage/recording_commit.go).

## Entry points and decisions

| Path | Responsibilities |
|---|---|
| [`cmd/lalmax-nvr`](../../cmd/lalmax-nvr/) | CLI, service wiring, startup and rollback. Recording is wired in recording_wiring.go. |
| [`internal/api`](../../internal/api/) · [`internal/middleware`](../../internal/middleware/) | REST, media proxies, SSE, WebSocket and request middleware. |
| [`internal/application`](../../internal/application/) | cameras manages bindings and archival, gbplay coordinates playback, and recording evaluates recording policy. |
| [`internal/adapter`](../../internal/adapter/) | cameradeps and gbplaydeps implement application ports. streamhook handles stream events and on-demand playback. |
| [`internal/config`](../../internal/config/) · [`internal/model`](../../internal/model/) | Configuration, validation and shared data types. |
| [`internal/auth`](../../internal/auth/) · [`internal/ban`](../../internal/ban/) | Access policies, media authentication and bans. |

## Devices and sources

| Path | Responsibilities |
|---|---|
| [`internal/camera`](../../internal/camera/) · [`internal/media`](../../internal/media/) | Camera lifecycle, pulls, embedded and HTTP engines, play URLs and frame subscriptions. |
| [`onvif`](../../onvif/) · [`internal/onvif`](../../internal/onvif/) · [`internal/autodiscover`](../../internal/autodiscover/) · [`internal/rediscovery`](../../internal/rediscovery/) | ONVIF library, NVR integration, LAN discovery and address recovery. |
| [`internal/gb28181`](../../internal/gb28181/) · [`internal/civilcode`](../../internal/civilcode/) | GB SIP, catalog, live invites, playback, cascading and administrative codes. |
| [`internal/jt808`](../../internal/jt808/) · [`third/lalmax/jt1078`](../../third/lalmax/jt1078/) | JT808 handles signaling. JT1078 receives vehicle media. |
| [`internal/voip`](../../internal/voip/) · [`internal/xiaomi`](../../internal/xiaomi/) | SIP telephony and talk, Xiaomi device access. |
| [`internal/iptv`](../../internal/iptv/) · [`internal/emby`](../../internal/emby/) · [`internal/upload`](../../internal/upload/) | Channel catalogs, library browsing, publication and uploads. |

## Media and recording

| Path | Responsibilities |
|---|---|
| [`third/lal`](../../third/lal/) · [`third/lalmax`](../../third/lalmax/) | Local Go modules. Check LOCAL_PATCHES.md in each fork before upgrading. |
| [`third/lal/pkg/logic`](../../third/lal/pkg/logic/) · [`third/lalmax/logic`](../../third/lalmax/logic/) | Publishing sessions, stream groups, GOP snapshots and subscribers. |
| [`third/lal/pkg/audiopipe`](../../third/lal/pkg/audiopipe/) · [`third/lal/pkg/remux`](../../third/lal/pkg/remux/) | Shared audio encoders, sample clocks, source frames and remuxing. |
| [`third/lalmax/fmp4`](../../third/lalmax/fmp4/) · [`third/lalmax/rtc`](../../third/lalmax/rtc/) · [`internal/wsstream`](../../internal/wsstream/) | fMP4, HLS, WebRTC and WebSocket delivery to browsers. |
| [`internal/relay`](../../internal/relay/) · [`internal/transcode`](../../internal/transcode/) | Relays, explicit transcoding jobs and derived streams. |
| [`internal/recorder`](../../internal/recorder/) · [`internal/muxer`](../../internal/muxer/) | Scheduling, group writers, independent tasks, specialized collectors and MP4 muxing. |
| [`internal/storage`](../../internal/storage/) · [`internal/merge`](../../internal/merge/) · [`internal/cleanup`](../../internal/cleanup/) | Database, file commits and recovery, merging and retention. |
| [`internal/vod`](../../internal/vod/) · [`internal/streamhistory`](../../internal/streamhistory/) | Playback across segments and historical stream queries. |
| [`internal/g726`](../../internal/g726/) · [`cmd/g726-export`](../../cmd/g726-export/) | G.726 archives, checkpoints and export CLI. |

## Integrations, operations and development

| Path | Responsibilities |
|---|---|
| [`internal/event`](../../internal/event/) · [`internal/linkage`](../../internal/linkage/) · [`internal/ai`](../../internal/ai/) · [`internal/mqtt`](../../internal/mqtt/) | Events, triggered actions, detection services and MQTT. |
| [`internal/health`](../../internal/health/) · [`internal/metrics`](../../internal/metrics/) · [`internal/observability`](../../internal/observability/) | Health, metrics, logs and traces. |
| [`internal/dlna`](../../internal/dlna/) · [`internal/webdav`](../../internal/webdav/) · [`internal/ftp`](../../internal/ftp/) | LAN media discovery, file access and transfers. |
| [`internal/sfubridge`](../../internal/sfubridge/) · [`internal/sfumeetui`](../../internal/sfumeetui/) · [`third/lalmax/sfu`](../../third/lalmax/sfu/) | Experimental meeting bridge, demo UI and SFU. |
| [`web`](../../web/) · [`internal/ui`](../../internal/ui/) · [`internal/docsportal`](../../internal/docsportal/) | Svelte console, Go embedded assets and the runtime /docs/ reference. |
| [`custom_components/lalmax_nvr`](../../custom_components/lalmax_nvr/) · [`site`](../../site/) · [`docs`](../../docs/) | Home Assistant integration, standalone Next.js website and documentation. |
| [`config`](../../config/) · [`docker`](../../docker/) · [`scripts`](../../scripts/) · [`tests`](../../tests/) · [`tools`](../../tools/) | Example configuration, containers, build and Wiki scripts, integration tests, JT simulator and SFU demo. |

## Verification

Run these commands at the repository root. The root module’s `./...` does not include tests in nested Go modules.

```sh
go test ./internal/application/... ./internal/adapter/... ./internal/recorder/...
go test github.com/q191201771/lal/pkg/audiopipe github.com/q191201771/lal/pkg/remux
go test github.com/q191201771/lalmax/logic github.com/q191201771/lalmax/rtc github.com/q191201771/lalmax/fmp4/...
python3 scripts/check_docs.py
```
