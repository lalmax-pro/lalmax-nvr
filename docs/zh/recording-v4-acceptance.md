# 录像 v4：实现边界与复验

验收以目标架构 v4 七章为准。旧评审里暂不切换外置选路的决定仅描述上一阶段。下文的本机实验不代表特定设备、远端 lalmax 或浏览器已通过。

## 部署前先读

- 仅外置 `media.mode: http` 的流任务改变默认取源。未配置 `media.recording_route` 等同 `auto`：RTMP → HTTP-FLV → HTTP-fMP4 顺序尝试。可固定为 `rtmp`、`flv`、`fmp4`。不自动回退 RTSP。原先只开放 RTSP 的站点以及外置 adaptive、特殊源时钟任务必须先验证并显式配置 `rtsp`，否则可能停录。直接设备 RTSP 不经该选路。
- **升级前逐路核对**：相机启用音频时，默认按 `required` 处理，包含内嵌组、外置任务、直连 RTSP 和旧 ONVIF 委托。没有实际音频样本的段不发布。已确认无音轨的摄像头应关闭该摄像头的音频；若业务允许有声源降为视频，可以显式配置全局 `media.recording_audio: allow_video_only`。这不是根据超时判定“原生无声”。未核实旧站点音频前不要直接上线，否则可能停录。
- RTSP 区分未声明、声明但不能接收、格式不符。严格模式 12 秒未获得音频，或已有音频后停滞 3 秒，触发重连。单声道 G.711 用协商时钟，AAC 只通过已识别的 LC 时钟。帧队列溢出或 RTP 解码丢失后不跨缺口继续写预测帧。内嵌普通音轨先等实际音频包再释放缓存 GOP；原始 G.726 另有独立缓冲，封段核对。
- `media.verify_recording_start: true` 在本地 H.264/H.265 临时文件封闭后、发布前用 FFmpeg 严格解码首帧。每次最多 5 秒，解码失败、无帧或程序不存在均不发布，不产生索引意图。默认关闭，需预先验证部署环境的 FFmpeg 与封段吞吐量。未通过的临时文件按现有临时文件清理规则处理。这不是全片无损或源端从未丢包的证明。
- 外置 RTP 与外部 HTTP 管理 API 不是同一条数据路径。拉流地址由媒体引擎生成，发布前需从 NVR 所在网络验证端口、凭证及媒体轨道。录制器不跟随 HTTP 重定向。
- 外置故障时关闭本代，发布可用段，重新探测。只写一个代次，网络回调不接触 writer。队列最多 512 包、32 MiB；单包和 fMP4 片段上限 16 MiB。缺少起段或必需轨道的探测上限 12 秒，视频停滞 8 秒，已发现必需音频后停滞 3 秒。慢速流需单独验证。
- 在已有 `GET /api/cameras/{id}/flow` 查看 `recording.committed_stream`（绑定表）、`applied_stream`（内存配置）、`engine`（媒体活动，不代表客户端解码成功）及 `recording.progress`。后者区分 probing、waiting_keyframe、writing、gap、pending_index、paused、stopped，并单列 route、generation、audio、first_indexed、last_indexed_at、last_gap、gap_at。第一段 ID 只在本代提交索引成功后赋值。最近一次成功时间和缺口可跨代保留。仅为进程内最近观察，最多 4096 个相机/流组合，重启后按数据库实际索引查询；不能替代补索引后的数据库核查。

### 外置媒体合同

~~~yaml
media:
  mode: http
  recording_audio: required
  verify_recording_start: true
  recording_profiles:
    cam-a: {route: auto, video: h264, audio: pcma}
    cam-b: {route: rtsp, video: h264, audio: G726-32}
~~~

按实际流 ID 配置，重启生效。档案要求音频启用，优先于全局降级；不同于全局 RTSP 回退。auto 中 AAC 可走三种外置入口，PCMA、PCMU 和 Opus 只探测 RTMP/FLV。RTSP 需显式选择；G726 和 AAL2-G726 只允许有确切 SDP 的同会话 RTSP，方向和码率不匹配时拒绝。档案不使上游自动具备透传能力。不能将模拟 RTSP 源通过当作任一外置 lalmax 版本支持 G.726 的证明。启用前记录实际设备、入口、引擎构建与配置、输出协议、音视频变体和实测证据。未设置档案的流仍动态探测。

### 两版独立引擎实测范围

`media.recording_engine` 是运维核实后填写的能力档，不是根据 HTTP 响应猜测的版本号。未填时保持原有动态探测；`legacy` 从 auto 移除 fMP4，启动即拒绝全局或逐流固定 fMP4；`v4` 允许探测 fMP4。两者仍需逐流核对编码和时钟。旧版不兼容的站点必须显式配置 legacy。换引擎或换上游后重新跑矩阵。

