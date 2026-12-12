# #259：录像归属、时钟与验收边界

以 [#259](https://github.com/lalmax-pro/lalmax-nvr/issues/259) 为清单。v4 媒体矩阵不是本项验收的替代品。

## 部署注意事项

- 启动时新增 stream_bindings.binding_revision 和 recordings.source_snapshot。历史行没有快照，不能倒推历史归属。先备份库，在目标数据库副本验证升级。绑定命令使用同次读取的流名与版本做事务条件检查；旧接口只传流名的调用不自动获得跨请求的版本保证。
- 同一存储管理器下，内嵌、外置拉流和 H.264/H.265 写入者按实际流竞争原件写入权。新代开始接收后旧代只能收尾，不能释放新代。该机制不是跨进程分布式锁。录像 ID 仍沿用原有索引意图与重放逻辑。
- 新 MP4 原件保存会话、代次、绑定版本、用途、路径、时间来源、轨道配置指纹和末帧估算标记。文件保留实际配置。视频以最终视频样本表为检索时长，纯音频用音轨时长。内嵌组以关键帧进入订阅回调时的本地时间为映射锚点，其他入口沿用各自的接收或处理时钟，不声称是设备 UTC。没有可信源时钟时仍有采集时钟兼容路径。
- 媒体组优先匹配 live 应用及旧式无 app 组。WebSocket 先取独立直播队列，直连无组时兼容原有 hub。flow 的 media_ready 表示已看到可起播的媒体，不是客户端解码确认；first_indexed 表示本代首次写索引成功。重启和日志补写后以 DB 为准。
- JT 同通道直播和终端历史回放互斥，切换前应结束上一用途。内嵌回放返回 jt-playback- 前缀的流名，调用方必须使用返回值，不得自行拼 SIM。该前缀不参与录像任务。外置未接入用途隔离时拒发回放命令。UDP 旧包迟到、外部白名单和终端停流行为须在隔离环境验收。
- 合并按连续区间分组，时间容差 1 ms。重连、缺口、不同来源/代次、配置或锁定状态会阻止合并。MP4 复读样本表成功后才替换；MJPEG 先硬链接，事务成功后只删已保留的文件，不支持硬链接时保留原件并报告失败。

## 内嵌队列边界

- 入队时记录写入开关。停录标记排在已接收的消息之后，预留一个控制位置，不依赖下一帧触发封段。停录请求返回不代表文件已发布；仍以索引结果为准。重新启用只允许回填尚未写入的预录数据。
- 直播与录像各自标记丢包后的第一条消息。丢包前排队的关键帧不能解除丢包后的等待。直播单独丢包不切录像；录像溢出时，运行状态报告 queue_overflow，有后续恢复段时在其 gap_reason 留痕，合并保留首段缺口及重连时间。若之后没有可发布的片段，不制造空录像。
- v5 脚本用受限容量队列验证以上边界，另测 MP4 合并后再滚动追加及 MJPEG 合并。外置协议长跑不经过内嵌订阅队列，不能替代这些测试。

## 本机复验

1. 运行 bash scripts/unix/verify-recording-v5.sh 和 bash scripts/unix/verify-recording-v4.sh。任何跳过、缺少通过记录或非零退出均不算通过。JT 样本用本机 TCP、模拟终端、lal 转封装、真实 lalmax 组、GroupWriter 和 SQLite；核对 50 帧、2 秒、双轨解码及 16000 字节 G.711A。48 kHz 单声道 AAC 用样本时钟夹具，不是音质验证。
2. 运行 go test -count=1 ./... github.com/q191201771/lalmax/jt1078 和 go vet ./...。引擎目录提交干净后运行 bash scripts/unix/verify-engine-matrix.sh <旧版工作树>。
3. 运行 python3 -u scripts/unix/soak-recording-v4.py 86400（沿用文件名）。三路均需从 SQLite 按摄像头和流查回每段，检查版本、配置指纹、帧数、起止、时长和连续性，再删除测试行和对应临时媒体。视频步长 40 ms，首尾音画差各不超过 120 ms，累计差不超过 80 ms，索引时长和连续性误差不超过 1 ms。该测试不涵盖主动断网；中断恢复仍需单独观测首个可用关键帧至开写不超过 2 秒。

## 本轮验收边界

真实终端、现场摄像头、生产数据库副本、实际移动网络和物理断电不作为本轮软件验收前提，未测不计通过。旧版本长跑仅作对照。

## 按 Issue 的 11 条验收项复核

下表列出可复跑的本地证据。用例名称省略 Test 前缀。v4 和 v5 存在交集，不能把两者相加当成独立场景总数。

| 条目 | 本地验证入口 | 判断标准 |
| --- | --- | --- |
| 1.1 绑定和迁移 | CameraStreamExclusiveConcurrentClaim、CameraStreamConditionalUnbindDoesNotUndoRebind、LegacyBatchAtomicReplay、WebDAVConcurrentBinding | 冲突、旧写入和批量失败不能改变已提交的归属 |
| 1.2 扫描和重试 | Issue259AuditMissedABA、Issue259SchedulerOwnerABA、BindingReconcilerUsesLatestCommittedStream | 流名相同也比较持久版本；旧会话不能在新版本下另起段 |
| 1.3 归档与补写 | ArchiveRuntimeSerializesIndexPublication、RecordingIntentReplaysExactMetadata、RecordingIntentRejectsStalePayloadAndConcurrentReplay | 提交时读取归档状态，重放不重复 |
| 2.1 写入权 | Issue259StreamLease、Issue259SchedulerStaleScan、Issue259LatePublisherStop、Issue259JTBurst、AdaptiveRTSPTransitionsUseWholeGOPs | 扫描期间替换的实例不能被旧扫描停止；计划和事件重叠仍为同一写入者 |
| 2.2 直播与用途 | Issue259LiveWhileIndexBlocked、Issue259LiveLossIndependent、Issue259ExclusivePurpose、Issue259ExternalPlaybackFailsClosed | 慢索引不阻塞直播；缺少可靠隔离时拒绝回放，不承诺同通道并发 |
| 3.1 视频 | GroupTimingRemuxDecodesRealVideoAndAAC、Issue259HEVCAccessUnit、Issue259AdapterOverflowAndWrap | 组和帧订阅分别写入；逐帧比较显示顺序、保留完整 AU 和有符号 CTS |
| 3.2 音频 | Issue259FrameAudioClocks、Issue259AudioGapRecovery、StrictAudioAdmission、PullGateRequiredAudio | AAC 累计时钟、两种 G.711、可变 Opus；恢复包不能抹掉断音缺口 |
| 3.3 时间和索引 | Issue259JTBurst、Issue259BurstSnapshot、Issue259PrerollAndWrap、TestLiveExternalV4（单独运行） | 模拟 JT TCP 终端、SQLite 计划与调度，在线列表和写入开关使用测试适配器；24 小时结果单列 |
| 4.1 替换与回放 | MergeHour_AppendsPendingToBucket、Issue259MergeGap、Issue259MergeLockRollback、MergeAndAppendPreserveRealBFramesAndAAC、DownloadRecording_Success、LockRecording_BlocksDelete | 首段缺口和末段估算标记分别保留；替换失败保留原件 |
| 5.1 外置 | verify-engine-matrix.sh、下方控制面测试 | 独立进程、分版本实测，旧版不支持的组合必须明确拒绝 |
| 5.2 G.726 | G726RTSPArchive、LalmaxG726Relay、G726ContinuousVOD、JTPrivateAudio、GBPrivateAudio | 包归档保存在原件内，不依赖分离旁文件；网页回放不能替代原件验证 |

### 会话与时钟的边界

- 摄像头加载与对账读取 binding_revision；该值不从普通 JSON/YAML 设置写回。帧订阅在第一个队列前标记接收时刻，任一缓冲满时把缺口传给后续帧。source_snapshot 中 video_clock 和 audio_clock 的 timebase_hz 是记录时间基（MP4 为 mdhd，G.726 包用采样时钟），不是声称设备时钟准确；没有有效样本的轨道 valid 为 false。
- 用 python3 -u scripts/unix/soak-recording-v4.py --control 启动独立回环引擎。再设 V4_ENGINE_ROOT 为旧工作树路径重复一次。脚本启动 RTMP 源，等待真实拉流读到数据，依次停止、重建、模拟迟到清理并最终核对停流。只有 TestExternalRelayControl 明确 PASS 才计入。此用例不是 24 小时长跑。
- 摄像头自动清理只对已取得会话标识的 lalmax 拉流操作。RTMPPULL 和 RTSPPULL 使用组锁内按会话匹配的 kick_session，失败不降级为按名停止。其他标识无法证明可原子停止，lalmax 适配器返回错误并保留拉流，需手动确认和回收。显式管理删除不等同于自动回收。
- 每轮长跑要看三个子测试的终态和外层退出码。进程仍存活不代表三路均正常；任何一路已报错都不能判为通过。

### 联合回归（包含在 v5 脚本中）

- Issue259JTHTTP 使用真实内嵌引擎、计划调度、SQLite 和认证 HTTP 路由。模拟终端直接向允许列表中的 TCP 入口发送 H.264/G.711A。分别验证活动和归档检索的 camera_id、stream_id、总数，锁定后拒删，从片段开始后 200 ms 查询归档时间轴、播放列表和导出，FFmpeg 通过 HTTP 下载、HLS 与导出地址分别双轨解码。Issue259WindowOverlap 检查半开区间交集查询及与普通列表的缓存隔离。没有直接注入录像行，不包含 JT808 注册或浏览器 UI。
- Issue259UDPBoundary、Issue259UDPReuse 覆盖分片丢失、乱序、重复、序号回绕和用途切换。UDP 按源地址端口与 SIM 通道绑定用途；复用同一端点切换用途前须静默一个 UDP 空闲周期（默认 15 秒），否则持续拒收，或换源端口。过期后协议没有会话号，不能识别任意延迟的旧包。此策略不负责重传。
- Issue259DualPlanRebind 用 SQLite 双计划和模拟媒体组，验证 C 从 A 转到 B 时两任务换代、事件接替和观看不中断。Issue259SustainedPressure 暂停录像消费，两个观看者接收 3001 帧，核验录像丢失计数和缺口后的 IDR 恢复。120 秒是媒体时长，不是物理慢盘实测。
- Issue259RollingJPEGIsolation 验证滚动 MJPEG 合并不会跨越九分钟空档，也不会合并有快照和无快照的两段。后续连续段仍可合并，原件保留到索引事务成功。
- Issue259GrantLifetime、Issue259UDPGrantABA 验证 JT808 撤销后重新授权产生新代次，即使中间没有回放媒体到达也拒绝旧端点的迟到包。刷新未撤销的授权不换代。复用原端点重新授权同样需要静默一个空闲周期或更换源端口；不保证识别过期后或首次看到的端点所发旧包。
- 前端另在 web 目录执行 `npm test -- recording-scope`：组件测试模拟归档摄像头、时间轴打点导出和连续播放，检查实际请求参数。摄像头视图保留历史绑定，指定流时列表、时间轴、播放和导出统一过滤。此测试使用模拟 API 和 HLS 播放器，不替代上面的 HTTP 双轨解码测试。
