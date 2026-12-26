# HomeKit cameras

Pair the NVR bridge once with Apple Home. Each shared stream appears as a separate camera and supports two concurrent previews. The bridge starts disabled and shares no streams by default.

## Pair the bridge

1. Use the embedded media engine and verify playback in the NVR. Live video requires H.264. Start with 720p or 1080p at up to 30 fps. Audio is off by default.
2. Connect the NVR and the Apple device to the same LAN. Allow multicast DNS (UDP 5353), the bridge TCP port and bidirectional traffic on the UDP ports negotiated for each preview. Use host networking with Docker where available. Forwarding the web port alone is insufficient.
3. Sign in as a super administrator, open **Settings → HomeKit** and enable the bridge. Turn on sharing for the streams you want the paired household to see.
4. Click **Open pairing**. Within five minutes, select **Add Accessory** in Apple Home and scan the bridge QR code or enter the eight digits manually. Pairing closes as soon as the bridge joins your home.
5. Check the thumbnails in Home and open a camera to verify live video. You can now change which cameras you share without pairing again. Changing shared camera settings restarts the bridge and interrupts active previews. Reopen the preview if needed.

Under **More** on a camera, change the name, enable Opus audio or click **Test snapshot**. The test uses the same source as Apple Home and fits within 640×360. **Advanced** shows the TCP port and pairing reset control.

## Pairing and access management

The bridge starts with pairing closed. Only a super administrator can open pairing in the NVR. The page hides the code after two minutes or when it goes into the background. Hiding the code leaves the window open and the code unchanged. Show it again before the countdown ends or click **Close pairing** to end the window early. Restarting the NVR closes pairing and keeps existing controllers authorized.

Five failed pairing authentication attempts across the bridge within five minutes close the window and lock pairing for five minutes. Open pairing again after the lock expires. Closing and reopening the window or changing shared cameras preserves the failure count. Restarting the NVR process clears the in-memory count and lock.

Manage access under **Advanced**.

- **Paired controllers** lists each controller by masked ID and role. Match its ID with **Recent activity** before selecting **Revoke access**. The bridge restarts, briefly interrupting all live views. Other controllers can reconnect. Removing the last administrator requires confirmation to reset the bridge pairing and revoke all controllers.
- **Recent activity** shows the last 100 events since startup, including pairing, verification, snapshots, live views and authorization changes. The server logs the same events without pairing codes, QR images, keys or raw controller IDs.

For the management API, send `POST` to `/api/settings/homekit/setup` to open pairing, `GET` to read the active code and `DELETE` to close pairing. A read while closed returns 409. Reads and opens during lockout return 429. Reopening an active window does not extend it.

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
