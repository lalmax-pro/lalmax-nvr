# P1.1.2：GB28181 BYE 超时恢复

基线：`756cdd926d3e793992daaf624233bd7b0bbe6d03`。此前实机复测中，正常 Stop 收到了设备的 BYE 200，随后 5 秒无 RTP，设备仍在线。异常测试中，NVR 约 5 秒返回 HTTP 500；媒体随后因不活动退出，但通道仍报 `is_playing=true`。两者是不同的测试，不把“RTP 已静默”当作“远端 Dialog 已关闭”。

## 根因与锁边界

```mermaid
flowchart LR
  S["StopPlay：持设备 playMutex"] --> B["sendPlayBye：同步等待最多约 5 秒"]
  B -->|"2xx / 481"| F["finishPlay：持流 cleanupMu"]
  B -->|"超时 / 传输错误"| E["提前返回，未清理 Dialog"]
  F --> R["按 SessionID 停止 RTP 并移除会话"]
  E --> P["RTP 自行超时，但旧 map 项仍表现为播放中"]
```

异常路径发生在 `finishPlay` 之前，所以单独改列表展示不能解决问题。现在 `playMutex` 继续串行化同设备的前台 Play/Stop，最多覆盖 Stop 的前台等待；后台 SIP 等待和退避不持这把锁。`cleanupMu` 串行化同一会话的媒体关闭、Dialog 结束和过期回收；媒体引擎按准确的 SessionID 同步释放 listener、接收连接及其 publisher。收到 BYE/最终响应后，先核对 Dialog 标识，再以 map 内的会话指针验证 generation；旧请求不能释放新 receiver 或移除新 map 项。已有 P1.1.1 的窄范围设备主动 BYE 兼容规则保留，仍需匹配原 Call-ID、设备/通道方向及任何提供的 tags。

```mermaid
stateDiagram-v2
  [*] --> playing
  playing --> stop_pending: Stop，关闭本节点媒体会话并发送 BYE
  stop_pending --> stopped: 有效 2xx / 481 或匹配的 incoming BYE，且 RTP 已释放
  stop_pending --> cleanup_pending: 前台超时或事务失败
  cleanup_pending --> stopped: 后台确认，或媒体重试成功
  cleanup_pending --> cleanup_failed: 确认 / 本地释放重试耗尽
  cleanup_failed --> stopped: TTL 内收到有效确认且 RTP 已释放
  cleanup_failed --> [*]: TTL 到期，仅回收本地记录
```

`stop_pending` 起即不再报告 `is_playing=true`。媒体引擎确认释放（含该 SessionID 已不存在）后，`media_active=false`，不再被前一帧采样覆盖。如果引擎控制接口报错，仍然报告 `media_stopped=false`，继续按原 SessionID 有界尝试；不会误报释放成功或操作其他通道。TTL 到期前最后尝试一次本地释放；到期不等于收到 SIP 确认。lalmax 会拒绝为同一个流重复创建接收器，不能用第二个 receiver 覆盖仍存活的旧 receiver。Stop 不改设备在线状态，也不删除 Camera/Recorder 配置或录像。

## BYE 事务

核对 sipgo v1.6.0：`Client.Do` 在返回时终止事务；UDP 非 INVITE 客户端事务已经按 Timer E 重传，并由 Timer F（默认 32 秒）界定。HTTP 先在约 5 秒即返回；不取消仍存活的 SIP 事务。若首个事务结束但没有远端确认，等待 1 秒后仅补发一个新的 BYE，同 Dialog、递增 CSeq、新 Via branch。INFO 消耗同一 Dialog 的本地方向 CSeq；重试不会复用之前的号码。每个事务以 Timer F 加 1 秒为最后保护，失败记录额外保留一个 Timer F（默认 32 秒）。参数给栈自身的重传留足时间，且让应用重试以及记录保留都有硬上限。媒体控制失败时，单次引擎调用另有 5 秒上限。

