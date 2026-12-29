# lalmax-nvr

## Where to start

| Task | Entry point |
| --- | --- |
| Startup, shutdown, failed initialization | [App lifecycle](cmd/lalmax-nvr/app_lifecycle.go), [construction](cmd/lalmax-nvr/main.go) |
| HTTP mounting, middleware and dependency injection | [buildRouter](cmd/lalmax-nvr/app_http.go), [API routes](internal/api/handler.go) |
| Streams and protocol integration | [Media engine](internal/media/), [event adapters](internal/adapter/streamhook/), [camera manager](internal/camera/manager.go) |
| Dashboard, translations, API client | [Svelte app](web/src/App.svelte), [i18n](web/src/lib/i18n/), [client](web/src/lib/api/) |
| Home Assistant integration | [Component](custom_components/lalmax_nvr/), [Python tests](tests/home_assistant/), [CI commands](.github/workflows/home-assistant.yml) |
| User documentation | [Docs index](docs/README.md), [English](docs/en/), [Chinese](docs/zh/) |

Before editing a package, check its local guide if present.

- HTTP and access — [API](internal/api/AGENTS.md), [middleware](internal/middleware/AGENTS.md), [authorization](internal/auth/AGENTS.md)
- Devices — [camera](internal/camera/AGENTS.md), [ONVIF](internal/onvif/AGENTS.md), [health](internal/health/AGENTS.md), [snapshot](internal/snapshot/AGENTS.md)
- Live media — [media](internal/media/AGENTS.md), [transcode](internal/transcode/AGENTS.md), [SFU bridge](internal/sfubridge/AGENTS.md)
- Media sources and LAN playback — [IPTV](internal/iptv/AGENTS.md), [Emby](internal/emby/AGENTS.md), [DLNA](internal/dlna/AGENTS.md)
- Home integration and calls — [HomeKit](internal/homekit/AGENTS.md), [VoIP](internal/voip/AGENTS.md)
- Detection and automation — [AI](internal/ai/AGENTS.md), [events](internal/event/AGENTS.md), [MQTT](internal/mqtt/AGENTS.md)
- Configuration and file access — [config](internal/config/AGENTS.md), [FTP](internal/ftp/AGENTS.md), [WebDAV](internal/webdav/AGENTS.md)
- Recordings — [recorder](internal/recorder/AGENTS.md), [storage](internal/storage/AGENTS.md), [merge](internal/merge/AGENTS.md), [VOD](internal/vod/AGENTS.md), [cleanup](internal/cleanup/AGENTS.md)

## Task-specific skills

For cross-package work, start with the workflow matching the first failing
stage. Run commands from the repository root. Markdown links are relative
to the guide containing them.

