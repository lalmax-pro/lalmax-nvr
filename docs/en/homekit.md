# HomeKit cameras

Pair the NVR bridge once with Apple Home. Each shared stream appears as a separate camera and supports two concurrent previews. The bridge starts disabled and shares no streams by default.

## Pair the bridge

1. Use the embedded media engine and verify playback in the NVR. Live video requires H.264. Start with 720p or 1080p at up to 30 fps. Audio is off by default.
2. Connect the NVR and the Apple device to the same LAN. Allow multicast DNS (UDP 5353), the bridge TCP port and bidirectional traffic on the UDP ports negotiated for each preview. Use host networking with Docker where available. Forwarding the web port alone is insufficient.
3. Sign in as a super administrator, open **Settings → HomeKit** and enable the bridge. Turn on sharing for the streams you want the paired household to see.
4. Click **Show pairing code**. In Apple Home, select **Add Accessory** and scan the bridge QR code or enter the eight digits manually. The page hides the code after pairing, when it goes into the background or after two minutes. Hiding the code does not rotate it.
5. Check the thumbnails in Home and open a camera to verify live video. You can now change which cameras you share without pairing again. Changing shared camera settings restarts the bridge and interrupts active previews. Reopen the preview if needed.

Under **More** on a camera, change the name, enable Opus audio or click **Test snapshot**. The test uses the same source as Apple Home and fits within 640×360. **Advanced** shows the TCP port and pairing reset control.

## Snapshots and live video

- A camera's primary stream uses its [snapshot settings](camera-guide.md). Automatic mode tries a recent keyframe, the device snapshot URL, ONVIF and then playback. You can select a specific source, including the substream. Standalone streams try a keyframe and then RTSP or FLV playback for the same app and stream.
- JPEG snapshots preserve aspect ratio, fit the requested dimensions and share a short cache. Keyframe and playback capture require FFmpeg. The NVR processes images returned directly by devices.
- Live SRTP forwarding preserves source resolution, frame rate and bitrate. For H.265, provide an H.264 stream first. Leave audio disabled for AAC or G.711. This version has no two-way audio, HomeKit Secure Video recording or adaptive transcoding.
- If a controller suspends a preview, the NVR keeps the session for 30 seconds. Suspended previews send no media and do not count as active. Playback resumes at the next keyframe. Reopen the preview if the session expires.
- If only the thumbnail works, check the H.264 source, keyframe interval and UDP connectivity. If only live video works, test the selected snapshot source in the NVR. When playback tokens are configured, ensure the stream has a token.

## Disable, reset and back up

- Turning off **HomeKit** stops all previews and retains the pairing and camera selection. Turning it back on shares the previously selected cameras again.
- Turning off sharing for a camera removes it from the bridge and retains its settings. **Delete** removes those HomeKit settings and keeps the original stream and recordings. Each camera follows its app and stream name. Turn off sharing before reusing that name for a different feed.
- **Reset pairing** revokes access for all controllers, generates a new bridge identity and code, and keeps the camera selection. Remove the old bridge from Home before adding it again. Adding or removing cameras does not require a reset.

The database stores the bridge TCP port, pairing code, private key and controller authorizations. The bridge record is encrypted on write when an NVR encryption key is configured. Without a key, it is stored in plaintext. Restrict access to the database and backups and retain the same key when migrating. Keep pairing codes and QR images private.
