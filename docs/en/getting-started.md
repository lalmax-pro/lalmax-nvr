# Getting started

The NVR serves its Web UI and API on `:9090` by default. The media engine defaults to `media.mode: embedded`. Cameras, media sources (IPTV and Emby), runtime streams, and recording plans are managed separately; adding a device alone does not start recording.

## Docker Compose

From the repository root:

```bash
docker compose up -d
```

Open `http://localhost:9090` and complete the first-run setup in the browser. `docker-compose.yml` maps the host's `./data` to `/data` in the container. To use another disk, change the host side of the volume mount and ensure the container can write there. LAN discovery through ONVIF or DLNA SSDP needs multicast networking; Docker bridge mode usually prevents such discovery. See [Deployment](deployment.md).

## Release archive

Use the [standalone quick start](../QUICKSTART.md) for Linux, macOS or Windows. Release executables carry a platform suffix. Create the config directory before initializing. Skip `init` for an existing installation.

## Build and run from the repository

From the repository root:

```bash
./scripts/unix/build.sh
./scripts/unix/run.sh
```

The build script writes `bin/lalmax-nvr`. When `config/lalmax-nvr.yaml` is absent, `run.sh` copies `config/config.example.yaml` and points storage to the repository's `data/` directory. For a fresh configuration, you can instead run the built binary directly. Use a terminal and enter a password of at least eight characters when prompted.

```bash
mkdir -p config
./bin/lalmax-nvr init --config config/lalmax-nvr.yaml --data-dir ./data
./bin/lalmax-nvr -config config/lalmax-nvr.yaml
```

`init` writes `lalmax-nvr.yaml` in the current directory by default, while the main program reads `config/lalmax-nvr.yaml` by default. Specify `--config` when initializing manually. An existing file is not overwritten unless `init` receives `--force`.

Windows build and start scripts are under [`scripts/windows`](../../scripts/windows/); see [`scripts/README.md`](../../scripts/README.md).

## Add sources

1. Add an RTSP or ONVIF camera on the **Devices** page. The connection check tests reachability, not decoding; see [Camera ingest](camera-guide.md).
2. Open **Media Sources → IPTV** to import an M3U playlist and probe channels. Channels play directly in the browser; enable publication or create a plan when other protocols or recording are needed. See the [IPTV guide](iptv.md).
3. If you use Emby, configure the server and add movies or episodes under **Media Sources → Emby Library**. Publish an item as an NVR stream; it goes offline at the end by default, or can loop. See the [Emby Library guide](emby.md).
4. Create a plan for the desired `stream_id` on the **Recording plans** page. See [Recording plans](recording-plans.md) and the [Media Sources overview](media-sources.md) for source differences and navigation.

A running NVR serves API documentation at `/docs/`. [WebDAV](webdav-integration.md) is read-only by default and uses Web/API authentication. [FTP](ftp-integration.md) is enabled by default and supports the global account's bcrypt password hash, but plain FTP has no TLS and permits writes; disable it when unused and keep it on trusted networks.

## Common addresses and ports

| Default port | Purpose |
|--------------|---------|
| `9090` | Web UI, API, WebDAV |
| `12090` | lalmax HTTP |
| `15544` | RTSP playback |
| `8200` | DLNA HTTP when enabled; discovery also needs UDP `1900` multicast |

See [Architecture](architecture.md) for other ports and ingest paths, and [Troubleshooting](troubleshooting.md) for startup or playback issues.
