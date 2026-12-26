# Home Assistant

Publish selected lalmax-nvr streams as Home Assistant camera entities, with live video, snapshots and availability. HA reads RTSP from the NVR, reusing existing ingest. Publishing does not start recording or connect HA to the original camera.

## Installation

1. In HACS, search for **lalmax-nvr**, open it and download the latest stable release. Restart HA. Use **Home Assistant 2026.10.2 or newer**. HACS installs the HA integration only; run the NVR separately. If the repository is not yet visible in your catalog, use the [custom repository fallback](#hacs-packaging-and-distribution) below.
2. Open **NVR Settings → Home Assistant**, enable publication, select streams and save. Search and bulk selection are supported. Stream cards also have individual publication buttons. Unregistered push streams can be published without creating camera devices.
3. Optionally enter an RTSP server origin such as `rtsp://192.168.1.20:15544`, without credentials or a stream path. Otherwise the media engine URL is used. The HA client replaces advertised loopback hosts with the NVR HTTP hostname. With a separate media engine, explicitly configure its reachable address.
4. In HA, use **Settings → Devices & services → Add integration → lalmax-nvr**. Enter the NVR HTTP URL, username and password. A dedicated ordinary NVR user is sufficient for reads.
5. If `media.rtsp_auth_enable` is enabled, enter the RTSP username and password separately. HTTP and RTSP credentials are independent. RTSP uses TCP and supports Basic/Digest authentication.
6. Add the resulting camera entities to your dashboard:

```yaml
type: picture-entity
entity: camera.front_door
camera_view: live
```

For manual installation without HACS, copy the complete repository directory `custom_components/lalmax_nvr` into the same path under your HA configuration directory. Alternatively, extract the `lalmax_nvr.zip` CI/release asset directly into that directory (the ZIP contains `manifest.json` at its root). Restart HA, then follow steps 2–6 above. This is a community integration listed in HACS, not built into HA.

## Lifecycle and authentication

The integration fetches the complete catalog every 30 seconds, without the ordinary stream list's 100-item page limit. New publications create entities automatically. Offline streams retain identity and recover when the same stream returns. Identity and publication settings are persisted in the NVR database and survive restarts, reloads and database backups. Do not connect two simultaneously running database clones to the same HA as separate instances: they share an instance UUID.

Unpublishing or disabling publication makes the entity unavailable on the next refresh and stops its HA stream worker. Entity registry records remain available for manual cleanup. Republishing restores the same entity. Deleting a source leaves a selected offline publication; deselect it explicitly when permanent removal is intended.

NVR HTTP authentication is required for all integration APIs. Publication changes require a super administrator. The catalog excludes upstream camera URLs/passwords and RTSP account credentials. When `auth.playback_tokens` is configured, the catalog includes each published stream's playback token in its RTSP URL; protect it as a media credential and do not publish it in logs. Streams without a configured token remain unavailable without breaking other entries.

Unpublishing does not invalidate RTSP credentials held by other clients or grant strict per-stream isolation to an NVR user. Existing media authorization remains in effect.

## Snapshots and compatibility

H.264 video and AAC audio are the primary targets. HEVC/AAC is tested through RTSP, HA snapshots, HA HLS (advertising `hvc1`) and recorded MP4, preserving the source codecs. Playback devices still need HEVC decoding; support is not guaranteed in every browser. Publish an H.264 substream for broader compatibility. The integration does not change the video codec.

Snapshots use only the published stream, including the selected transcoded output. By default the NVR tries a recent embedded keyframe, then NVR RTSP. Use `source=keyframe` or `source=stream` to select one path. The [camera snapshot](camera-guide.md) size options also apply. JPEGs are cached for up to 3 seconds. Both paths require FFmpeg on PATH or at `transcoding.ffmpeg_path`. Without NVR FFmpeg, HA uses its Stream integration to generate still images.

Check HTTP and RTSP connectivity separately. A successful HTTP configuration flow does not verify RTSP authentication. A snapshot response of 503 means FFmpeg is absent or the frame cannot currently be captured. Verify published/online status, codec, RTSP credentials and per-stream playback tokens when live playback fails. IPTV sources must first enter the lalmax media engine.

Use the HA integration's **Reconfigure** menu to change address or credentials. Invalid HTTP credentials trigger reauthentication. Reconfiguration to a different NVR identity is rejected.

| Method | API path | Purpose |
|---|---|---|
| GET / PUT | `/api/settings/home-assistant` | Read settings / completely replace publication settings (admin) |
| PUT | `/api/integrations/home-assistant/streams/{stream_id}` | Select/unselect a stream with `{"enabled":true}` or `false` (admin) |
| GET | `/api/integrations/home-assistant` | Complete published catalog, instance ID and snapshot capability |
| GET | `/api/integrations/home-assistant/streams/{stream_id}/snapshot` | Published stream JPEG |

HACS packaging and installation notes are below. Track implementation and validation in [Issue #46](https://github.com/lalmax-pro/lalmax-nvr/issues/46).


## Detection events and automations

Each published stream has an Activity event entity and Motion, Person and Vehicle binary sensors. Events arrive over an authenticated SSE connection. The NVR checks the current publication list for every event, including camera-to-stream bindings. Only normalized event types and detection labels are forwarded; arbitrary metadata, messages and filesystem paths are excluded.

Use **Reconfigure** to add up to 32 extra AI labels per NVR, each at most 64 UTF-8 bytes. HA trims, lowercases and deduplicates the labels. For example, `car` can trigger both the custom sensor and the built-in vehicle sensor. Each match resets the hold timer. Set it to 1 through 3600 whole seconds. The default is 60. A disconnect or unpublication clears detection states.

Use HA event-entity triggers or the `lalmax_nvr_event` bus event. For example:

```yaml
triggers:
  - trigger: event
    event_type: lalmax_nvr_event
    event_data:
      stream_id: front-door
      type: ai_detection
conditions:
  - condition: template
    value_template: "{{ 'person' in trigger.event.data.labels }}"
actions:
  - action: light.turn_on
    target:
      entity_id: light.entrance
```

Use `instance_id` or `config_entry_id` to distinguish streams with the same name. Events include `stream_id`, `id`, `type`, `source`, `started_at` and `labels`. Types include `ai_detection`, `ai_intrusion`, `motion`, `mqtt_trigger`, `recorder_reconnected` and `health`.

Use `playback_url` for a [notification tap action](../zh/ha-notification.md) and `snapshot_url` for the image if the NVR saved a JPEG. The signed links grant access for one hour. Keep them private. Opening a link looks up the completed MP4 that covers the event and seeks up to ten seconds before it, within that segment. If the segment is still open, try again later.

Disable response buffering for `/api/integrations/home-assistant/events` on reverse proxies. The first connection only delivers new events. On reconnect, the NVR checks the latest 512 stored events for missed records within the current publication scope. HA sends them separately as `lalmax_nvr_event_replayed` with `replayed: true` to avoid triggering live automations or detection sensors. Check the NVR timeline for older history.


## Recordings in the media browser

Open **Media → lalmax-nvr recordings → NVR instance → published stream** in HA. Browse completed MP4 recordings newest first, 100 per page, even if the camera is offline. Open **Timeline** to browse in the HA time zone by date and hour, or choose **Events** for a day or hour. The calendar shows 30 days per page, including empty periods. Seeking requires a player that supports `#t=`.

HA proxies playback using a temporary signed HA URL; NVR account credentials and filesystem paths are never placed in the playback URL. The proxy streams chunks and forwards byte ranges and HEAD requests for seeking. Each new read rechecks publication and recorded-stream ownership at the NVR, so unpublishing immediately blocks new reads through a previously signed URL. A transfer already in progress may finish. Deleting/archiving clips makes them unavailable. Old records without a stream ID are recognized only when their camera ID equals the published stream ID.

H.264/AAC MP4 is tested. H.265 MP4 still depends on the playback device; MJPEG directories and raw recordings are not exposed as video clips. This feature browses existing recordings and does not request transcoding. Play a media-source identifier in HA automations using the media browser's selected clip.


## Recording control and diagnostics

Use integration 0.7.0 with the matching NVR. Publishing alone does not start recording. With an NVR operator account, run this action on an online camera.

```yaml
action: lalmax_nvr.recording
target:
  entity_id: camera.front_door
data:
  command: start
```

- `start` requests continuous recording. Local pauses still apply.
- `stop` releases the manual request. Scheduled recording continues when due. Unpublishing, disabling HA publication or restarting the NVR clears manual requests.
- `enable_plan` and `disable_plan` preserve the existing schedule and mode. For an offline camera, manage plans on the NVR or send `{"command":"stop"}` to `POST /api/integrations/home-assistant/streams/{stream_id}/recording` to cancel manual recording.

The NVR device shows free space. Each stream reports recording activity, recording problems and plan status. Errors, reconnects and missing expected recording raise a problem. A deliberate pause does not. Missing data appears as unknown or unavailable. These diagnostics reflect runtime state and cannot verify file integrity.

## Talk to a camera

Use an HA administrator and an NVR account with operation permission. Open HA over HTTPS or localhost. Allow WebSocket upgrades on proxies. Add `/lalmax_nvr/talk-card.js` as a dashboard JavaScript module resource and add a card for a published GB28181 or Xiaomi camera.

```yaml
type: custom:lalmax-talk-card
entity: camera.front_door
```

Unmute the preview to hear the camera. Select **Start talking** and grant microphone access. Select **Stop talking** or hide the page to stop. Each session ends after five minutes. GB28181 uses PCMA over UDP. Xiaomi devices can use PCM, PCMA or Opus. Opus requires WebCodecs. A PTZ grant alone does not enable talk.

## PTZ controls

In **NVR Settings → Home Assistant**, open PTZ access for a selected stream, choose enabled regular users and save. Only super administrators have access by default. A grant allows movement and preset lookup on this publication. Revocation takes effect on the next request. ONVIF, GB28181 and Xiaomi cameras expose direction, zoom and stop buttons. Supported commands depend on the device.

The `lalmax_nvr.ptz` action targets a camera entity, with `mode` (`continuous`, `relative`, `absolute`, `stop`, `goto_preset`), normalized `pan`, `tilt`, `zoom`, optional `preset_token`, and `duration` (0.1–5 seconds, default 0.5). Absolute zoom is 0–1. `lalmax_nvr.ptz_presets` returns the ONVIF preset list and requires an action response. GB28181 supports single-axis continuous pulses and stop; relative/absolute/preset actions are rejected.

The NVR stops continuous movement automatically, even if the caller disconnects or the stream is unpublished. Device or network failures may prevent a physical stop. See the [TP-Link hardware test](https://github.com/lalmax-pro/lalmax-nvr/issues/46#issuecomment-7270666903).


## Optional low-latency WebRTC

HEVC WebRTC support was added after V1.0.2 and requires an NVR build containing this change.

Enable the low-latency option in HA Reconfigure. Online published H.264 and H.265/HEVC streams then offer both WebRTC and HLS to HA's player. The option defaults to off. HEVC WebRTC requires browser negotiation and decoding support. Offers without the source codec are rejected; disable low latency to use HLS, or publish an H.264 substream. To preserve AAC, use HLS. WHEP cannot send native AAC. The embedded NVR can supply Opus when the client offers it and [audio conversion](configuration.md#mediaaudio_transcode) is enabled. Verify audio playback with the actual HA client.

HA negotiates WHEP through authenticated NVR endpoints. ICE carries video directly or through a TURN relay. Starting with integration 0.6.3, if HA has TURN configured and the initial offer has neither a relay candidate nor an end-of-candidates marker, the integration waits up to two seconds. It adds the first valid UDP relay candidate from the client to the matching media section before sending a single offer to the NVR. On timeout it sends the original offer. Without TURN it sends the offer immediately.

The [public NAT test](../zh/home-assistant-testing.md#issue-236) verified H.264 and H.265 reception and decoding between a local NAT and a cloud receiver. In the embedded engine's `lalmax.conf.json`, the test enabled `lalmax.rtc_config.ice_udp_mux_port`, set `ice_tcp_mux_port` to `0`, and set `ice_host_nat_to_ips` to the NVR's public egress address as observed by the relay. Check UDP reachability in your deployment. Disabling TCP multiplexing affects clients that rely on ICE/TCP.

To use an existing TURN service, configure HA's `configuration.yaml` and restart HA. Replace the placeholders and keep credentials out of version control:

```yaml
web_rtc:
  ice_servers:
    - url: ["turn:turn.example.com:3478?transport=udp"]
      username: "your-turn-user"
      credential: "your-turn-password"
```

Closing a viewer, unloading the integration or withdrawing a publication cleans up its sessions. A signed cleanup token remains usable after withdrawal only to delete the original session. Tokens are scoped to the stream, instance and configured engine origin, expire in 24 hours and become invalid after an NVR restart. Abnormal termination also relies on engine timeout cleanup.


## Final demonstration

The initial demonstration used NVR V1.0.2 and HA integration 0.6.1 on isolated HA 2026.10.2; the live preview image now uses an NVR source build with HEVC WebRTC support. Video is synthetic test input; PTZ uses ONVIF/GB28181 protocol fixtures. These are actual application screenshots.

![HA H.264 and HEVC live preview](../images/home-assistant/live.png)

[Detection events and PTZ](../images/home-assistant/events-ptz.png) · [HEVC recording playback](../images/home-assistant/recording.png) · [NVR publication settings](../images/home-assistant/publication.png)

Release validation: [complete build and seven assets](https://github.com/lalmax-pro/lalmax-nvr/actions/runs/39884373628), [duplicate publication skipped](https://github.com/lalmax-pro/lalmax-nvr/actions/runs/39884376124), and [published binary/FFmpeg runtime on all three Docker architectures](https://github.com/lalmax-pro/lalmax-nvr/actions/runs/39886532867). The GHCR package is public. Anonymous `docker pull ghcr.io/lalmax-pro/lalmax-nvr:1.0.2` and execution of the downloaded container were verified with an empty Docker credential configuration.

## HACS packaging and distribution

This repository is included in the HACS default catalog ([submission](https://github.com/hacs/default/pull/12704)). It follows the HACS single-integration layout and includes `hacs.json`, with HA 2026.10.2 as the tested minimum. The integration has its own version in `manifest.json`; it is independent of the NVR binary version. Brand assets are bundled in the integration's `brand/` directory.

The Home Assistant CI workflow builds `lalmax_nvr.zip` as an artifact after tests. NVR tag releases attach this ZIP. To package locally:

```sh
python scripts/package_home_assistant.py --output /tmp/lalmax_nvr.zip
```

For a separate HA-only repository, add `--export-dir /tmp/lalmax-nvr-home-assistant` (a new directory). The export contains only the integration, HACS metadata, installation guides and license. It does not publish or create repositories. This avoids mixing NVR binary release versions with HA integration updates.

Distribution stays in this main repository. In HACS, search for **lalmax-nvr**, open it and download the latest stable release. Restart HA, then configure **lalmax-nvr** under **Settings → Devices & services**. Use releases **V1.0.1 or newer**; V1.0.0 predates this integration.

**Custom repository fallback:** If **lalmax-nvr** is not yet visible in your HACS catalog, open **⋮ → Custom repositories**, add `https://github.com/lalmax-pro/lalmax-nvr` with type **Integration**, then open the repository and download it. Restart HA and configure the integration as above.

Actual UI first installation of **V1.0.2** was tested with HACS 2.0.5 / HA 2026.10.2. A separate HA instance upgraded through HACS from **v1.0.1-rc.1** to **V1.0.2**, preserving all 24 entity IDs, unique IDs and config entry IDs. Both tags contain integration version 0.6.1; this validates the repository release upgrade path. HACS GitHub authentication was preconfigured; interactive GitHub device authorization was not part of this test. The tested installation supports live media, snapshots, events, recordings and protocol-simulated PTZ.

To leave prereleases, turn off the repository's beta switch entity and select the stable release in **Redownload → Need a different version?** if necessary. Restart HA after downloading an update. HACS 2.x displays the repository README; `info.md` does not replace it.

References: [HACS integration structure](https://www.hacs.dev/docs/publish/integration/), [repository manifest](https://www.hacs.dev/docs/publish/start/#hacsjson).
