# lalmax-nvr

[![GitHub Release](https://img.shields.io/github/v/release/lalmax-pro/lalmax-nvr?style=flat&label=Release)](https://github.com/lalmax-pro/lalmax-nvr/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/lalmax-pro/lalmax-nvr/build.yml?style=flat&label=CI)](https://github.com/lalmax-pro/lalmax-nvr/actions/workflows/build.yml)
[![Go coverage](https://codecov.io/gh/lalmax-pro/lalmax-nvr/branch/main/graph/badge.svg)](https://app.codecov.io/gh/lalmax-pro/lalmax-nvr)
[![Go](https://img.shields.io/badge/Go-00ADD8?style=flat&logo=go&logoColor=white)](https://go.dev/)
[![Svelte](https://img.shields.io/badge/Svelte-FF3E00?style=flat&logo=svelte&logoColor=white)](https://svelte.dev/)
[![数据库](https://img.shields.io/badge/SQLite%20%7C%20PostgreSQL%20%7C%20MySQL-003B57?style=flat)](docs/zh/database-migration.md)
[![Docker](https://img.shields.io/badge/Docker-2496ED?style=flat&logo=docker&logoColor=white)](https://www.docker.com/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow?style=flat)](LICENSE)

基于 [lal](https://github.com/q191201771/lal) / [lalmax](https://github.com/q191201771/lalmax) 媒体引擎构建的轻量级网络视频录像机。核心服务支持单文件部署、无需 CGO；可选转码与媒体处理可按需使用 FFmpeg / GStreamer。

这个项目最初受到 MiBeeNVR 的启发，后续已经演进为一个面向 `lal` / `lalmax` 媒体体系的专属 NVR 项目。

[**产品官网**](https://lalmax-pro.github.io/lalmax-nvr/) · [**API 文档**](https://lalmax-pro.github.io/lalmax-nvr/docs/)（运行中的 NVR 也可访问 `/docs/`）

[**English**](README.md)

## Home Assistant / HACS

**支持对接 Home Assistant。** 可将 NVR 中选定的流发布为 HA 摄像头实体，提供实时视频、缩略图和在线状态，并支持检测事件与自动化、录像浏览与回放、云台控制及可选 WebRTC。HA 只连接 NVR，摄像机账号保留在 NVR 中。

在 HACS 中搜索 **lalmax-nvr**，打开并下载最新稳定版，再重启 Home Assistant（2026.10.2 或更新版本）。HACS 只安装 HA 集成，NVR 需单独运行。在 NVR 的“设置 → Home Assistant”选择发布流，再在 HA“设置 → 设备与服务”中添加 **lalmax-nvr**。HTTP 与 RTSP 账号分别配置。[安装、播放、事件与云台指南](docs/zh/home-assistant.md)。

如果 HACS 目录中暂时搜索不到 **lalmax-nvr**，可通过 **⋮ → Custom repositories** 将 `https://github.com/lalmax-pro/lalmax-nvr` 添加为 **Integration** 类型的自定义仓库作为备用方式，再下载并重启 HA。

H.264/H.265 播放取决于终端编码支持；H.265 WebRTC 需要 V1.0.2 之后包含该增强的 NVR 版本。AAC 音频使用 HLS，云台取决于设备支持的命令，当前不自动转码。

## 截图

以下为浅色主题界面截图，摄像头和录像均使用演示数据。

<table>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/login-light-zh.png"><img src="docs/images/login-light-zh.png" alt="登录页" width="100%"></a>
      <br><strong>登录页</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/dashboard-light-zh.jpg"><img src="docs/images/dashboard-light-zh.jpg" alt="监控大屏" width="100%"></a>
      <br><strong>监控大屏</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/ai-detection-live.png"><img src="docs/images/ai-detection-live.png" alt="实时 AI 检测中的目标框、帧内人数与类别统计" width="100%"></a>
      <br><strong>实时 AI 检测</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/ai-multimodal-analysis.png"><img src="docs/images/ai-multimodal-analysis.png" alt="行人画面的大模型分析结果与未判定的风险等级" width="100%"></a>
      <br><strong>大模型分析</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/stats-light-zh.png"><img src="docs/images/stats-light-zh.png" alt="仪表盘" width="100%"></a>
      <br><strong>仪表盘</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/devices-light-zh.png"><img src="docs/images/devices-light-zh.png" alt="设备管理" width="100%"></a>
      <br><strong>设备管理</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/live-light-zh.jpg"><img src="docs/images/live-light-zh.jpg" alt="实时预览" width="100%"></a>
      <br><strong>实时预览</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/recordings-light-zh.jpg"><img src="docs/images/recordings-light-zh.jpg" alt="录像回放" width="100%"></a>
      <br><strong>录像回放</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/events-light-zh.png"><img src="docs/images/events-light-zh.png" alt="事件" width="100%"></a>
      <br><strong>事件</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/streams-light-zh.png"><img src="docs/images/streams-light-zh.png" alt="流管理" width="100%"></a>
      <br><strong>流管理</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/users-light-zh.png"><img src="docs/images/users-light-zh.png" alt="用户管理" width="100%"></a>
      <br><strong>用户管理</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/settings-light-zh.png"><img src="docs/images/settings-light-zh.png" alt="设置页" width="100%"></a>
      <br><strong>设置页</strong>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/images/transcoding-capabilities-light-zh.png"><img src="docs/images/transcoding-capabilities-light-zh.png" alt="FFmpeg 能力检测" width="100%"></a>
      <br><strong>FFmpeg 能力检测</strong>
    </td>
    <td align="center" width="50%">
      <a href="docs/images/transcoding-light-zh.jpg"><img src="docs/images/transcoding-light-zh.jpg" alt="转码派生流预览" width="100%"></a>
      <br><strong>转码派生流预览</strong>
    </td>
  </tr>
</table>

## 架构

lalmax-nvr 默认使用内嵌的 [lalmax](https://github.com/q191201771/lalmax) 媒体引擎。进入 lalmax 的媒体流可通过同一个流组供直播和录像复用。

```mermaid
flowchart LR
  Cam[RTSP / ONVIF / 小米摄像头] -->|拉流| Group[lalmax group]
  GB[GB28181] -->|INVITE 后 RTP 推流| Group
  JT[JT1078] -->|TCP/UDP :1078| Group
  Push[RTMP / SRT / WHIP / RTSP 推流] --> Group
  Sources[IPTV / Emby] -->|接入| Group

  Phone[SIP 电话 / 可视门禁] -->|REGISTER / INVITE| VoIPSIP[VoIP SIP 信令]
  VoIPSIP <-->|注册 / 主动外呼| PBX[上级 SIP PBX]
  Phone <-->|RTP / SRTP| VoIPMedia[VoIP 媒体桥接]
  VoIPMedia -->|发布通话流| Group
  Browser[Web 浏览器] -->|拨号 / 接听 / DTMF| API[NVR Web API]
  API --> VoIPSIP
  Browser <-->|WebRTC 麦克风 / 音频| Talk[WebRTC 对讲桥接]
  Talk <-->|双向语音| VoIPMedia

  Group --> Live[HLS / FLV / WebRTC / fMP4 / RTSP]
  Group -->|AddSubscriber| Rec[组写入器]
  Plan[录像计划] -->|写盘开关| Rec
  Rec --> Disk[(录像文件)]
  Rec -->|录像索引| DB[(SQLite / PostgreSQL / MySQL)]
  VoIPSIP -->|通话记录| DB
  Disk --> VOD[单文件回放 / 连续 VOD]
  DB --> VOD
```

- **NVR 服务**负责摄像头生命周期、ONVIF 发现、GB28181 与 JT808 信令、录像计划、片段合并、监控和 Web 界面。
- **录像路径**在内嵌模式下通过组订阅录制符合条件的 H.264/H.265 流。外部 lalmax（`media.mode: http`）和自适应计划使用录像任务。MJPEG、HTTP JPEG 和延时摄影由各自的采集器处理。
- **集成能力**包括 SIP VoIP、可选的 SFU 会议，以及在 Home Assistant 中访问已发布的摄像头、事件和录像。IPTV 频道可先通过 HLS 代理在浏览器预览，需要发布或录像时再接入 lalmax。

[详细架构和端口](docs/zh/architecture.md) · [录制流程](docs/zh/recording-flow.md) · [VoIP](docs/zh/voip.md) · [Home Assistant](docs/zh/home-assistant.md) · [数据库指南](docs/zh/database-migration.md)

## 流媒体协议

| 协议 | 后端 | 视频 | 音频 |
|------|------|------|------|
| **WebCodecs**（WebSocket） | 内置 WS | H.264, H.265 | AAC, G.711 |
| **fMP4**（MSE） | lalmax | H.264, H.265 | AAC |
| **WebRTC**（WHEP） | lalmax | H.264, H.265 | G.711, Opus |
| **HTTP-FLV** | lal（`:18080`） | H.264, H.265 | AAC, G.711, Opus |
| **WS-FLV** | lal（`:18080`） | H.264, H.265 | AAC, G.711, Opus |
| **HLS**（MPEG-TS） | lal（`:18080`） | H.264, H.265 | AAC, Opus |
| **LL-HLS**（fMP4） | lalmax | H.264, H.265 | AAC, Opus |
| **RTSP** | lal（`:15544`） | H.264, H.265 | AAC, G.711, Opus |
| **RTMP** | lal（`:11935`） | H.264, H.265 | AAC, G.711, Opus |

G.711 包括 A-law（PCMA）和 µ-law（PCMU）。表中未列出的音频不会进入该协议。

## 核心功能

- **媒体引擎**：基于 lalmax 的统一中继——摄录分离，无重复拉流
- **摄像头协议**：RTSP（H.264/H.265/MJPEG）、HTTP JPEG、ONVIF 设备发现与管理
- **国标 GB28181**：作为 SIP **上级平台**；设备 REGISTER，INVITE 后 **推送 PS/RTP**；级联、录像查询与回放（带时间轴）、多协议流媒体（ws-flv、flv、hls、webrtc 等）、播放控制（暂停/恢复/倍速/拖动）、批量下载、平台事件历史、语音对讲（SIP INVITE，UDP/TCP）
- **SIP VoIP**：接入 SIP 电话和可视门禁，也可让 NVR 注册到上级 PBX 并从网页呼叫分机；浏览器通过 WebRTC 与终端双向语音，支持 DTMF、当前通话管理和持久化通话记录。VoIP 与 GB28181 对讲使用独立配置和服务，详见 [VoIP 呼叫与对讲](docs/zh/voip.md)
- **视频录像**：嵌入式 H.264/H.265 订阅 lalmax group。计划（连续 / 定时 / 事件 / 关闭）只拨写盘开关，拉流或推流保持。`adaptive` 和 `media.mode: http` 仍走 record task。把流登记为设备不会自动开录。按相机保留天数、AAC + G.711 音频。详见 [录制流程](docs/zh/recording-flow.md)
- **录像回放**：24 小时时间轴、小时缩放、单文件播放，或 **连续 VOD**（按天 HLS fMP4，缺口可 seek）
- **实时直播**：WebCodecs、fMP4、WebRTC、HTTP-FLV、WS-FLV、HLS、LL-HLS，可复制 **RTSP**（`:15544`）和 **RTMP**（`:11935`）
- **RTMP / SRT / WHIP 接入**：接收摄像头或编码器推送的流（WHIP：`http://host:12090/webrtc/whip?streamid={id}`）
- **JT1078 接入**：内嵌 lalmax 在 TCP/UDP `:1078` 收流，流名为 `{sim}_{channel}`，视频 H.264/H.265，音频 AAC/G.711。可选 JT808 信令负责注册鉴权、直播、回放、检索、FTP 上传、云台和对讲下行；启用后只有已下发的通道能推上来。详见 [配置](docs/zh/configuration.md)

  > **互通验证范围**：808 信令及 1078 直播、回放和对讲已通过 [WuSim v0.2.0](https://github.com/xiaowu-iot/wusim/releases/tag/v0.2.0) 联调；见[覆盖矩阵与复测命令](docs/zh/jtt-interoperability.md)。不代表对全部车载设备、编码和控制路径的认证。

- **片段合并**：周期补齐，加上 **滚动合并** 写入当前 UTC 小时文件
- **ONVIF**：WS-Discovery / Hello、云台、成像、流地址、编码检测、IP 自愈、可选子码流
- **流管理**：运行时流清单、摄像头绑定、可选 **登记为设备**（不会开始录像）
- **媒体接入**：统一配置摄像头、直播地址、IPTV、Emby 和编码器推流，并查看来源概况；流管理另提供独立的本地上传视频（`local_video`）路径。Jellyfin、Plex 和通用 NAS 媒体库暂未支持（[总览](docs/zh/media-sources.md) · [IPTV 指南](docs/zh/iptv.md) · [Emby 指南](docs/zh/emby.md)）
- **DLNA**：可选的 UPnP MediaServer — 在局域网中发现 NVR，并在电视或其他 DLNA 播放器上浏览实时流和录像；在 `lalmax-nvr.yaml` 中配置 `dlna.enabled` 和独立 HTTP 端口（默认 `8200`）
- **Web 界面**：深色/浅色主题、响应式、中英文切换、Chart.js 图表
- **AI 区域入侵**由可独立部署的 `ai-detector` 执行。检测器读取 lalmax RTSP，检测人员进入指定区域，并在事件中心归档触发截图。[配置指南](docs/zh/ai-setup-guide.md#独立-ai-区域布控)
- **Home Assistant**：选择发布已有流，提供摄像头实体、检测事件与自动化、录像回放、云台及可选 WebRTC，支持通过 HACS 安装 HA 集成（[接入指南](docs/zh/home-assistant.md)）
- **智能家居与文件访问**：MQTT 触发录像、WebDAV 浏览存储文件；[FTP 支持全局账号的 bcrypt 哈希认证](docs/zh/ftp-integration.md)，但明文协议和写权限仅限可信网络
- **健康监控**：多层摄像头健康检测、自动修复、质量评分
- **核心服务单文件部署**：内嵌前端、`CGO_ENABLED=0`；可选转码、快照与媒体检测可使用 FFmpeg / GStreamer 工具
- **小米摄像头**：CS2 P2P 协议、云端认证（社区驱动）

<details>
  <summary>区域入侵报警与截图</summary>

  ![NVR 事件中心中的区域入侵报警列表](docs/images/ai-events-zh.png)

  ![NVR 事件中心中的区域入侵报警及触发截图](docs/images/ai-intrusion-zh.png)

</details>

<details>
  <summary>AI 检测历史、目标框与移动端展示</summary>

  ![AI 检测页的最新画面、帧内人数和近期记录](docs/images/ai-detection-history.png)

  ![AI 检测图片中的目标框、置信度和追踪 ID](docs/images/ai-detection-webhook.png)

  <img src="docs/images/ai-detection-mobile.png" alt="移动端 AI 检测画面和帧内人数" width="390">

</details>

AI 截图使用 Taurus Media Technik 提供的固定机位行人视频，素材采用 CC0 1.0。[行人测试视频](https://commons.wikimedia.org/wiki/File:Video_Codec_Test_pedestrian_area_1080p25.y4m.webm)

## 快速开始

### 方式 1：Docker

```bash
docker compose up -d
```

打开 `http://localhost:9090`，在浏览器中完成设置向导。

详见 [`docker-compose.yml`](docker-compose.yml)。

### 方式 2：源码编译

```bash
git clone https://github.com/lalmax-pro/lalmax-nvr.git
cd lalmax-nvr
./scripts/unix/build.sh
./scripts/unix/start.sh
```

打开 `http://localhost:9090`。

其他脚本：

```bash
./scripts/unix/stop.sh        # 停止后台进程
./scripts/unix/restart.sh     # 重启
./scripts/unix/status.sh      # 查看 PID 和健康检查
./scripts/unix/logs.sh        # 查看日志
./scripts/unix/run.sh         # 前台运行
./scripts/unix/test.sh        # 运行所有 Go 测试
```

详见 [`scripts/README.md`](scripts/README.md) 了解环境变量覆盖。

## 配置

媒体引擎关键配置：

```yaml
media:
  mode: embedded    # 启用 lalmax 媒体引擎（推荐）；外部 lalmax 用 "http"
```

`media.mode: embedded`（或 `http`）时：
- H.264/H.265 的 RTSP/ONVIF 摄像头经 lalmax 拉流
- GB28181 设备在 SIP INVITE 之后 **推送** PS/RTP（NVR 是 SIP 上级平台，不是 RTSP 拉流端）
- HLS/FLV/WebRTC/fMP4 播放由 lalmax 提供
- 嵌入式录像订阅同一条 lalmax group。计划只拨写盘开关。`http` 模式回退到 record task
- 把 `media.lalmax_public_url` 设成客户端能访问的 hostname，否则 RTSP URL 会是 `127.0.0.1`
- MJPEG 和 HTTP/JPEG 摄像头仍直连（lalmax 限制）

完整配置参考请见 [配置说明](docs/zh/configuration.md)。

## 文档

完整目录：**[技术规范与知识库](docs/zh/README.md)** · **[GitHub Wiki](https://github.com/lalmax-pro/lalmax-nvr/wiki)**（[建设与发布说明](docs/GITHUB_WIKI.md)）。

| 文档 | 说明 |
|------|------|
| [架构](docs/zh/architecture.md) | 分层、接入（拉流、国标推流、JT1078）、VOD、端口、模块 |
| [媒体与流规范](docs/zh/media-sources.md) | 来源模型、流标识、推拉流与播放契约 |
| [录像计划](docs/zh/recording-plans.md) · [录制流程](docs/zh/recording-flow.md) | 一条流何时写盘，以及组写入器如何订阅 |
| [快速入门](docs/zh/getting-started.md) | 安装、第一个摄像头 |
| [配置规范](docs/zh/configuration.md) | 加载顺序、默认值、字段约束与敏感信息 |
| [API 与 OpenAPI](docs/zh/api-reference.md) | 认证、权限、错误与资源导航 |
| [安全规范](docs/zh/security.md) · [开发与验证](docs/zh/development.md) | 认证边界、最小暴露、代码修改与验收规则 |
| [GB28181](docs/zh/gb28181-guide.md) | 国标设备、回放、对讲 |
| [VoIP 呼叫与对讲](docs/zh/voip.md) | SIP 终端、PBX、网页外呼、WebRTC 双向对讲和通话记录 |
| [实时转码](docs/zh/transcoding-deployment.md) · [转码架构](docs/zh/transcoding-design.md) | FFmpeg / GStreamer、任务启停和派生输出 |
| [JT1078 / JT808](docs/zh/configuration.md#jt1078--jt808) | `:1078` 媒体收流，以及可选的 `:808` 信令 |
| [ONVIF](docs/zh/onvif-guide.md) | 发现、云台 |
| [摄像头指南](docs/zh/camera-guide.md) | RTSP / HTTP 接入 |
| [Home Assistant / HACS](docs/zh/home-assistant.md) | 安装、流发布、事件、录像、云台与 WebRTC |
| [部署指南](docs/zh/deployment.md) | 反向代理、交叉编译 |
| [MQTT](docs/zh/mqtt-integration.md) · [WebDAV](docs/zh/webdav-integration.md) · [FTP](docs/zh/ftp-integration.md) | 集成 |
| [故障排除](docs/zh/troubleshooting.md) | 常见问题 |

## 项目结构

```
cmd/lalmax-nvr/        # 程序入口
internal/              # 核心模块
  ai/                  # AI 推理
  api/                 # REST API + 流代理
  auth/                # HTTP 与媒体协议的共享鉴权策略
  autodiscover/        # ONVIF WS-Discovery / Hello
  ban/                 # 流封禁管理
  camera/              # 摄像头生命周期管理
  cleanup/             # 数据清理任务
  civilcode/           # GB28181 行政区划/行业代码
  config/              # YAML 配置
  dlna/                # UPnP MediaServer（局域网发现、直播与录像浏览）
  docsportal/          # 内嵌 API 文档（`/docs/`）
  emby/                # Emby 媒体库浏览与流接入
  event/               # 事件总线
  ftp/                 # FTP 服务
  gb28181/             # GB28181 SIP 服务（设备管理、级联、回放、对讲）
  health/              # 摄像头健康监控
  iptv/                # M3U 导入、HLS 代理与频道发布
  jt808/               # JT/T 808 信令（注册鉴权、直播、回放、检索、上传、云台）
  linkage/             # 告警规则联动（录像、云台、Webhook）
  media/               # lalmax 引擎适配器
  merge/               # 周期合并 + 滚动小时桶
  metrics/             # Prometheus 指标
  middleware/          # HTTP 中间件
  model/               # 数据模型
  mqtt/                # MQTT 客户端
  muxer/               # MP4 封装器
  observability/       # OpenTelemetry 追踪与指标
  onvif/               # ONVIF 客户端适配器（NVR 侧）
  recorder/            # lalmax 组写入器、record task、MJPEG/HTTP-JPEG 采集器
  rediscovery/         # 按序列号重新发现 ONVIF 设备 IP
  relay/               # 流中继
  sfubridge/           # 桥接 SFU 媒体轨道与 lal 媒体组
  sfumeetui/           # 内嵌 SFU Meet 网页资源
  storage/             # SQLite / PostgreSQL / MySQL + 文件管理
  streamhistory/       # 流历史记录
  transcode/           # 转码模板、任务与派生流
  ui/                  # 内嵌 SPA 静态文件
  upload/              # 文件上传处理
  vod/                 # 连续 VOD（HLS fMP4）
  voip/                # SIP VoIP 信令、注册、呼叫及 WebRTC 对讲接入
  webdav/              # WebDAV 服务
  wsstream/            # WebSocket 流管理器（WebCodecs）
  xiaomi/              # 小米摄像头支持
onvif/                 # 独立 ONVIF 库（SOAP、发现、云台、成像、事件）
third/
  lal/                 # lal 媒体库（vendored）
  lalmax/              # lalmax 扩展（vendored）
    jt1078/            # JT/T 1078 TCP/UDP 收流
    sfu/               # WebRTC SFU 媒体与信令
tools/
  jtsim/               # JT808 终端模拟器，同时推 JT1078
  sfu-meet/            # 本地 SFU Meet 演示服务
web/                   # Svelte 5 前端
site/                  # 产品官网
custom_components/
  lalmax_nvr/          # 通过 HACS 分发的 Home Assistant 集成
config/                # config.example.yaml（复制为 lalmax-nvr.yaml）
scripts/               # 构建和管理脚本
docker/                # Docker 构建资源
tests/                 # 集成测试
docs/                  # 技术规范、专题指南与 GitHub Wiki 源文件（中文/英文）
```

> HLS、LL-HLS、HTTP-FLV、WS-FLV、WebRTC、fMP4、RTSP、RTMP 等播放协议，以及 RTMP/SRT/WHIP 接入，均由内嵌的 lalmax 引擎提供。JT1078 收流位于 `third/lalmax/jt1078`，JT808 信令位于 `internal/jt808`。浏览器的 WebCodecs 播放器位于 `web/`，通过 `internal/wsstream` 提供的 WebSocket 通道接收媒体数据。

## 贡献

1. 提交前运行 `go vet ./...`
2. 文档变更运行 `python3 scripts/check_docs.py`
3. 新功能附带测试
4. 清晰的提交信息

## 许可证

[MIT License](LICENSE)
