# Camera ingest

Add cameras on the Web UI **Devices** page. Camera records are stored in the NVR database; an existing pushed stream can be registered as a device from **Stream management**. A [recording plan](recording-plans.md) on the bound stream determines whether it is recorded.

## Choose a source

| Source | What to provide | Behavior |
|--------|-----------------|----------|
| RTSP | The camera's `rtsp://` URL; optional `rtsp_transport: tcp` or `udp` | The NVR pulls RTSP; TCP is the default transport |
| ONVIF | ONVIF service endpoint and credentials | Discovers profiles and obtains a media URL; see [ONVIF](onvif-guide.md) |
| HTTP JPEG | An `http://` or `https://` URL that returns JPEG images | The NVR polls images; audio is unavailable |
| Xiaomi | Xiaomi account and device ID | See [Xiaomi cameras](xiaomi-setup.md) |

The camera creation API also accepts `rtmp-pull`, `http-flv-pull`, and `udp-ts-pull` as pull sources. IPTV channels are a separate media source managed under **Media Sources → IPTV**; they do not need to be added as cameras. See the [IPTV guide](iptv.md). RTMP, SRT, and WHIP pushes can appear directly in Stream management and can be registered as devices when needed.

A brand or model name does not guarantee a particular URL or codec. Use the media URL supplied by the camera, ONVIF responses, and actual probe results.

## Choose a live snapshot source

In **Devices**, add or edit a camera and set **Snapshot source**. Automatic selection is the default. Selecting a specific source returns an error if that source fails.

| Option | `snapshot_source` | Behavior |
|---|---|---|
| Automatic | `auto` | Tries the cached keyframe, HTTP image, ONVIF, then the NVR stream. Does not start a substream |
| Cached keyframe | `keyframe` | Uses FFmpeg to decode an H.264 or H.265 keyframe received by the embedded engine within the last 10 seconds. No temporary file or additional stream connection |
| HTTP JPEG | `url` | Fetches JPEG or PNG from `snapshot_url`. HTTP JPEG cameras can use their native image URL if the field is empty |
| ONVIF | `onvif` | Queries the camera for a snapshot URI and downloads the image |
| Substream | `substream` | Uses the configured substream's cached keyframe or starts the substream and captures it through the NVR |
| NVR stream | `stream` | Uses FFmpeg over NVR RTSP, then HTTP-FLV if RTSP fails |

On camera creation or update, `snapshot_url` must use HTTP or HTTPS on the camera host without embedded credentials. Omit the field to preserve it or send an empty string to clear it. Responses expose only `snapshot_url_configured` for this address.

Use `GET /api/cameras/{id}/snapshot?source=auto&width=640&height=360` to override the source for one request. The same options work on `/api/snapshots/{camera_id}`. Each optional dimension accepts 1 to 4096 pixels. Images retain their aspect ratio and never upscale. The response identifies the source in `X-Snapshot-Source`.

Matching requests share captures. Two captures can run at once. On-demand JPEGs are cached for up to 3 seconds. Without a configured source or request options, periodic files retain priority and device images keep the legacy 10-second cache. An older fallback image carries `X-Cache: stale`. Specify `source=auto` to skip those legacy responses.

## Add an RTSP camera

Select RTSP in the Web UI and enter a name and media URL. To use the API:

```bash
curl -u admin:password -X POST http://localhost:9090/api/cameras \
  -H 'Content-Type: application/json' \
  -d '{"name":"Front door","protocol":"rtsp","encoding":"h264","url":"rtsp://user:password@192.168.1.10:554/stream","rtsp_transport":"tcp"}'
```

When `protocol` is `rtsp`, omitting `encoding` defaults to H.264; `http` defaults to JPEG. ONVIF attempts to detect the encoding from device profiles. `enabled` defaults to `true` when omitted.

For H.264/H.265 RTSP, ONVIF, and Xiaomi cameras, omitting `audio_enabled` on creation enables audio recording by default; pass `false` explicitly in the API to disable it. MJPEG and HTTP JPEG do not support audio recording. Recorded audio still depends on the source providing a supported audio track.

## Diagnose ingest

1. Check that the NVR host can reach the media URL. For RTSP, `ffprobe -rtsp_transport tcp 'rtsp://…'` can show the actual codecs.
2. Use the Web UI connection check or `POST /api/cameras/test-connection`. This endpoint checks only whether the RTSP TCP port or HTTP endpoint is reachable; it **does not verify decoding or sustained media delivery**.
3. After adding the camera, inspect its current status and playback URLs in Stream details. If it is online but playback fails, check codecs, player support, and the NVR [service logs](troubleshooting.md).
4. To record, create a [recording plan](recording-plans.md) for its `stream_id`; adding a device alone does not start recording.

See [`internal/api/handler.go`](../../internal/api/handler.go) for routes and [`internal/api/handlers_camera.go`](../../internal/api/handlers_camera.go) for creation and connection checks.
