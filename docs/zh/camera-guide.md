# 摄像头接入

通过 Web UI 的**设备**页添加摄像头。摄像头记录保存在 NVR 数据库中；已有推流可在**流管理**中登记为设备。是否录像由绑定流的[录像计划](recording-plans.md)决定。

## 选择接入方式

| 来源 | 如何填写 | 实现行为 |
|------|----------|----------|
| RTSP | 摄像头提供的 `rtsp://` 地址；可选 `rtsp_transport: tcp` 或 `udp` | NVR 拉取 RTSP；默认传输方式为 TCP |
| ONVIF | 设备的 ONVIF 服务地址和凭据 | 发现配置文件并获取媒体地址，再接入视频；详见 [ONVIF](onvif-guide.md) |
| HTTP JPEG | 可返回 JPEG 图片的 `http://` 或 `https://` 地址 | NVR 轮询图片，不提供音频 |
| 小米 | 通过小米账号和设备 ID 接入 | 详见 [小米摄像头](xiaomi-setup.md) |

创建摄像头 API 也接受 `rtmp-pull`、`http-flv-pull` 和 `udp-ts-pull` 作为拉流来源。IPTV 频道属于独立媒体源，在 **媒体源 → IPTV** 中管理，无需添加为摄像头；详见 [IPTV 指南](iptv.md)。RTMP、SRT、WHIP 推流可直接出现在流管理中，需要设备身份时再登记。

品牌和型号并不保证特定 URL 或编码可用。请以摄像头自身提供的媒体地址、ONVIF 返回值和实际探测结果为准。

## 选择实时截图来源

在**设备 → 添加或编辑摄像头 → 截图来源**中选择。默认自动选择。手动指定后，来源不可用时会返回错误，避免显示其他画面。

| 选项 | `snapshot_source` | 取图方式 |
|---|---|---|
| 自动选择 | `auto` | 依次尝试缓存关键帧、HTTP 图片、ONVIF 和 NVR 视频流。不会主动拉起子码流 |
| 缓存关键帧 | `keyframe` | 从内嵌引擎读取 10 秒内收到的 H.264 或 H.265 关键帧，用 FFmpeg 从内存生成 JPEG，无需临时文件或额外拉流 |
| HTTP JPEG | `url` | 从 `snapshot_url` 获取 JPEG 或 PNG。HTTP JPEG 设备可留空，直接使用设备的图片地址 |
| ONVIF | `onvif` | 向设备查询快照 URI 并抓取图片 |
| 子码流 | `substream` | 优先取已配置子码流的缓存关键帧，必要时启动子码流并通过 NVR 取图 |
| NVR 视频流 | `stream` | 用 FFmpeg 拉取 NVR 的 RTSP，失败后尝试 HTTP-FLV |

使用摄像头创建或更新 API 时，`snapshot_url` 必须是与设备同主机的 HTTP 或 HTTPS 地址，不得内嵌账号密码。更新时省略此字段保留旧地址，传空字符串清除。查询仅返回 `snapshot_url_configured` 表示是否已设置。

使用 `GET /api/cameras/{id}/snapshot?source=auto&width=640&height=360` 可临时选择来源并限制图片大小。`/api/snapshots/{camera_id}` 支持相同参数。`width` 和 `height` 各自可选，取值为 1 到 4096。图片按比例缩小，不放大。响应头 `X-Snapshot-Source` 标明实际来源。

同一来源和尺寸的请求会合并，最多同时处理两个截图任务。按需 JPEG 缓存最多 3 秒。未配置来源且请求未指定来源和尺寸时，保留原有定时截图优先、设备图片缓存 10 秒的行为。若设备图片抓取失败，旧缓存通过 `X-Cache: stale` 标记。需要实时画面时显式传 `source=auto`。

## 添加 RTSP 摄像头

Web UI 中选择 RTSP，填写名称和媒体地址。若需要使用 API，可以发送：

```bash
curl -u admin:password -X POST http://localhost:9090/api/cameras \
  -H 'Content-Type: application/json' \
  -d '{"name":"门口","protocol":"rtsp","encoding":"h264","url":"rtsp://user:password@192.168.1.10:554/stream","rtsp_transport":"tcp"}'
```

`protocol` 为 `rtsp` 时，省略 `encoding` 会按 H.264 处理；`http` 默认为 JPEG。ONVIF 会尝试从设备配置文件识别编码。`enabled` 省略时默认为 `true`。

H.264/H.265 的 RTSP、ONVIF、小米摄像头，创建时省略 `audio_enabled` 会默认开启音频录制；可在 API 请求中显式传 `false` 关闭。MJPEG 和 HTTP JPEG 不支持音频录制。录像内容仍取决于源是否真正提供受支持的音频轨。

## 排查接入

1. 先确认 NVR 主机能访问媒体地址；RTSP 可用 `ffprobe -rtsp_transport tcp 'rtsp://…'` 查看实际编解码信息。
2. 可在 Web UI 中测试连接，或调用 `POST /api/cameras/test-connection`。此接口只检查 RTSP TCP 端口或 HTTP 端点是否可连接，**不验证视频解码或持续出流**。
3. 添加后在流详情查看当前状态和播放地址。若流在线但无法播放，检查编码、播放器支持情况及 NVR 的[服务日志](troubleshooting.md)。
4. 需要录像时，在[录像计划](recording-plans.md)中为对应 `stream_id` 建立计划；仅添加设备不会自动录像。

API 路由见 [`internal/api/handler.go`](../../internal/api/handler.go)，创建和连接探测行为见 [`internal/api/handlers_camera.go`](../../internal/api/handlers_camera.go)。
