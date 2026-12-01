# GB28181 P1.1.1 审查修复与验证

- 修复分支：`fix/gb28181-lifecycle-consistency`；本轮从 `9e443a15d81059c09167c16e57c12955ec3af907` 追加。
- `origin/main` 与 merge-base 均为 `063d0571c41d58e0d0bfa62ce8661058ce3ace3f`。原主工作区有诊断改动，本轮只使用已存在的修复分支工作树。
- `MERGE_READY=NO`：没有项目方设备主动 BYE 的原始报文可核对；真机 Play/Stop 和二次点播均未执行。未部署或合并。

## 权限

59 个已注册路由中，43 个需要 `RequireOperatePermission()`（42 个写操作和 1 个 WebSocket），16 个保留读权限。新增保护 13 个嵌套写入口。测试通过入口路由检查 `RoleUser`、`RoleSuperAdmin`、默认单用户三种模式，并用 `chi.Walk` 确保清单与注册路由一一对应。对无 SIP 服务、空测试库、空请求体，表中的业务状态是管理员和默认单用户的实际预期；普通账号访问受控路由得到 403，访问其余路由得到同样的业务状态。

`POST /record_info` 用 POST 传查询条件，发出 SIP 录像目录查询，但不修改设备或配置；保留读权限。通道 GET 查询同样不发出设置命令。WebSocket 对讲会控制设备，保留原有操作权限。树外的 `PUT /api/settings/gb28181` 本来就受操作权限保护，本轮不改动。

以下路径相对于 `/api/gb28181`。

