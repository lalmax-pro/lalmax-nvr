# JT/T 808 与 JT/T 1078 互通验收

本轮外部验收覆盖两个模拟器进程内的四个合成终端。外部终端使用 [WuSim v0.2.0](https://github.com/xiaowu-iot/wusim/releases/tag/v0.2.0) 的官方 CLI。测试只用本机回环地址、临时配置、模拟 SIM 和合成媒体，不接真实车辆或生产实例。

| 链路 | 外部终端验收 |
| --- | --- |
| JT/T 808 | 混合 2011、2013、2019 终端注册和鉴权，带中文的车牌，位置和心跳应答，2019 UTC 校时，音视频能力查询、四通道共 68 段录像资源的分包重组 |
| JT/T 1078（TCP） | 6 字节 BCD SIM 直播（`0x9101/0x9102`）；10 字节 BCD SIM 回放（`0x9201/0x9202`）和双向对讲（核对客户端回声）。直播和回放的 lal 发布钩子输出 FLV，用 FFprobe 读取，FFmpeg 实际双轨解码 H.264 480×270 与 8 kHz 单声道 G.711A；识别带设备头的音频后每包恢复为 320 个采样。发送停止指令后，验证发布授权已撤销、媒体会话已停止。 |

仓库内的 Go 模拟器另有 UDP 收流、6/10 字节 SIM 宽度及未授权媒体拒绝的回归。WuSim 外部联调没有覆盖 UDP、真实车机、H.265、AAC、PTZ、FTP 文件上传、NVR 落盘录像或 HTTP 播放。

## 复测

准备官方 WuSim Core JAR、JDK 21 或更高版本，以及 PATH 中的 `ffmpeg` 和 `ffprobe`。本次使用的 JAR 的 SHA-256 是 `e77db2be6ebb740c9ecb675f1e1f04d211ea67839f8c9d23e07f2d22b196cde7`。从仓库根目录运行：

```sh
WUSIM_JAR=/absolute/path/to/wusim-core.jar \
  go test -race -tags wusim -count=1 -v ./internal/jt808 -run '^TestWuSimInterop$'
go test -race ./internal/jt808 ./tools/jtsim
go -C third/lalmax test -race ./jt1078
```

默认的 Go 测试不包含此用例。显式启用 `-tags wusim` 运行外部联调时，未设置 `WUSIM_JAR` 或 JAR 校验不符都会导致测试失败。
