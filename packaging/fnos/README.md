# lalmax-nvr 飞牛原生测试包

## 手动安装

1. 在 fnOS「应用中心 → 手动安装」选择与 NAS 架构匹配的 `.fpk`。Intel 和 AMD 的 x86_64 使用 `x86`，aarch64 使用 `arm`。检查系统的签名校验结果，校验失败时停止安装并核对证书。
2. 选择容量足够的存储空间，在安装向导设置独立的 `admin` 密码和录像容量上限。容量框初始为空，留空使用 100 GB，填写时使用正整数。保留原配置重装时沿用原密码和容量策略。启用应用后通过桌面图标或 `http://<NAS-IP>:9090/` 登录。仅在可信内网使用这个 HTTP 入口。
3. 添加可访问的 H.264 RTSP 测试流，确认预览。新建覆盖当前时段的连续录像计划，等首段录像写完并建立索引后，在时间轴检查回放。仅添加摄像头不会自动创建计划。
4. 从应用中心停止、启动并检查历史录像。卸载或升级前先备份数据，卸载时不要误选删除应用数据。手动上传更高版本的包可能立即开始升级并短暂停服，请先确认维护时间。

服务使用独立包用户。初始化通过标准输入向 `init` 传递密码，配置中保存 bcrypt 哈希。配置在 `$TRIM_PKGETC/lalmax-nvr.yaml`，数据库和录像在 `$TRIM_PKGVAR/data`，日志在 `$TRIM_PKGVAR/lalmax-nvr.log`。备份时停服并同时保留配置、加密密钥、数据库和录像。当前使用应用私有存储，未接入 NAS 共享目录选择器。

### 网络访问

飞牛原生包从 1.1.1 起通过 `fnos_ipv4` 构建标签将以下默认监听限定为 IPv4。新装和从旧版升级都在创建套接字时生效，不需要改写旧版通配地址。其他构建保留原行为。

| 服务 | 仅 IPv4 监听的端口 |
| --- | --- |
| 管理页和 API | 9090/TCP |
| 内嵌 lalmax HTTP 服务 | 12090/TCP |
| 内嵌 lal HTTP 服务 | 18080/TCP（从 1.1.2 起仅限 127.0.0.1） |
| RTSP | 15544/TCP |
| WebRTC ICE | 4888/TCP、4888/UDP |

从 1.1.2 起，飞牛版只允许 NAS 本机连接内嵌 lal 的 HTTP 服务。旧配置中的通配地址和各协议单独指定的监听地址也会在绑定时收紧，端口号保持不变。原来直连 18080 的局域网客户端须改用 9090 上经过认证的 NVR 播放接口。HTTP-FLV、WS-FLV 和 HLS 等仍可由 NVR 代理。此限制依赖本机进程可信，勿用反向代理转发 18080。

请用 NAS 的局域网 IPv4 地址访问。旧配置若明确指定 IPv6 地址，请先改为可用的 IPv4 地址。上述端口没有 IPv6 开关。其他 IPv4 通配监听仍覆盖所有 IPv4 网卡，请限制防火墙来源，避免公网端口转发或反向代理暴露管理接口和视频流。单独启用其他协议前，请检查其监听范围。

安装前检查端口冲突。新装默认关闭 FTP、WebDAV 和 JT1078。启动检查使用 `health --ready`，存储使用率达到 95% 或内嵌媒体服务未就绪会导致启动检查失败。应用启动脚本依赖 Bash、flock、nohup 和 Linux /proc。

包内的 `bin/nvr-ffmpeg` 仅供视频流抓图使用，已配置的 `transcoding.ffmpeg_path` 优先。转码和媒体探测仍需另行准备完整的 FFmpeg、FFprobe 或 GStreamer。测试范围不包含飞牛统一网关和单点登录。

新建 RTSP 或 ONVIF 摄像头时，API 默认持续重连。可中断测试流约 10 秒，恢复后确认自动重连、生成新录像，并在断流前后分别抓图。手动停止后应保持停止。

## 录像循环覆盖

所有摄像头共用一个容量上限，1 GB 按 10 亿字节计算。服务启动时和运行期间约每 30 秒检查已结束并入库的非归档录像。总量超过上限时，按录像结束时间从早到晚删除完整片段和对应索引，达到上限就停止。锁定录像计入容量但不会被覆盖，正在写入的文件和归档录像不参与。默认 30 天保留策略和磁盘使用率阈值仍独立生效。