| 独立引擎入口 → 录像订阅 | 每种视频编码的音频 | v4 | legacy |
|---|---|---|---|
| RTMP → RTMP / HTTP-FLV | AAC-LC、PCMA、PCMU、Opus | 16 成功 | 16 成功 |
| RTMP → HTTP-fMP4 | AAC-LC | 2 成功 | 2 拒绝，未开段 |
| RTSP → RTSP | AAC-LC、PCMA、PCMU | 6 成功 | 6 成功 |
| RTSP → RTSP | G726、AAL2-G726 各 16/24/32/40 kbit/s | 16 成功 | 16 成功 |

表内计数包含 H.264、H.265。引擎源码以仓库提交 23ac613（v4）和 4556d9a（legacy）下的 third/lal、third/lalmax 为准。脚本记录两棵目录树的 Git ID。共 78 组正例、2 组反例。反例必须在解析分片时被拒绝，不能用断网代替。未列组合不是已验收入口。

RTMP 发布组核对一组 25 帧 B 帧素材的解码顺序时间、显示帧哈希和音频连续负载，Opus 单独核对并扣除 MP4 编辑列表对应的 80 ms 预热包。RTSP 普通音频组要求双轨解码和原音频连续子串；G.726 用合成 RTP 发布，要求整段原音逐字节一致、打包及比特宽度匹配、视频可解码。这里验证的是外部进程的媒体面，不是厂商设备、外置国标转码或管理 API 联调。

### 历史导入与自动建档

旧 YAML 整批在一个数据库事务中迁移。重复 ID、归档冲突、不同归属均回滚，不清空源 YAML。数据库提交后若 YAML 写回失败，重试只补缺失的归属，不用旧值覆盖已换绑的相机。遇冲突先核对当前相机与流索引再处理原配置。WebDAV 同一服务实例串行查名与建档，查询失败或重名时不猜归属；新相机与自身流绑定同时提交。未提供跨实例的全局名称唯一约束。

## G.726 原件与衍生件

RTSP 直接设备明确宣告 G726 或 AAL2-G726、8 kHz 单声道、16/24/32/40 kbit/s，且没有优先选用的 AAC 或 G.711 时，H.264/H.265 录像器使用同一会话 RTP 时钟收包。不要猜测 GB PS、JT1078 或不明 SDP 的打包。

内嵌部署还可按**实际流 ID** 显式指定已核实的源格式（需重启；这是进程内 GB/JT 桥，不是外置 RTSP 档案）。下面是示例，不是设备探测结果：

~~~yaml
media:
  mode: embedded
  recording_audio: required
  g726_sources:
    test-gb: "gb96:G726-32"
    test-jt: "jt8:AAL2-G726-24"
~~~

仅在相机已启用音频时生效。gb96 限 PS 显式 PSM 类型 0x96 且音频流 ID 0xc0–0xdf；jt8 限 JT1078 音频 PT 8 的完整重组帧。两种来源均限 8 kHz 单声道，G726 为低位优先、AAL2-G726 为高位优先，后缀可为 16/24/32/40。需先核对设备打包、私有头、包边界和采样时钟；不剥未知头。不将 PS 猜测的 G.711 当作原件，也不把私有编码注入 FLV。该配置替代组录像的常规音轨，错配时 required 会拒绝无声段。组订阅使用发布端相对毫秒时钟，归档的 SSRC 和序号字段是内部发布者编号与音频序号，不是原始网络抓包。未经校准的时间戳抖动可能被判为缺口。

采用**内置 sidecar**，不是标准 MP4 G.726 音轨：封段后在同一临时 MP4 追加私有 uuid box，再进入原文件发布与索引事务。这样旧的回收与补索引流程不会将原音轨和视频拆开。保存版本、封包方向、码宽、时钟、会话世代、段序、视频 DTS 原点、缺口数、逐包 PTS/SSRC/时间戳/序号/长度/原始字节与 SHA-256。每段最多缓存 32 MiB 音频记录。自动合并必须保留这些原片。普通播放器可能只看到视频。

按同一世代从第 0 段顺序提供本地原件，输出路径必须不存在：

~~~sh
go run ./cmd/g726-export -out original.bin 0.mp4 1.mp4
go run ./cmd/g726-export -aac -out audio.aac 0.mp4 1.mp4
go run ./cmd/g726-export -playback -out preview.mp4 0.mp4 1.mp4
~~~