有效 2xx 或 481 可确认远端不存在该 Dialog；408、网络错误和没有响应都不是远端证据。收到延迟最终响应时，先走正常事务；事务已结束的响应则通过 sipgo 的 unhandled-response 回调，只接受已发出的 BYE 的 Call-ID、方向 tags、CSeq 和 Via branch 均匹配的最终响应。TTL 后不再接受旧响应。应用刻意区分“本地终止”和“设备已确认”，参见 [RFC 3261 §12.2.1.1](https://www.rfc-editor.org/rfc/rfc3261.html#section-12.2.1.1)、[§15.1.1](https://www.rfc-editor.org/rfc/rfc3261.html#section-15.1.1)、[§17.1.2](https://www.rfc-editor.org/rfc/rfc3261.html#section-17.1.2)。

## API 和页面

- 正常 Stop：HTTP 200，保留 `{"status":"ok"}`。重复 Stop 在仍有待清理会话时返回当前状态，不额外发 BYE。没有已追踪会话时仍按原 API 幂等处理。
- 超时 Stop：保留 HTTP 500，响应如下。同通道在保留期内尝试 Play 或 Playback 时返回 409 和相同状态结构。
- 重试耗尽：`error=gb28181_cleanup_failed`、`state=cleanup_failed`、`retryable=false`。接收器是否已关闭和 Dialog 是否确认分别报告。
- 设备列表补充 `stop_state`、`cleanup_pending`、`dialog_closed`。无记录的空闲通道不作为远端确认的依据。两个设备页面显示停止中、待清理或失败；保留原有录像控制。

```json
{
  "error": "gb28181_cleanup_pending",
  "state": "cleanup_pending",
  "media_stopped": true,
  "dialog_closed": false,
  "retryable": true
}
```

## 验证证据

- `TestStopPlayPendingLateConfirmation`：首个 BYE 发出前目标 receiver 已关闭；假时钟推进前台超时，验证 `is_playing=false`、`media_active=false`、设备仍在线、同设备另一个通道未受影响、Play 冲突、重复 Stop。覆盖事务内及事务结束后的迟到 200/481、拒绝不匹配的 tag、重试生成新 CSeq/branch。
- `TestStopPlayRetryExhaustionAndTombstoneExpiry`：推进事务超时及 TTL；验证 408 不作为确认、有界重试、可观察的失败及最终回收。
- `TestLateByeWhileReplacementInviteIsInFlight` 和 `TestConcurrentByeAndStopCloseReceiverOnce`：旧响应在新 INVITE 前后均不会结束新会话；并发主动 BYE / Stop 不重复释放。
- `TestPlayFullDialogLifecycle`、`TestGB28181StopExpiredRTPReceiverAllowsReinvite`：正常 200、媒体已超时/已不存在的恢复路径。已有 receiver 故障回归确认保留清理状态且不重复发送已确认的 BYE；`TestStopPlayServiceShutdownCancelsPendingRecovery` 覆盖服务关闭。
- `TestIssue74GB28181StopPlayFailure` 检查 HTTP 错误 JSON 与 Play 409；前端生命周期测试检查停止后标签、按钮与录像状态。

本提交的真实设备正常流程和异常恢复均为 `NOT_TESTED`；本轮不启动隔离实例，不覆盖运行服务。

### 验收矩阵

Go 全量覆盖采用两组运行：宿主机运行除 `cmd/lalmax-nvr` 之外的所有包；`cmd/lalmax-nvr` 在独立网络命名空间通过（宿主的在用 NVR 占用该测试默认的 UDP 4888）。没有停止或修改宿主服务。frontend：45 个测试文件，472 项；生产构建通过。附带运行 lalmax 的 RTP publisher 测试。

```text
BASELINE=PASS
NORMAL_PLAY_STOP_REGRESSION=PASS
BYE_TIMEOUT_MEDIA_GATE_CLOSED=PASS
BYE_TIMEOUT_RTP_RECEIVER_CLOSED=PASS
BYE_TIMEOUT_IS_PLAYING_FALSE=PASS
BYE_TIMEOUT_DIALOG_TOMBSTONE=PASS
BOUNDED_BYE_RETRY=PASS
LATE_200_HANDLED=PASS
LATE_481_HANDLED=PASS
OLD_GENERATION_CANNOT_DELETE_NEW_STREAM=PASS
PLAY_BLOCKED_WHILE_CLEANUP_PENDING=PASS
MULTI_CHANNEL_ISOLATION=PASS
STOP_IDEMPOTENT=PASS
RACE_TEST=PASS
GO_TEST=PASS
FRONTEND_TEST=PASS
FRONTEND_BUILD=PASS
REAL_DEVICE_TIMEOUT_RECOVERY=NOT_TESTED
REAL_DEVICE_NORMAL_PLAY_STOP=NOT_TESTED
MERGE_READY=YES
```
