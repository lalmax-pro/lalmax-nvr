# 项目结构与代码入口

从要修改的行为选择入口。目录按职责归类，依赖方向见[代码分层](code-architecture.md)，运行路径见[系统架构](architecture.md)。

例如，排查“计划已开启但没有录像”，先看 [Decide](../../internal/application/recording/decision.go) 的输入，再看[调度器](../../internal/recorder/scheduler.go)如何执行，最后核对[文件提交与索引](../../internal/storage/recording_commit.go)。

## 服务入口与业务决策

| 路径 | 职责 |
|---|---|
| [`cmd/lalmax-nvr`](../../cmd/lalmax-nvr/) | CLI、依赖组装、启动与回滚。录像组装见 recording_wiring.go。 |
| [`internal/api`](../../internal/api/) · [`internal/middleware`](../../internal/middleware/) | REST、媒体代理、SSE、WebSocket 路由和请求中间件。 |
| [`internal/application`](../../internal/application/) | cameras 处理绑定和归档，gbplay 协调点播与控制，recording 根据输入状态作录像决策。 |
| [`internal/adapter`](../../internal/adapter/) | cameradeps、gbplaydeps 将用例端口接到运行资源，streamhook 接收流事件与按需点播请求。 |
| [`internal/config`](../../internal/config/) · [`internal/model`](../../internal/model/) | 配置读写、校验和公共数据模型。 |
| [`internal/auth`](../../internal/auth/) · [`internal/ban`](../../internal/ban/) | 访问控制、媒体鉴权和封禁。 |

## 设备与媒体来源

| 路径 | 职责 |
|---|---|
| [`internal/camera`](../../internal/camera/) · [`internal/media`](../../internal/media/) | 生命周期、拉流协调、内嵌与 HTTP 引擎适配、播放地址和帧订阅。 |
| [`onvif`](../../onvif/) · [`internal/onvif`](../../internal/onvif/) · [`internal/autodiscover`](../../internal/autodiscover/) · [`internal/rediscovery`](../../internal/rediscovery/) | 独立 ONVIF 库、NVR 适配、局域网发现与设备地址更新。 |
| [`internal/gb28181`](../../internal/gb28181/) · [`internal/civilcode`](../../internal/civilcode/) | 国标 SIP、目录、点播、回放、级联与行政区划。 |
| [`internal/jt808`](../../internal/jt808/) · [`third/lalmax/jt1078`](../../third/lalmax/jt1078/) | JT808 处理信令，JT1078 接收车载音视频。 |
| [`internal/voip`](../../internal/voip/) · [`internal/xiaomi`](../../internal/xiaomi/) | SIP 通话和对讲、小米设备接入。 |
| [`internal/iptv`](../../internal/iptv/) · [`internal/emby`](../../internal/emby/) · [`internal/upload`](../../internal/upload/) | 频道与媒体库、内容发布、文件上传。 |

## 媒体分发与录制

| 路径 | 职责 |
|---|---|
| [`third/lal`](../../third/lal/) · [`third/lalmax`](../../third/lalmax/) | 仓库内维护的两个 Go 模块。升级前分别检查 LOCAL_PATCHES.md。 |
| [`third/lal/pkg/logic`](../../third/lal/pkg/logic/) · [`third/lalmax/logic`](../../third/lalmax/logic/) | 发布会话、流组、GOP 缓存与订阅者分发。 |
| [`third/lal/pkg/audiopipe`](../../third/lal/pkg/audiopipe/) · [`third/lal/pkg/remux`](../../third/lal/pkg/remux/) | 共享音频编码、样本时钟、源帧和协议封装之间的转换。 |
| [`third/lalmax/fmp4`](../../third/lalmax/fmp4/) · [`third/lalmax/rtc`](../../third/lalmax/rtc/) · [`internal/wsstream`](../../internal/wsstream/) | fMP4、HLS、WebRTC 与浏览器 WebSocket 媒体传输。 |
| [`internal/relay`](../../internal/relay/) · [`internal/transcode`](../../internal/transcode/) | 中继、独立转码任务与派生流。 |
| [`internal/recorder`](../../internal/recorder/) · [`internal/muxer`](../../internal/muxer/) | 计划调度、组订阅写入器、独立任务、专用采集器、MP4 封装。 |
| [`internal/storage`](../../internal/storage/) · [`internal/merge`](../../internal/merge/) · [`internal/cleanup`](../../internal/cleanup/) | 数据库、文件提交与恢复、片段合并和保留清理。 |
| [`internal/vod`](../../internal/vod/) · [`internal/streamhistory`](../../internal/streamhistory/) | 跨片回放与历史流查询。 |
| [`internal/g726`](../../internal/g726/) · [`cmd/g726-export`](../../cmd/g726-export/) | G.726 原始包归档、状态检查点和单独导出。 |

## 集成、运维与开发

| 路径 | 职责 |
|---|---|
| [`internal/event`](../../internal/event/) · [`internal/linkage`](../../internal/linkage/) · [`internal/ai`](../../internal/ai/) · [`internal/mqtt`](../../internal/mqtt/) | 事件总线、联动动作、检测服务和 MQTT。 |
| [`internal/health`](../../internal/health/) · [`internal/metrics`](../../internal/metrics/) · [`internal/observability`](../../internal/observability/) | 设备健康、指标、日志和追踪。 |
| [`internal/dlna`](../../internal/dlna/) · [`internal/webdav`](../../internal/webdav/) · [`internal/ftp`](../../internal/ftp/) | 局域网媒体发现、文件访问与传输。 |
| [`internal/sfubridge`](../../internal/sfubridge/) · [`internal/sfumeetui`](../../internal/sfumeetui/) · [`third/lalmax/sfu`](../../third/lalmax/sfu/) | 实验性会议媒体桥、演示界面和 SFU。 |
| [`web`](../../web/) · [`internal/ui`](../../internal/ui/) · [`internal/docsportal`](../../internal/docsportal/) | Svelte 管理界面、Go 嵌入资源和实例的 /docs/ 接口文档。 |
| [`custom_components/lalmax_nvr`](../../custom_components/lalmax_nvr/) · [`site`](../../site/) · [`docs`](../../docs/) | Home Assistant 集成、独立 Next.js 官网与文档源。 |
| [`config`](../../config/) · [`docker`](../../docker/) · [`scripts`](../../scripts/) · [`tests`](../../tests/) · [`tools`](../../tools/) | 配置示例、容器文件、构建与 Wiki 脚本、集成测试、JT 模拟器和 SFU 演示。 |

## 验证

在仓库根目录运行以下命令。根模块的 `./...` 不会递归运行独立的媒体模块测试。

```sh
go test ./internal/application/... ./internal/adapter/... ./internal/recorder/...
go test github.com/q191201771/lal/pkg/audiopipe github.com/q191201771/lal/pkg/remux
go test github.com/q191201771/lalmax/logic github.com/q191201771/lalmax/rtc github.com/q191201771/lalmax/fmp4/...
python3 scripts/check_docs.py
```
