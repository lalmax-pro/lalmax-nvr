# lalmax-nvr 飞牛原生测试包

## 手动安装

1. 在 fnOS「应用中心 → 手动安装」选择与 NAS 架构匹配的 `.fpk`。Intel 和 AMD 的 x86_64 使用 `x86`，aarch64 使用 `arm`。检查系统的签名校验结果，校验失败时停止安装并核对证书。
2. 选择容量足够的存储空间，在安装向导设置独立的 `admin` 密码。保留原配置重装时沿用原密码。启用应用后通过桌面图标或 `http://<NAS-IP>:9090/` 登录。仅在可信内网使用这个 HTTP 入口。
3. 添加可访问的 H.264 RTSP 测试流，确认预览。新建覆盖当前时段的连续录像计划，等首段录像写完并建立索引后，在时间轴检查回放。仅添加摄像头不会自动创建计划。
4. 从应用中心停止、启动并检查历史录像。卸载或升级前先备份数据，卸载时不要误选删除应用数据。

服务使用独立包用户。初始化通过标准输入向 `init` 传递密码，配置中保存 bcrypt 哈希。配置在 `$TRIM_PKGETC/lalmax-nvr.yaml`，数据库和录像在 `$TRIM_PKGVAR/data`，日志在 `$TRIM_PKGVAR/lalmax-nvr.log`。备份时停服并同时保留配置、加密密钥、数据库和录像。当前使用应用私有存储，未接入 NAS 共享目录选择器。

主端口为 9090/TCP。内嵌引擎还会使用 12090、15544、18080 和 WebRTC 的 4888/TCP、UDP，安装前检查冲突。新装默认关闭 FTP、WebDAV 和 JT1078。启动检查使用 `health --ready`，存储使用率达到 95% 或内嵌媒体服务未就绪会导致启动检查失败。应用启动脚本依赖 Bash、flock、nohup 和 Linux /proc。

测试包不捆绑 FFmpeg、FFprobe 或 GStreamer。依赖这些工具的快照、媒体探测、转码等功能需另行准备可供应用用户执行的程序。测试范围不包含飞牛统一网关和单点登录。

## 本地构建

从仓库根目录执行。使用项目指定的 Go 和 Node 版本，准备 npm、rsync、shasum、macOS 的 sips 或 Linux 的 ImageMagick convert，以及[官方 fnpack](https://developer.fnnas.com/docs/cli/fnpack/) 1.3.4。可用 `FNPACK` 指定可执行文件路径。首次或锁文件变化后执行 `npm --prefix web ci`。

```bash
# 证书目录在仓库外，含 developer.key 和 developer.crt
FN_CERT_DIR=/path/to/certificates ./packaging/fnos/build.sh

# 已经用 fnpack 导入证书时，可省略 FN_CERT_DIR
VERSION=1.0.7-2 ./packaging/fnos/build.sh amd64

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
  dist/fnos/lalmax-nvr-1.0.7-1-{x86,arm}.fpk
```

本地验签不检查飞牛平台的证书吊销状态或应用归属。`--nosign` 调试构建（含手动触发的 [GitHub Actions](../../.github/workflows/fnos.yml)）跳过验签，仍生成整包摘要。

## 隔离验证

以下示例仅对自己构建的可信包执行。容器只用于模拟 Linux 安装环境，NAS 运行本应用不依赖 Docker。

```bash
docker run --rm --platform linux/amd64 --network none --cap-drop ALL --user 1000:1000 \
  -v "$PWD/dist/fnos:/packages:ro" -v "$PWD/packaging/fnos/smoke.sh:/smoke.sh:ro" \
  debian:bookworm-slim bash /smoke.sh /packages/lalmax-nvr-1.0.7-1-x86.fpk
```

ARM64 测试时将平台改成 `linux/arm64` 并使用对应文件。脚本检查拒绝短密码、初始化、桌面入口对应的 HTTP 首页、登录、就绪、重复启动、过期 PID、停止、升级钩子与重启。实际签名信任、向导显示、卷权限、覆盖升级和录像回放仍需在飞牛设备上验收。参见[飞牛应用签名](https://developer.fnnas.com/docs/quick-started/app-signing/)和[手动安装测试](https://developer.fnnas.com/docs/quick-started/test-application/)。