这是周期清理，写入中的片段和检查间隔会带来暂时超限。请为系统、其他应用和锁定录像预留空间。降低上限后，下一次启动就可能永久删除旧录像，请先备份需要保留的内容。旧版配置未设置 `cleanup.max_recording_gb` 时保持关闭。修改已有配置时停服编辑该项并重新启动，设为 0 可关闭容量清理。

测试纯视频 RTSP 流时请关闭音频录制。通过 API 创建设备时显式传入 `audio_enabled: false`，以免等待不存在的音轨。

## 本地构建

抓图工具通过 [snapshot-tool.sh](snapshot-tool.sh) 从官方 FFmpeg 8.1.4 源码构建。首次构建需要 Zig 0.16.0、GNU Make、curl、tar 和 xz，脚本下载源码并验证 SHA-256。缓存目录默认为 `$HOME/.cache/lalmax-nvr/fnos`，可用 `FN_TOOL_CACHE` 指定目录，用 `FN_JOBS` 调整编译并发数。包内 `licenses/` 包含对应的源码归档、构建脚本和 LGPL 2.1 许可文本。

从仓库根目录执行。使用项目指定的 Go 和 Node 版本，准备 npm、rsync、shasum 和[官方 fnpack](https://developer.fnnas.com/docs/cli/fnpack/) 1.3.4。可用 `FNPACK` 指定可执行文件路径。首次或锁文件变化后执行 `npm --prefix web ci`。

应用中心和桌面共用 [64 像素图标](ICON.PNG) 和 [256 像素图标](ICON_256.PNG)。升级后如果仍显示旧图标，刷新飞牛桌面即可重新加载。应用介绍见 [manifest](manifest)，推流和播放协议的默认开关见[媒体源指南](../../docs/zh/media-sources.md)。

```bash
# 证书目录在仓库外，含 developer.key 和 developer.crt
FN_CERT_DIR=/path/to/certificates ./packaging/fnos/build.sh

# 已经用 fnpack 导入证书时，可省略 FN_CERT_DIR
VERSION=1.1.2 ./packaging/fnos/build.sh amd64

# 无签名本地调试包，不能送审
./packaging/fnos/build.sh --nosign arm64

(cd dist/fnos && shasum -a 256 -c *.sha256)
```

默认生成两个架构的包，版本取自 [manifest](manifest)。构建会刷新嵌入的前端资源。私钥 `developer.key` 只供 fnpack 在本地签名使用，请保存在仓库外。签名包内含公开证书 `META-INF/developer.crt`，分发安装包时会一并提供。本地打包脚本不会上传产物。

## 自动验签

签名构建还需要 Python 3 和 OpenSSL 命令行工具。每个架构打包后，构建脚本自动调用 [verify_fpk.py](verify_fpk.py)，核对签名证书、RSA-SHA256 签名、文件清单以及每个文件的 SHA-256。验证失败会停止构建，保留该架构已有的输出文件。通过验证后才将新包写入 `dist/fnos/` 并生成整包摘要。

验签使用 `FN_CERT_DIR/developer.crt`，未设置时读取 `fnpack cert status` 报告的本地证书路径。也可以只用可信的公开证书复验指定的签名包。

```bash
python3 packaging/fnos/verify_fpk.py /path/to/developer.crt \
  dist/fnos/lalmax-nvr-1.0.7-8-{x86,arm}.fpk
```

本地验签不检查飞牛平台的证书吊销状态或应用归属。`--nosign` 调试构建（含手动触发的 [GitHub Actions](../../.github/workflows/fnos.yml)）跳过验签，仍生成整包摘要。

## 隔离验证

以下示例仅对自己构建的可信包执行。容器只用于模拟 Linux 安装环境，NAS 运行本应用不依赖 Docker。

```bash
docker run --rm --platform linux/amd64 --network none --cap-drop ALL --user 1000:1000 \
  -v "$PWD/dist/fnos:/packages:ro" -v "$PWD/packaging/fnos/smoke.sh:/smoke.sh:ro" \
  debian:bookworm-slim bash /smoke.sh /packages/lalmax-nvr-1.0.7-8-x86.fpk
```

ARM64 测试时将平台改成 `linux/arm64` 并使用对应文件。脚本检查拒绝短密码和非法容量、留空和自定义容量、初始化、桌面入口对应的 HTTP 首页、登录、就绪、重复启动、过期 PID、停止、升级钩子与重启。实际签名信任、向导显示、卷权限、覆盖升级和录像回放仍需在飞牛设备上验收。参见[飞牛应用签名](https://developer.fnnas.com/docs/quick-started/app-signing/)和[手动安装测试](https://developer.fnnas.com/docs/quick-started/test-application/)。
