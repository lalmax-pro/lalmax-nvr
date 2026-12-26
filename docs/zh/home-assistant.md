# Home Assistant

lalmax-nvr 可以把选中的流发布为 Home Assistant 摄像头，支持实时视频、缩略图和在线状态。HA 从 NVR 的 RTSP 服务取流，复用 NVR 已有接入，不会重新连接原始摄像头，也不会因发布而开始录像。

## 安装与配置

1. 在 HACS 中搜索 **lalmax-nvr**，打开并下载最新稳定版，再重启 HA。要求 Home Assistant **2026.10.2 或更新版本**。HACS 只安装 HA 集成，NVR 需单独运行。如果目录中暂时搜索不到，请使用下文的[自定义仓库备用方式](#hacs-安装包与分发)。
2. 在 NVR 的 **设置 → Home Assistant** 中启用发布，选择流并保存。可以搜索后批量选择，也可以在流管理卡片上逐路选择。未登记为摄像头的推流也可以发布。
3. 必要时设置 RTSP 服务地址，例如 `rtsp://192.168.1.20:15544`。不要包含用户名、密码或 `/live/流名`。留空使用媒体引擎对外地址；默认的回环地址由 HA 集成替换为 NVR HTTP 地址的主机名。如果媒体引擎与 NVR 不在同一主机，请显式配置 HA 能访问的媒体引擎地址。
4. HA 中进入 **设置 → 设备与服务 → 添加集成 → lalmax-nvr**，填写 NVR HTTP 地址（例如 `http://192.168.1.20:9090`）和 NVR 账号。建议给 HA 单独创建普通用户，只允许读取。
5. 如果开启了 `media.rtsp_auth_enable`，单独填写 RTSP 用户名和密码。这不是 NVR HTTP 账号，不能相互替代。RTSP 使用 TCP，兼容 Basic / Digest 服务端鉴权。
6. 发布流会生成 `camera` 实体。可将实体加入 HA 仪表盘，例如：

```yaml
type: picture-entity
entity: camera.front_door
camera_view: live
```

不使用 HACS 时，可将本仓库 `custom_components/lalmax_nvr` 完整复制到 HA 配置目录的同名路径，目录中应直接包含 `manifest.json`、`__init__.py` 等文件；也可将 CI / Release 的 `lalmax_nvr.zip` 直接解压到该目录，ZIP 根部就是 `manifest.json`。重启 HA 后继续上述第 2–6 步。

这是已纳入 HACS 默认目录的社区集成，HA 本身不内置；安装包与分发说明见下文。

## 同步与撤销

目录每 30 秒同步一次，单次返回全部已发布流，不受普通流列表每页 100 路限制。新增发布会自动建立实体；断流保留实体并标记不可用，恢复后继续使用原实体。实例 UUID 与发布选择保存在数据库中，改名、NVR / HA 重启及集成重载不会改变身份。备份数据库会同时备份这些配置；同时运行复制出的两个 NVR 时需要使用不同实例身份，不能把同一数据库副本当成两个独立实例接入同一 HA。

取消发布或关闭总开关后，集成在下一次同步时将实体标记不可用，并停止对应 HA 视频工作器。实体注册记录保留，可在 HA 中手动清理。重新发布同一流会恢复原实体。源流删除后，保留的发布条目会离线，需在发布选择中取消；该行为允许临时推流断开后使用相同 ID 恢复。

撤销集成入口不会使其他客户端持有的 RTSP 凭据失效；普通用户也仍受现有 NVR 账号权限约束。需要严格的流级隔离时，应同时配置媒体访问策略。

## 鉴权与播放 token

HTTP API 始终使用 NVR Basic 账号鉴权，写发布配置要求超级管理员。目录不返回上游地址、摄像头密码或 RTSP 账号密码。

如果设置了 `auth.playback_tokens`，每路发布流必须有对应 token；集成目录的 RTSP URL 会附带该流的播放 token，因此目录本身应按媒体凭据保护，不应分享或写入公开日志。没有对应 token 的条目标记为 `rtsp_unavailable`，不影响其他流同步。发布不会关闭或绕过已有鉴权。

## 快照与编码

优先验证 H.264 视频和 AAC 音频。已实际验证 H.265/HEVC + AAC 从 RTSP 经 HA 生成快照、HLS 和读取 MP4 录像，保留原始编码。HLS 声明 `hvc1`；终端仍需原生 HEVC 解码支持，不能保证所有浏览器播放。如需更广的终端兼容性，可发布设备的 H.264 子码流。当前不自动转码。

NVR 只对已发布的流截图。选用转码输出后，截图也使用该输出。默认先从内嵌引擎读取近期关键帧，再尝试 NVR 的 RTSP。可用 `source=keyframe` 或 `source=stream` 限定路径，支持与[摄像头截图](camera-guide.md)相同的尺寸参数。JPEG 最多缓存 3 秒。两条路径均需 FFmpeg，可在 PATH 或 `transcoding.ffmpeg_path` 中指定。NVR 未安装 FFmpeg 时，集成会改由 HA 的 Stream 功能从 RTSP 生成静态图。

## 排障与接口

- **无法连接**：检查 HA 到 NVR HTTP 端口是否可达，以及 NVR 用户是否启用。反向代理必须转发 `/api/integrations/home-assistant`。
- **配置成功但不可用**：确认已启用发布、选中该流、流在线，且播放 token 已配置。IPTV 等只有进入 lalmax 引擎后才能复用 RTSP。
- **缩略图正常但视频失败**：分别检查 HA 到 RTSP 端口的连通性、RTSP 账号、流 token 和编码；HTTP 登录成功不代表 RTSP 鉴权成功。
- **快照失败**：检查 NVR FFmpeg 及媒体引擎地址是否可达；快照端点返回 503 表示依赖缺失或当前取帧失败。NVR 无 FFmpeg 时 HA 应使用 Stream 静态图。
- **地址或密码变化**：在 HA 集成菜单选择重新配置；HTTP 凭据失效会触发重新认证。更换成另一个 NVR 实例会被拒绝，避免把旧实体错误绑定到新系统。

接口均需 NVR HTTP 鉴权：

| 方法 | 路径 | 用途 |
|---|---|---|
| GET / PUT | `/api/settings/home-assistant` | 发布设置；PUT 为完整替换，要求超级管理员 |
| PUT | `/api/integrations/home-assistant/streams/{stream_id}` | 单路选择，JSON 为 `{"enabled":true}` 或 `false`，要求超级管理员 |
| GET | `/api/integrations/home-assistant` | 已发布流目录、实例 UUID、快照能力 |
| GET | `/api/integrations/home-assistant/streams/{stream_id}/snapshot` | 已发布流 JPEG 快照 |

HACS 安装包与分发说明见下文。实现与联调进度见 [Issue #46](https://github.com/lalmax-pro/lalmax-nvr/issues/46)。


## 检测事件与自动化

每路发布流会增加一个原生“事件”实体，以及移动、人员、车辆检测二进制传感器。事件通过鉴权 SSE 实时推送；NVR 对每条事件重新检查发布清单和摄像头绑定，仅输出规范化类型与检测标签，不输出任意元数据、消息或文件路径。

AI webhook 和浏览器检测产生 `ai_detection`。入侵告警使用 `ai_intrusion`。移动标签和 MQTT 的 `motion` 动作都能触发移动传感器。检测依赖 NVR 已接入的检测器或 MQTT。

在 HA 的 **重新配置** 中添加独立标签，例如 `cat`、`dog`、`car`。每个 NVR 最多 32 项，每项最多 64 个 UTF-8 字节。集成会去掉首尾空格、转为小写并去重。`car` 可以同时触发车辆和汽车两个传感器。保持时间可设为 1 到 3600 整秒，默认 60 秒。每次匹配都重新计时。断线或撤销发布会清空状态。

可用 HA 原生事件实体触发器，也可监听 `lalmax_nvr_event`：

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

使用 `instance_id` 或 `config_entry_id` 区分不同 NVR 的同名流。其他字段包括 `stream_id`、`id`、`type`、`source`、`started_at` 和 `labels`。支持 `ai_detection`、`ai_intrusion`、`motion`、`mqtt_trigger`、`recorder_reconnected` 和 `health`。

[手机告警自动化示例](ha-notification.md)展示如何使用 `snapshot_url` 和 `playback_url`。签名链接有效期为一小时，持有者可在有效期内访问，避免公开分享。只有 NVR 已保存告警 JPEG 时才有截图。回放在点击时查找覆盖事件的已完成 MP4，最多提前 10 秒，从当前分段开头起算。分段尚未完成时可稍后重试。

反向代理需对 `/api/integrations/home-assistant/events` 关闭缓冲并允许长连接。首次连接只接收新事件。重连时 NVR 在最近 512 条持久化事件中查找遗漏项，按当前发布范围筛选。HA 通过独立的 `lalmax_nvr_event_replayed` 事件补发，附带 `replayed: true`。补发不会触发实时自动化或改变检测状态。长时间中断后请在 NVR 时间线核对更早的记录。


## 媒体浏览器中的录像

HA 中进入 **媒体 → lalmax-nvr recordings → NVR 实例 → 发布流**。录像按时间从新到旧排列，每页 100 条。选择 **Timeline**，按 HA 本地日期和小时浏览，也可从当天或当小时的 **Events** 进入事件回放。日历每页列出 30 天，也会列出没有录像的时段。播放器需支持 `#t=` 才能自动定位。离线后仍可查看已有的 MP4。

HA 使用临时签名地址代理播放，地址不包含 NVR 账号密码和文件路径。代理分块传输，支持 Range 和 HEAD，便于拖动进度。每次读取都在 NVR 重新检查发布状态和实际录制流归属；取消发布后，旧签名地址的新读取立即被拒绝，已经传输中的请求可能继续完成。删除或归档录像后不可播放。旧数据缺少流 ID 时，仅在摄像头 ID 等于发布流 ID 时兼容匹配。

已验证 H.264/AAC MP4。H.265 MP4 依赖播放终端支持；MJPEG 目录和裸流录像不作为视频片段提供。此功能只浏览已有录像，不自动转码。自动化可以使用媒体浏览器选择出的 media-source 片段标识播放录像。


## 录像控制和健康监控

使用配套的 NVR 和 HA 集成 0.7.0。发布流本身不会启动录像。用有操作权限的 NVR 账号，在 HA 中对在线摄像头执行以下动作。

```yaml
action: lalmax_nvr.recording
target:
  entity_id: camera.front_door
data:
  command: start
```

- `start` 请求手动连续录像，仍尊重 NVR 本地暂停设置。
- `stop` 取消手动请求。若原计划要求录像，录像仍会继续。撤销发布、关闭 HA 发布或重启 NVR 也会清除手动请求。
- `enable_plan` 和 `disable_plan` 只切换已有计划，保留模式和时间窗。摄像头离线时可在 NVR 中管理计划，或向 `POST /api/integrations/home-assistant/streams/{stream_id}/recording` 提交 `{"command":"stop"}` 取消手动请求。

NVR 设备显示可用存储空间。每个摄像头分别显示正在录像、录像异常、计划已启用。录像异常涵盖报错、重连和应录未录，主动暂停除外。数据缺失时显示未知或不可用。状态来自调度器和录像任务，无法证明文件可解码。

## 语音对讲

1. 使用 HA 管理员和有操作权限的 NVR 账号。通过 HTTPS 或本机回环地址访问 HA。确保反向代理允许 WebSocket 升级。
2. 在 HA 仪表盘资源中添加 JavaScript 模块 `/lalmax_nvr/talk-card.js`。
3. 将下列卡片添加到仪表盘。用已发布的 GB28181 或小米摄像头替换示例实体。

```yaml
type: custom:lalmax-talk-card
entity: camera.front_door
```

打开直播声音收听，点击 **开始对讲** 并授权麦克风。点击 **结束对讲**、切换到后台或移除卡片即可停止。每次连接最长 5 分钟。GB28181 使用 UDP 和 PCMA，小米根据设备使用 PCM、PCMA 或 Opus。Opus 需要浏览器支持 WebCodecs。仅获得云台权限的账号不能对讲。

## 云台控制

在 NVR **设置 → Home Assistant** 中，展开已选流的云台授权，勾选启用的普通账号并保存。授权仅允许该账号通过 HA 控制此流的云台和查询预置位。默认只有超级管理员能操作。撤销后下一条命令即生效。ONVIF、GB28181 和小米摄像头会显示方向、变焦及停止按钮，实际支持的动作取决于设备。

动作 `lalmax_nvr.ptz` 以摄像头实体为目标，支持 `mode`（`continuous`、`relative`、`absolute`、`stop`、`goto_preset`）、归一化的 `pan` / `tilt` / `zoom`、可选 `preset_token`，以及 0.1–5 秒的 `duration`（默认 0.5 秒）。绝对位置的 zoom 范围为 0–1。`lalmax_nvr.ptz_presets` 通过动作响应返回 ONVIF 预置位。GB28181 只接受单轴连续移动及停止，不接受相对、绝对或预置位动作。

NVR 会自动停止连续移动。若连接中断或撤销发布，NVR 仍会尝试停止已选设备。请留意网络或设备故障导致的停止失败。参见 [TP-Link 真机验证](https://github.com/lalmax-pro/lalmax-nvr/issues/46#issuecomment-7270666903)。


## 可选 WebRTC 低延迟播放

H.265 WebRTC 增强在 V1.0.2 之后加入，需要包含该改动的 NVR 版本。

在 HA 集成的“重新配置”中启用低延迟选项。在线 H.264 和 H.265/HEVC 发布流会同时提供 WebRTC 和 HLS，由 HA 播放器选择路径。默认关闭，可随时重新配置关闭。H.265 WebRTC 需要终端支持 HEVC 协商和解码；不包含源编码的 offer 会被明确拒绝，可关闭低延迟选项使用 HLS，或改用 H.264 子码流。需要保留 AAC 时使用 HLS。WHEP 无法原样发送 AAC。内嵌 NVR 开启[音频兼容转码](configuration.md#63-音频兼容转码)且客户端提供 Opus 时可输出 Opus，实际表现需用目标 HA 客户端验证。

HA 通过 NVR 鉴权接口完成 WHEP 协商。视频通过 ICE 直连或 TURN 中继传输。集成 0.6.3 起，如果 HA 配置了 TURN，初始 offer 尚未结束候选收集且不含中继候选，集成会等待最多 2 秒，将客户端随后发来的首个有效 UDP 中继候选写入对应的媒体段，再向 NVR 提交一次 offer。超时则按原 offer 协商。未配置 TURN 时不增加等待。

[公网测试](home-assistant-testing.md#issue-236)使用本地 NAT 和云端接收器，已验证 H.264、H.265 收包及解码。测试在内嵌引擎的 `lalmax.conf.json` 中启用 `lalmax.rtc_config.ice_udp_mux_port`，将 `ice_tcp_mux_port` 设为 `0`，并在 `ice_host_nat_to_ips` 中填写中继实际看到的 NVR 公网出口。请核对部署环境的 UDP 可达性。关闭 TCP 复用会影响依赖 ICE/TCP 的客户端。

如已有 TURN 服务，可在 HA 的 `configuration.yaml` 中配置并重启 HA（替换地址和凭据，不要把凭据提交到仓库）：

```yaml
web_rtc:
  ice_servers:
    - url: ["turn:turn.example.com:3478?transport=udp"]
      username: "your-turn-user"
      credential: "your-turn-password"
```

关闭播放器、卸载集成或撤回发布会清理会话。撤回发布后，已经签发的清理令牌只能删除原会话，不能再创建播放。令牌绑定流、实例及引擎来源，24 小时过期，NVR 重启后失效；异常退出时还依赖引擎的超时清理。


## 最终展示

初始展示使用 NVR V1.0.2、HA 集成 0.6.1 与隔离 HA 2026.10.2；双路实时预览图更新为包含 H.265 WebRTC 增强的 NVR 源码构建。视频是合成测试输入，云台通过 ONVIF/GB28181 协议测试端验证。以下均为实际应用截图。

![HA 中的 H.264 与 H.265 双路预览](../images/home-assistant/live.png)

[事件联动与云台](../images/home-assistant/events-ptz.png) · [HEVC 录像播放](../images/home-assistant/recording.png) · [NVR 发布设置](../images/home-assistant/publication.png)

发版验证：[完整构建及 7 个附件](https://github.com/lalmax-pro/lalmax-nvr/actions/runs/39884373628)、[重复发布事件跳过构建](https://github.com/lalmax-pro/lalmax-nvr/actions/runs/39884376124)、[三种 Docker 架构的正式二进制与 FFmpeg 运行](https://github.com/lalmax-pro/lalmax-nvr/actions/runs/39886532867)。GHCR 包已公开。已用空 Docker 凭据配置实际验证匿名 `docker pull ghcr.io/lalmax-pro/lalmax-nvr:1.0.2`，并运行下载的容器确认版本。

## HACS 安装包与分发

仓库已纳入 HACS 默认目录（[收录申请](https://github.com/hacs/default/pull/12704)），符合 HACS 单集成目录结构，提供 `hacs.json`，声明已验证的最低 HA 2026.10.2。集成版本在 `manifest.json` 中独立维护，不与 NVR 二进制版本号绑定。品牌资源随集成的 `brand/` 目录分发。

HA 专项 CI 在检查通过后生成 `lalmax_nvr.zip` 构建产物；NVR tag 发版也会附带此包。手动打包：

```sh
python scripts/package_home_assistant.py --output /tmp/lalmax_nvr.zip
```

如采用独立 HA 分发仓库，可增加 `--export-dir /tmp/lalmax-nvr-home-assistant`（新目录），导出集成、HACS 元数据、安装说明与许可证，不包含测试状态或 NVR 二进制，不会自动创建或发布仓库。这样可以避免 NVR 版本号干扰 HA 更新。

继续使用本主仓库分发。在 HACS 中搜索 **lalmax-nvr**，打开并下载最新稳定版，重启 HA 后在“设置 → 设备与服务”中添加 **lalmax-nvr**。使用 **V1.0.1 或更新版本**；V1.0.0 尚未包含本集成。

**自定义仓库备用方式：** 如果 HACS 目录中暂时搜索不到 **lalmax-nvr**，打开 **⋮ → Custom repositories**，添加 `https://github.com/lalmax-pro/lalmax-nvr`，类型选择 **Integration**。打开仓库下载后重启 HA，再按上述步骤配置集成。

已在 HACS 2.0.5 / HA 2026.10.2 中实际通过界面首次安装 **V1.0.2**；另一套隔离 HA 从 **v1.0.1-rc.1** 通过 HACS 升级到 **V1.0.2**，24 个实体的 entity_id、unique_id 和配置项 ID 均保留。两个标签的集成版本均为 0.6.1，此次验证的是仓库 Release 升级路径。测试预先配置 HACS 的 GitHub 身份，未覆盖交互式 GitHub 设备授权。安装后已联调实时媒体、缩略图、事件、录像及协议模拟云台。

退出测试版时，关闭仓库的 beta 开关实体；必要时在 **Redownload → Need a different version?** 中选择稳定版。下载更新后重启 HA。HACS 2.x 显示仓库 README，`info.md` 不会替代它。

参考：[HACS 集成结构](https://www.hacs.dev/docs/publish/integration/)、[仓库元数据](https://www.hacs.dev/docs/publish/start/#hacsjson)。