| 方法 | 路径 | 权限 | 无设备测试业务状态 |
|---|---|---|---|
| GET | `/devices` | 只读 | 200 |
| DELETE | `/devices/{deviceID}` | 操作权限 | 503 |
| POST | `/play` | 操作权限 | 503 |
| POST | `/stop` | 操作权限 | 503 |
| POST | `/record_info` | 只读 | 503 |
| POST | `/playback` | 操作权限 | 503 |
| POST | `/playback/speed` | 操作权限 | 503 |
| POST | `/playback/seek` | 操作权限 | 503 |
| POST | `/playback/pause` | 操作权限 | 503 |
| POST | `/playback/resume` | 操作权限 | 503 |
| GET | `/platforms` | 只读 | 200 |
| POST | `/platforms` | 操作权限 | 503 |
| DELETE | `/platforms` | 操作权限 | 503 |
| POST | `/broadcast/start` | 操作权限 | 503 |
| POST | `/broadcast/stop` | 操作权限 | 503 |
| GET | `/talk/ws` | 操作权限 | 503 |
| POST | `/talk/start` | 操作权限 | 503 |
| POST | `/talk/stop` | 操作权限 | 503 |
| GET | `/alarms` | 只读 | 200 |
| GET | `/platform/events` | 只读 | 200 |
| GET | `/platform/status` | 只读 | 200 |
| POST | `/download/start` | 操作权限 | 503 |
| POST | `/download/batch` | 操作权限 | 503 |
| POST | `/download/stop` | 操作权限 | 503 |
| GET | `/downloads` | 只读 | 200 |
| GET | `/regions/tree` | 只读 | 200 |
| GET | `/regions/candidates` | 只读 | 200 |
| GET | `/regions/description` | 只读 | 400 |
| POST | `/regions` | 操作权限 | 400 |
| PUT | `/regions/{id}` | 操作权限 | 404 |
| DELETE | `/regions/{id}` | 操作权限 | 404 |
| POST | `/regions/sync` | 操作权限 | 200 |
| POST | `/regions/by-civil-code` | 操作权限 | 400 |
| GET | `/groups/tree` | 只读 | 200 |
| POST | `/groups` | 操作权限 | 400 |
| PUT | `/groups/{id}` | 操作权限 | 404 |
| DELETE | `/groups/{id}` | 操作权限 | 404 |
| GET | `/catalog/channels` | 只读 | 200 |
| POST | `/channels/region` | 操作权限 | 400 |
| DELETE | `/channels/region` | 操作权限 | 400 |
| POST | `/channels/group` | 操作权限 | 400 |
| DELETE | `/channels/group` | 操作权限 | 400 |
| POST | `/devices/{deviceID}/channels/{channelID}/ptz` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/ptz/position` | 操作权限 | 503 |
| GET | `/devices/{deviceID}/channels/{channelID}/ptz/position` | 只读 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/preset/{presetID}` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/preset/{presetID}/call` | 操作权限 | 503 |
| DELETE | `/devices/{deviceID}/channels/{channelID}/preset/{presetID}` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/cruise/point` | 操作权限 | 503 |
| DELETE | `/devices/{deviceID}/channels/{channelID}/cruise/point` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/cruise/{cruiseID}/start` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/cruise/{cruiseID}/stop` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/snapshot` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/reset` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/record` | 操作权限 | 503 |
| POST | `/devices/{deviceID}/channels/{channelID}/home-position` | 操作权限 | 503 |
| GET | `/devices/{deviceID}/channels/{channelID}/info` | 只读 | 503 |
| GET | `/devices/{deviceID}/channels/{channelID}/status` | 只读 | 503 |
| GET | `/devices/{deviceID}/channels/{channelID}/config` | 只读 | 503 |

## TypeScript 基线差异

使用 `git archive <revision> web` 导出原始基线与修复分支的独立副本，两侧复用同一套已安装依赖；`package-lock.json` 与临时检查配置逐字节一致。Node v24.22.2、npm 11.19.1、svelte-check 4.7.8、TypeScript 5.9.3。两侧都只在临时配置中补足 Vite 的 `$lib/*` 映射，保留原有检查选项，未修改仓库前端配置、未屏蔽诊断。

两侧以 `CI=1` 运行同一个 `svelte-check --tsconfig ./jsconfig.audit.json --output machine-verbose`。原始报告均为 **212 个错误、4 个警告**。比较去掉两个副本的绝对路径前缀后的文件、严重度、诊断代码和完整消息，再用源文件行映射与列匹配：212 条命中不变源码行，其余 4 条未提供位置（工具行号为 0），内容一致。新增 0，移除 0。全站检查本身仍不通过；先前报告的 180 并非本次同环境审计结果。

证据附件包含两份原始日志、版本与哈希、临时配置以及可逐行核对的 `typecheck-diff.csv` 和 JSON 同版。分支本轮未改动前端文件，检查的前端树与最终交付一致。

## CameraManager 停止状态

- 运行时配置和 DB-only Camera 分开识别。DB-only 按持久化显式 StreamID、唯一的旧绑定、Camera ID 的顺序解析；无显式 ID 且多个绑定、DB 读取失败或 extras 无法解析，均返回错误而不猜测流。
- 对确认的 Camera，独立清理本地 Recorder、GroupWriter 订阅、对应流的 TaskManager 录像任务和非 GB28181 relay pull；不存在的子资源不算失败；relay 缺失仅按媒体 API 的组/会话错误码判定，HTTP 404 等请求失败仍返回错误。GB28181 的 SIP/RTP 仍由 GB28181 模块管理，停止录像不关 RTP 或 relay。
- 真实错误由 `errors.Join` 返回；独立清理不会因另一个步骤失败而跳过。Recorder 停止失败时保持引用，可重试。TaskManager 对缺失任务本来就返回 nil；测试将真实帧订阅关闭和任务移出管理器都作为验收条件，任务停止错误另在 TaskManager 侧注入验证。
- 回归：runtime Recorder、有/无 Task、DB-only 显式及旧绑定、有/无 Task、GB28181（含有任务并且没有本地 Recorder）、未知 Camera、重复 Stop、失败重试及有歧义的 DB-only 绑定。

## SIP BYE 回归与真机缺口

`internal/gb28181/testdata/device-bye-synthetic.sip` 是手工合成的 SIP 文本，不是从设备抓包中提取。按 [RFC 3261 §12.2.1.1](https://www.rfc-editor.org/rfc/rfc3261#section-12.2.1.1) 模拟设备通道为 From、平台为 To，并使用与平台发起 INVITE 相反的 tag 方向。测试走实际 SIP parser 与 handler；覆盖 Call-ID/参与方/tag 不匹配、缺单/双 tag 的歧义拒绝、同设备两路、迟到 BYE、BYE 与 StopPlay 并发，以及清理失败后重试且不再发 BYE。既有的明确身份旧设备兼容路径保留。

现有 P1.2.3 的 PCAP/PCAPNG 被其结果清单标注为 synthetic，不能作为 EasyGBD 真实来源。真机缺口需要一份设备先发出 BYE 的脱敏报文及对应 INVITE/200 OK（保留 From/To URI 用户的角色、tag 相对方向及同一 Call-ID）；随后按 [真机复测步骤](lifecycle-retest.md) 验证 Play → Stop → 在线 → 第二次 Play（新 Call-ID、SessionID）→ Stop，不删除设备、Camera 记录或录像。