| Symptom or change | Workflow |
| --- | --- |
| ONVIF discovery, RTSP input, camera rebind or duplicate pull | [lalmax-nvr-camera](.agents/skills/lalmax-nvr-camera/SKILL.md) |
| Camera health, freezes, stability or automatic recovery | [lalmax-nvr-health](.agents/skills/lalmax-nvr-health/SKILL.md) |
| Camera snapshots, stale thumbnails, substream selection or image sizing | [lalmax-nvr-snapshot](.agents/skills/lalmax-nvr-snapshot/SKILL.md) |
| GB28181 live INVITE, alias or on-demand session | [lalmax-nvr-gb-live](.agents/skills/lalmax-nvr-gb-live/SKILL.md) |
| JT/T 808 terminal command or JT/T 1078 live and playback ingest | [lalmax-nvr-jtt](.agents/skills/lalmax-nvr-jtt/SKILL.md) |
| SIP phone or door station, PBX dialing, browser talk or DTMF | [lalmax-nvr-voip](.agents/skills/lalmax-nvr-voip/SKILL.md) |
| IPTV playlist import or proxy, Emby publication or shared HLS pulls | [lalmax-nvr-media-sources](.agents/skills/lalmax-nvr-media-sources/SKILL.md) |
| WHEP offer, ICE, first video frame or session cleanup | [lalmax-nvr-webrtc](.agents/skills/lalmax-nvr-webrtc/SKILL.md) |
| SFU meeting admission, track subscription, screen sharing or NVR bridge | [lalmax-nvr-sfu](.agents/skills/lalmax-nvr-sfu/SKILL.md) |
| FFmpeg or GStreamer job, demand lease or derived output | [lalmax-nvr-transcode](.agents/skills/lalmax-nvr-transcode/SKILL.md) |
| Outbound RTMP push, relay statistics or shutdown | [lalmax-nvr-relay](.agents/skills/lalmax-nvr-relay/SKILL.md) |
| Missing or duplicate recording, indexing, recovery or merge | [lalmax-nvr-recording](.agents/skills/lalmax-nvr-recording/SKILL.md) |
| Recording retention, disk pressure, archive expiry or orphan reports | [lalmax-nvr-cleanup](.agents/skills/lalmax-nvr-cleanup/SKILL.md) |
| FTP transfers, WebDAV mounts or uploaded recording registration | [lalmax-nvr-file-transfer](.agents/skills/lalmax-nvr-file-transfer/SKILL.md) |
| Indexed recording skips, seeks incorrectly or exports the wrong interval | [lalmax-nvr-vod](.agents/skills/lalmax-nvr-vod/SKILL.md) |
| Browser inference, detection history, multimodal analysis or external AI alarm | [lalmax-nvr-ai](.agents/skills/lalmax-nvr-ai/SKILL.md) |
| Event history, live updates or rules for recording, PTZ and webhooks | [lalmax-nvr-events](.agents/skills/lalmax-nvr-events/SKILL.md) |
| MQTT connection, camera trigger messages or outbound health alerts | [lalmax-nvr-mqtt](.agents/skills/lalmax-nvr-mqtt/SKILL.md) |
| Home Assistant publication, entities, events or actions | [lalmax-nvr-home-assistant](.agents/skills/lalmax-nvr-home-assistant/SKILL.md) |
| Apple HomeKit bridge pairing, camera sharing, snapshots or SRTP preview | [lalmax-nvr-homekit](.agents/skills/lalmax-nvr-homekit/SKILL.md) |
| DLNA discovery, TV catalog, live HTTP-TS or recording playback | [lalmax-nvr-dlna](.agents/skills/lalmax-nvr-dlna/SKILL.md) |
| HTTP contract across Chi, permissions, TypeScript and Svelte | [lalmax-nvr-api](.agents/skills/lalmax-nvr-api/SKILL.md) |
| Login, role checks, publish or playback authorization and internal grants | [lalmax-nvr-auth](.agents/skills/lalmax-nvr-auth/SKILL.md) |
| Native or Docker configuration, embedded UI or readiness | [lalmax-nvr-deploy](.agents/skills/lalmax-nvr-deploy/SKILL.md) |
| YAML defaults, settings persistence, reload conflicts or rollback | [lalmax-nvr-config](.agents/skills/lalmax-nvr-config/SKILL.md) |
| SQLite migration to PostgreSQL or MySQL, retry or cutover failure | [lalmax-nvr-db-migration](.agents/skills/lalmax-nvr-db-migration/SKILL.md) |

## Boundaries and checks

- Production code under `internal/application/` imports only the Go standard library and other application packages. Connect external services through ports and adapters, with wiring in `cmd/lalmax-nvr/`. Run `go test ./internal/application/...` to check this [boundary](internal/application/architecture_test.go).
- Use the Go version in [go.mod](go.mod) and Node version in [.nvmrc](.nvmrc). Run focused package tests first. Root `go test ./...` skips the separate modules [third/lal](third/lal/) and [third/lalmax](third/lalmax/). If changing either, run relevant tests from that module too.
- For the dashboard, install dependencies with `npm --prefix web ci` when needed. Run `npm --prefix web test` or pass a test filename after `--`. Vite builds into `web/dist/`. Use [the complete build](scripts/README.md) to refresh embedded assets and the binary together. Avoid hand-editing generated files in `internal/ui/static/`.
- Run `python3 scripts/check_docs.py` for README, docs, agent guide and skill links. Keep examples free of credentials, camera URLs with passwords and local runtime data. Use temporary storage for recovery tests.
