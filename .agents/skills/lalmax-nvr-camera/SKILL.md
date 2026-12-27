---
name: lalmax-nvr-camera
description: Trace ONVIF discovery, RTSP ingest and camera-to-stream ownership in lalmax-nvr. 适用于发现不到摄像头、添加后离线、主辅码流选择、换绑后串流或重复拉流。
---

# Trace a camera to its publisher

Capture the camera ID, protocol, selected profile, stream ID and binding
revision for one attempt. Mask credentials in ONVIF endpoints and RTSP URLs.

## Find the first disagreement

1. **Discovery.** Compare the direct probe and multicast paths in [ONVIF handlers](../../../internal/api/handlers_onvif.go). If direct discovery works, check the network interface and container multicast path. If the device is listed but profiles fail, inspect the authenticated [device client](../../../internal/onvif/client.go) and service endpoint.
2. **Profile and ingest.** In [CameraManager](../../../internal/camera/manager.go), follow `prepareCameraForStart`, `selectONVIFProfile` and `resolveONVIFStreamURL`. Compare the configured token with the returned profile and actual codec. If encoding is absent, inspect encoder configurations and the RTSP probe. A successful SOAP response does not establish an active RTSP publisher.
3. **Missing or duplicate pull.** Compare `ingestStreamID` and `shouldStartMediaPull` with the media engine's active stream. For RTSP, distinguish a physical input from a promoted push stream pointing at the engine's own playback URL. Check the full endpoint before treating a matching path as loopback.
4. **Wrong owner after a change.** Trace [bind or unbind](../../../internal/api/handlers_streams_list.go) through [camera commands](../../../internal/application/cameras/service.go), [the adapter](../../../internal/adapter/cameradeps/port.go) and [runtime reconciliation](../../../internal/camera/binding.go). Compare the committed revision and current subscription. For a correct live stream with missing files, continue with [recording](../lalmax-nvr-recording/SKILL.md).

## Focused checks

```sh
go test ./internal/onvif -run 'Test(ONVIF2606|ONVIFDiscoveryHelpers|ONVIFLocalDevice)'
go test ./internal/camera -run 'Test(PrepareCameraForStart_ONVIF|CameraStreamIdentity|Binding|Issue259.*(Pull|Relay|Publisher|Audit))'
go test ./internal/api -run 'Test(BindCamera_|UnbindCamera_|ONVIFCameraProfiles|ListStreams_UnboundCameraID)'
npm --prefix web test -- api-cameras.test.ts DiscoveryPanel.test.ts
```

For a rebind regression, change A → B → A before delivering the first
callback. Assert that the latest owner survives and an operator pause remains
in force. Use a fake device or in-process publisher for repeatability.
