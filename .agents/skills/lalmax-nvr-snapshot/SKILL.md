---
name: lalmax-nvr-snapshot
description: Trace NVR snapshot routing, periodic files, FFmpeg capture, substream selection and stale thumbnails. 适用于摄像头截图失败、主辅码流画面不符、缩略图不刷新、截图尺寸或缓存异常。
---

# Explain the returned snapshot

Record camera ID, resolved stream ID, requested source, dimensions, status,
`X-Snapshot-Source` and `X-Cache`. Omit images and credential-bearing URLs.

## Locate the capture path

1. **Route and response.** [Snapshot handlers](../../../internal/api/handlers_snapshot.go) serve JPEG bytes for camera previews. GET `/api/snapshots/{camera_id}/latest` returns [periodic file](../../../internal/camera/snapshot.go) metadata. For POST `/take`, check the explicit options and configured source before assuming the same capture path.
2. **Old image.** With an empty effective source and no size, a periodic file takes precedence. The legacy path can also return a cached device image or mark a stale fallback. Explicit `auto` and sized requests skip that legacy fallback. A failed explicit capture returns 503.
3. **Unexpected source.** [cameraPreview](../../../internal/api/snapshot_sources.go) tries keyframe, device URL, ONVIF then stream in automatic mode. For `substream`, check substream registration and keyframe availability before `EnsureSubStream` and playback capture. Compare the binding revision after camera edits.
4. **Decode failure or slow response.** Check keyframe age and parameter sets, the configured FFmpeg path, then RTSP and FLV availability. [Device image decoding](../../../internal/snapshot/image.go) has a separate path. For overlapping requests inspect [capture sharing and deadlines](../../../internal/snapshot/manager.go).

The FFmpeg tests use generated frames and can skip unavailable encoders.

## Focused checks

```sh
go test ./internal/snapshot
go test ./internal/api -run 'Test(HandleSnapshot_|SnapshotSource|SnapshotHonorsExplicitFFmpegPath|HomeKitSnapshot|HomeAssistantSelectedVariantDoesNotServeOriginalSnapshotCache)'
go test ./internal/camera -run 'Test(DefaultSnapshot|NewSnapshotManager|SnapshotManagerStartStop|TakeURLSnapshot|TakeCameraSnapshotFallsBackToURL)'
```
