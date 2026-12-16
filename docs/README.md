# lalmax-nvr 文档 · Documentation

[中文使用指南](zh/README.md) · [English guides](en/README.md) · [GitHub Wiki](https://github.com/lalmax-pro/lalmax-nvr/wiki) · [OpenAPI](https://lalmax-pro.github.io/lalmax-nvr/docs/)

## 从任务开始 · Start by task

| 任务 / Task | 中文 | English |
|---|---|---|
| 首次安装 / Install | [中文](zh/getting-started.md) | [English](en/getting-started.md) |
| 直播与录像 / Architecture | [中文](zh/architecture.md) | [English](en/architecture.md) |
| 选择接入方式 / Ingest | [中文](zh/media-sources.md) | [English](en/media-sources.md) |
| 安排录像 / Record | [中文](zh/recording-plans.md) | [English](en/recording-plans.md) |
| 分片与回放 / Recording internals | [中文](zh/recording-flow.md) | [English](en/recording-flow.md) |
| 配置 / Configure | [中文](zh/configuration.md) | [English](en/configuration.md) |
| 部署 / Deploy | [中文](zh/deployment.md) | [English](en/deployment.md) |
| 迁移数据库 / Migrate | [中文](zh/database-migration.md) | [English](en/database-migration.md) |
| 接口 / API | [中文](zh/api-reference.md) | [English](en/api-reference.md) |
| 故障排查 / Troubleshoot | [中文](zh/troubleshooting.md) | [English](en/troubleshooting.md) |
| 查找代码 / Locate code | [中文](zh/project-structure.md) | [English](en/project-structure.md) |

发布包内的 [QUICKSTART.md](QUICKSTART.md) 可单独使用。设备、协议和集成指南按语言分别收录在[中文目录](zh/README.md)与[英文目录](en/README.md)。运行中的实例可通过 `/docs/` 查看随版本发布的接口说明。

The [release quick start](QUICKSTART.md) works without a source checkout. The language indexes cover device and integration guides. The running instance serves its bundled OpenAPI reference at `/docs/`.

## 开发与维护 · Development

- [代码分层与依赖规则](zh/code-architecture.md) · [开发与验证](zh/development.md) · [安全规范](zh/security.md)
- [录像与服务生命周期](recording-lifecycle.md) · [JT1078 / JT808 互通范围](zh/jtt-interoperability.md) · [Home Assistant 测试](zh/home-assistant-testing.md)
- [实验性 SFU 会议](zh/sfu-nvr.md) · [实时转码部署](zh/transcoding-deployment.md)
- [发布与自动构建](zh/releases.md) · [Releases and automatic builds](en/releases.md)
- [Wiki 发布与本地验证](GITHUB_WIKI.md) · [首页](wiki/Home.md) · [侧栏](wiki/_Sidebar.md) · [页脚](wiki/_Footer.md)
- [中文图源](architecture.archify.json) · [English diagram source](architecture.en.archify.json) · [产品网站构建](../site/README.md)

## 设计与验证记录 · Designs and validation records

以下材料保留原有版本、环境和测试范围。设计中的接口、示例命令及性能数字可能只适用于当时的版本。部署请从上方使用指南开始。

These documents describe proposals or specific test environments. For current operation, start with the task guides above.

### 架构、录像与媒体设计

- [目标架构 v4 第三方评审处理](zh/architecture-review-v4.md)
- [录像 v4：实现边界与复验](zh/recording-v4-acceptance.md)
- [#259：录像归属、时钟与验收边界](zh/recording-v5-acceptance.md)
- [Issue #66（Fork）首批验收操作](zh/issue-66-fork-acceptance.md)
- [Issue #66 P4/P5：上游代码审查与验收边界（2026-10-31）](zh/issue-66-p4-p5-upstream-review.md)
- [流管理设计草案](zh/stream-management-design.md)
- [Stream Management Design Draft](en/stream-management-design.md)
- [WASM + WebCodecs 统一播放器与 AI 检测](zh/wasm-player-design.md)
- [WASM + WebCodecs Unified Player & AI Detection](en/wasm-player-design.md)
- [地图功能分析与集成方案](zh/map-feature-analysis.md)
- [海康设备SDK集成方案](zh/hikvision-sdk-integration.md)

### GB28181

- [国标设备通道（行政区划 & 业务分组）设计草案](zh/gb-catalog-design.md)
- [GB28181 生命周期一致性](gb28181/lifecycle-consistency-fix.md)
- [GB28181 真机复测](gb28181/lifecycle-retest.md)
- [GB28181 P1.1.1 审查修复与验证](gb28181/p111-review.md)
- [P1.1.2：GB28181 BYE 超时恢复](gb28181/p112-bye-recovery.md)
- [GB28181 播放中切换 H.264 / H.265](gb28181/playback-codec-switch.md)
- [GB28181 RTP session isolation](gb28181/rtp-source-isolation.md)
- [SIP route recovery after NVR restart](gb28181/sip-route-recovery.md)

### 会议与媒体桥接 · SFU

- [SFU 桥接录像验证](zh/sfu-bridge-recording-validation.md)
- [SFU RTP fanout 微基准](zh/sfu-fanout-benchmark.md)
- [SFU 分批实施计划](zh/sfu-implementation-plan.md)
- [SFU 桥接录像时间轴边界](zh/sfu-mp4-timeline.md)
- [SFU Pion 出站 NACK 验证](zh/sfu-nack-validation.md)
- [SFU P0 首版决策与实现边界](zh/sfu-p0-decisions.md)
- [SFU 本机 Pion 传输负载基线](zh/sfu-pion-load-baseline.md)
- [SFU Room 下行丢包验证](zh/sfu-room-loss-validation.md)
- [SFU transport-cc 反馈基础](zh/sfu-transport-feedback.md)
- [SFU 本机 TURN 媒体验证](zh/sfu-turn-validation.md)

### 派生流与转码任务 · Transcoding jobs

- [通用实时转码架构设计](zh/transcoding-design.md)
- [P4 多档共享解码对照实验（2026-10-30）](zh/transcoding-multitier-evaluation.md)
- [P5 独立工作项：历史录像离线转码](zh/transcoding-offline-followup.md)
- [通用实时转码 P0 决策与支持边界](zh/transcoding-p0-decisions.md)
- [通用转码实施与验收记录](zh/transcoding-testing.md)
- [feat: 通用实时转码能力（FFmpeg / GStreamer、本地与 Docker）](zh/transcoding-tracking-issue.md)