第一条提取原始载荷，封包信息仍在原件内。第二条解码整个连续序列。第三条用完整历史建立预测器状态，只复制最后一段视频并按视频 DTS 对齐 AAC。后两条要求 FFmpeg，属于有损衍生，不覆盖原件。缺首段、跨世代、校验失败、暂停或丢包导致的不连续拒绝连续导出。新写入的连续原件采用 v2：封段时在原包前附加段首 ADPCM 预测器检查点（固定字段、大端、参与 SHA-256）。网页随机访问仅需本段；检查点还原的是自本次采集起点连续解码的状态，不承诺还原加入现有直播之前的设备内部状态。遇到断档后不生成伪检查点。旧版 v1 仍需历史，网页 VOD 的 init 与音视频片段请求走独立的按需 AAC 路径。只从同一相机、同一流、同一归档状态的索引读历史，校验捕获世代和包连续性。为避免无界回读，每请求限 128 段和 32 MiB 原音频，最多两个并行转换，超时 15 秒。超过限制、遇到断档或缺少 FFmpeg 时返回 422 和原件下载地址，不假装已保留声音。v2 的单次转换限 32 MiB 解码后 PCM，CLI 仍按从第 0 段开始的连续原包导出。旧程序无法读取 v2 检查点，回滚时需保留新版导出工具。

## 一键本机验收

~~~sh
V4_CHROME="$(command -v google-chrome)" bash scripts/unix/verify-recording-v4.sh
# 指向已有旧版工作树，当前目录为候选版；需要 FFmpeg libopus
bash scripts/unix/verify-engine-matrix.sh /path/to/legacy-checkout
python3 scripts/unix/soak-recording-v4.py 65
# 独立长跑（秒），不与短测混计
python3 scripts/unix/soak-recording-v4.py 86400
go test -race -count=3 -run 'TestRecordingClockLongRun|TestG726ContinuousVOD|TestExternalRecordingMatrix|TestPullGate|TestPullSwitchAndRetire|TestG726RTSPArchive|TestRoundTrip|TestExportHistory|TestRejectOrphanIDR' ./internal/api ./internal/recorder ./internal/g726 ./cmd/g726-export
go test ./...
~~~

设置 V4_CHROME 才执行真实浏览器解码检查：删除前段后，用无头 Chrome 播放接口返回的 init + 分片，检查播放结束、视频帧与解码音频字节；不等同于管理页面 UI 验收。长跑脚本编译独立 lalmax 和测试程序，使用回环随机端口与实时 FFmpeg H.264 B 帧 + AAC 源，三协议并行订阅。按各入口收到的 AU 校验 40 ms 步长和输出帧数，各段独立解码、核对双轨起止、统计累计时长差并删除测试片。不是摄像机至服务器的抓包对账。

脚本依赖带 libx264、libx265、AAC 和两种 G.726 打包的 FFmpeg 及 ffprobe；跳过用例不计通过。

| v4 章节 | 本机证据 | 仍需验收 |
| --- | --- | --- |
| 01 控制 | 应用包依赖、条件写入、整批迁移回滚与重试、WebDAV 并发建档、国标归属冲突 | 生产历史库副本验证 |
| 02 媒体 | 内嵌组与外置流分离、模拟无人点播 | 真机共享观看时换绑 |
| 03 选路与计时 | H.264/H.265 + AAC，RTMP / HTTP-FLV / fMP4 / lalmax 转封装；每路 25 帧，逐帧 MD5、AAC 负载 SHA-256；另测 H.264 + PCMA/PCMU 经 RTMP、FLV 的四组原始负载、逐轨 DTS 严增、PTS 重排；1 秒样本视频时长偏差 ≤50 ms，双轨时长差 ≤120 ms | 独立进程三入口短测通过；异机链路、代理缓冲、24 小时结果另计 |
| 04 Codec | G.726 八种组合逐字节及 PCM 长度、跨段导出、模拟直连及外置 RTSP 各八组、v1 缺首段拒绝、v2 第 132 段独立解码、国标 PS/JT1078 模拟源、Chrome 解码；G.711、Opus 专项测试 | 真实设备打包证据、实际管理页面、真实音轨 |
| 05 切源 | HTTP 503 后切换、FLV 中途截断后重连、旧归属回收、队列丢帧、残缺起始 slice、PS 丢包后等待参数集与随机访问点 | 完整码流解码不能只靠识别 IDR；需复核问题摄像头原始包 |
| 06 绑定 | 归档迟到索引、手动暂停、漏通知和重读最新绑定 | 真实设备断电与重新注册 |
| 07 验收 | 以上脚本和竞态回归 | 生产配置验证通过前不发布 |

单测模拟 24 小时 AAC 时钟累计和 32 位毫秒回绕，不代替实际长跑。长跑另设门槛：同一测试源连续 24 小时，音画起止差各 ≤120 ms，累计相对漂移 ≤80 ms；受控断流恢复后从可用首个独立关键帧至新段开写 ≤2 秒。所有分段独立解码，按源包核算缺口；无对应数据不判通过。
