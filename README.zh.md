# lalmax-nvr

[![GitHub Release](https://img.shields.io/github/v/release/lalmax-pro/lalmax-nvr?style=flat&label=Release)](https://github.com/lalmax-pro/lalmax-nvr/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/lalmax-pro/lalmax-nvr/build.yml?style=flat&label=CI)](https://github.com/lalmax-pro/lalmax-nvr/actions/workflows/build.yml)
[![Go coverage](https://codecov.io/gh/lalmax-pro/lalmax-nvr/branch/main/graph/badge.svg)](https://app.codecov.io/gh/lalmax-pro/lalmax-nvr)
[![Go](https://img.shields.io/badge/Go-00ADD8?style=flat&logo=go&logoColor=white)](https://go.dev/)
[![Svelte](https://img.shields.io/badge/Svelte-FF3E00?style=flat&logo=svelte&logoColor=white)](https://svelte.dev/)
[![数据库](https://img.shields.io/badge/SQLite%20%7C%20PostgreSQL%20%7C%20MySQL-003B57?style=flat)](docs/zh/database-migration.md)
[![Docker](https://img.shields.io/badge/Docker-2496ED?style=flat&logo=docker&logoColor=white)](https://www.docker.com/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow?style=flat)](LICENSE)

**lalmax-nvr** 是基于 [lal](https://github.com/q191201771/lal) 和 [lalmax](https://github.com/q191201771/lalmax) 的开源网络视频录像机。在浏览器里接入摄像头或推流，查看多路直播，按计划或事件保存录像，沿时间轴跨文件回看。

[English](README.md) · [产品官网](https://lalmax-pro.github.io/lalmax-nvr/) · [快速开始](#快速开始) · [系统架构](#架构) · [文档索引](docs/zh/README.md) · [API 文档](https://lalmax-pro.github.io/lalmax-nvr/docs/) · [发布包](https://github.com/lalmax-pro/lalmax-nvr/releases)

核心服务将 Svelte 界面和媒体引擎嵌入一个 Go 二进制，支持 `CGO_ENABLED=0`。默认使用 SQLite，也可以连接 PostgreSQL 或 MySQL。

## 快速开始

在仓库根目录运行 Docker Compose。默认将宿主机的 `./data` 挂载到容器的 `/data`，请确认目录可写。

```sh
git clone https://github.com/lalmax-pro/lalmax-nvr.git
cd lalmax-nvr
docker compose up -d
```

1. 打开 [Web 控制台](http://localhost:9090)，按向导完成初始化。
2. 添加 RTSP 摄像头或向 NVR 推流。在流详情中确认能播放，记下 `stream_id`。Docker 桥接网络可能阻止 ONVIF 组播发现，可手动填写地址。
3. 在**录像计划**中为这条流创建连续录像计划。第一段关闭并建立索引后，到录像时间轴回放。

**添加设备或收到推流不会自动创建录像计划。** 参阅[快速入门](docs/zh/getting-started.md)、[二进制启动](docs/QUICKSTART.md)与[部署指南](docs/zh/deployment.md)。

<details>
<summary>从源码构建（Linux / macOS）</summary>

在仓库根目录使用 [go.mod](go.mod) 指定的 Go 版本、Node.js 22 和 npm。

```sh
./scripts/unix/build.sh
./scripts/unix/run.sh
```

后台启动、日志、Windows 和环境变量见[脚本指南](scripts/README.md)。

</details>

## 架构

默认采用内嵌模式。摄像头或编码器的媒体进入流组，直播和符合条件的 H.264/H.265 录像共用这一路输入。**停止写盘可以保留直播。**

[![直播、录像调度、文件和索引的关系](docs/images/architecture.svg)](https://lalmax-pro.github.io/lalmax-nvr/architecture.html)

- **控制**由 NVR 负责。Web API 管理设备和计划，调度器根据流状态、计划与事件窗口控制写盘。
- **媒体**由 lal / lalmax 接入与分发。国标设备在 SIP 点播后推送 PS/RTP，RTSP 摄像头通常由引擎拉流。
- **回放**先查询数据库中的录像索引，再读取磁盘上的媒体文件。备份时应同时保留配置、数据库与录像文件。

外置引擎（`media.mode: http`）和自适应计划使用独立录像路径。MJPEG、HTTP JPEG 与延时摄影由专用采集器处理。

[交互架构图](https://lalmax-pro.github.io/lalmax-nvr/architecture.html) · [图源](docs/architecture.archify.json) · [详细架构与端口](docs/zh/architecture.md) · [录像流程](docs/zh/recording-flow.md)

## 核心功能

| 场景 | 能力与指南 |
|---|---|
| 摄像头 | [RTSP、MJPEG 与 HTTP JPEG](docs/zh/camera-guide.md)、[ONVIF 发现与云台控制](docs/zh/onvif-guide.md)、[小米 P2P](docs/zh/xiaomi-setup.md) |
| 平台与终端 | [GB28181 注册、级联、回放与对讲](docs/zh/gb28181-guide.md)、[SIP VoIP 与 PBX](docs/zh/voip.md)、[JT1078 收流与 JT808 信令](docs/zh/jtt-interoperability.md) |
| 媒体源 | [RTMP / SRT / WHIP 推流](docs/zh/media-sources.md)、[IPTV / M3U](docs/zh/iptv.md)、[Emby](docs/zh/emby.md)和本地视频上传 |
| 录像 | [连续、定时、事件和自适应录像](docs/zh/recording-plans.md)，支持 MP4 分片、合并、保留、锁定和连续 VOD |
| 事件 | [AI 检测与区域入侵](docs/zh/ai-setup-guide.md)、[事件中心](docs/zh/events.md)、[MQTT 联动](docs/zh/mqtt-integration.md)、设备健康检测与自动恢复 |
| 集成 | [HomeKit](docs/zh/homekit.md)、[Home Assistant](docs/zh/home-assistant.md)、[DLNA](docs/zh/dlna.md)、[WebDAV](docs/zh/webdav-integration.md) 和 [FTP](docs/zh/ftp-integration.md) |
| 运维 | [数据库迁移](docs/zh/database-migration.md)、[Prometheus 与 OpenTelemetry](docs/zh/deployment.md)、[安全设置](docs/zh/security.md) |

JT1078/JT808 的验证范围见[模拟器互通记录](docs/zh/jtt-interoperability.md)，具体设备和控制命令需分别验证。

## 流媒体协议

| 协议 | 后端 | 视频 | 音频 |
|------|------|------|------|
| **WebCodecs**（WebSocket） | 内置 WS | H.264, H.265 | AAC, G.711 |
| **fMP4**（MSE） | lalmax | H.264, H.265 | AAC |
| **WebRTC**（WHEP） | lalmax | H.264, H.265 | G.711, Opus |
| **HTTP-FLV** | lal（`:18080`） | H.264, H.265 | AAC, G.711, Opus |
| **WS-FLV** | lal（`:18080`） | H.264, H.265 | AAC, G.711, Opus |
| **HLS**（MPEG-TS） | lal（`:18080`） | H.264, H.265 | AAC, Opus |
| **HLS / LL-HLS**（fMP4） | lalmax | H.264, H.265 | AAC, Opus |
| **RTSP** | lal（`:15544`） | H.264, H.265 | AAC, G.711, Opus |
| **RTMP** | lal（`:11935`） | H.264, H.265 | AAC, G.711, Opus |

表中列出输出编码。G.711 包括 PCMA 和 PCMU。请优先使用流详情返回的 `play_urls`，播放效果取决于终端解码能力。遇到有画面无声时，查看[音频兼容设置](docs/zh/configuration.md#63-音频兼容转码)和[排障步骤](docs/zh/troubleshooting.md)。

## Home Assistant / HACS

**支持对接 Home Assistant。** 可将 NVR 中选定的流发布为 HA 摄像头实体，提供实时视频、缩略图和在线状态，并支持检测事件与自动化、录像浏览与回放、云台控制及可选 WebRTC。HA 只连接 NVR，摄像机账号保留在 NVR 中。

在 HACS 中搜索 **lalmax-nvr**，打开并下载最新稳定版，再重启 Home Assistant（2026.10.2 或更新版本）。HACS 只安装 HA 集成，NVR 需单独运行。在 NVR 的“设置 → Home Assistant”选择发布流，再在 HA“设置 → 设备与服务”中添加 **lalmax-nvr**。HTTP 与 RTSP 账号分别配置。[安装、播放、事件与云台指南](docs/zh/home-assistant.md)。

如果 HACS 目录中暂时搜索不到 **lalmax-nvr**，可通过 **⋮ → Custom repositories** 将 `https://github.com/lalmax-pro/lalmax-nvr` 添加为 **Integration** 类型的自定义仓库作为备用方式，再下载并重启 HA。

H.265 播放取决于终端解码能力。需要保留 AAC 音频时可使用 HLS。

## 截图

<details>
<summary>查看控制台、媒体源和录像界面</summary>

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

</details>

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

## 配置

默认配置路径是 `config/lalmax-nvr.yaml`。设置 `media.lalmax_public_url` 时，使用播放器能够访问的完整 URL。内嵌模式与外置模式的能力和端口见[配置规范](docs/zh/configuration.md)和[配置示例](config/config.example.yaml)。

## 文档

[中文知识库](docs/zh/README.md) · [English guides](docs/en/README.md) · [排障](docs/zh/troubleshooting.md) · [API 与权限](docs/zh/api-reference.md) · [GitHub Wiki](https://github.com/lalmax-pro/lalmax-nvr/wiki) · [文档与历史记录](docs/README.md)

## 项目结构

| 入口 | 职责 |
|---|---|
| [`cmd/lalmax-nvr`](cmd/lalmax-nvr/) | 启动、配置、依赖组装和服务生命周期 |
| [`internal/api`](internal/api/) · [`internal/application`](internal/application/) · [`internal/adapter`](internal/adapter/) | HTTP 接口、设备与国标用例、录像决策和资源适配 |
| [`internal/camera`](internal/camera/) · [`internal/media`](internal/media/) | 设备生命周期、媒体引擎适配和帧订阅 |
| [`third/lal`](third/lal/) · [`third/lalmax`](third/lalmax/) | 内嵌媒体引擎、协议接入、流组与播放分发 |
| [`internal/recorder`](internal/recorder/) · [`internal/muxer`](internal/muxer/) · [`internal/storage`](internal/storage/) | 录像调度、封装、文件与索引提交 |
| [`internal/merge`](internal/merge/) · [`internal/vod`](internal/vod/) · [`internal/g726`](internal/g726/) · [`cmd/g726-export`](cmd/g726-export/) | 分片合并、连续回放、G.726 归档与导出 |
| [`web`](web/) · [`internal/ui`](internal/ui/) · [`internal/docsportal`](internal/docsportal/) | Svelte 控制台、嵌入资源和运行时 OpenAPI |
| [`site`](site/) · [`docs`](docs/) · [`custom_components/lalmax_nvr`](custom_components/lalmax_nvr/) | 独立产品网站、指南与 Wiki 源文件、Home Assistant 集成 |
| [`config`](config/) · [`scripts`](scripts/) · [`docker`](docker/) · [`tests`](tests/) · [`tools`](tools/) | 配置示例、构建、部署、集成测试和模拟器 |

[完整代码地图](docs/zh/project-structure.md) · [依赖方向](docs/zh/code-architecture.md) · [开发与验证](docs/zh/development.md)

## 贡献

提交前运行 `go vet ./...` 和相关测试。修改文档后运行 `python3 scripts/check_docs.py`。Wiki 从[仓库文档](docs/GITHUB_WIKI.md)生成。

项目最初受 MiBeeNVR 启发。

## 许可证

[MIT License](LICENSE)
