# lalmax-nvr quick start · 快速启动

Use one of the following paths. After startup, open **http://localhost:9090**. 任选一种方式启动，然后打开控制台。

## 1. Start the NVR · 启动服务

### Release archive · 发布包

Extract the archive for your platform. The executable includes a platform suffix. Rename it to `lalmax-nvr` or `lalmax-nvr.exe`, or substitute its actual name below. Run the commands from the extracted directory. On first use, enter a password of at least eight characters at the terminal prompt. If you already have a config, skip `init` and point `-config` to that file.

解压后将带平台后缀的程序改成下方名称，或按实际文件名运行。先创建配置目录，首次运行 `init` 时按提示设置至少 8 个字符的密码。已有配置时只执行最后一行，指定原配置文件。

**Linux / macOS**

```sh
chmod +x ./lalmax-nvr
mkdir -p config
./lalmax-nvr init --data-dir ./data --config config/lalmax-nvr.yaml
./lalmax-nvr -config config/lalmax-nvr.yaml
```

**Windows PowerShell**

```powershell
New-Item -ItemType Directory -Force config
.\lalmax-nvr.exe init --data-dir .\data --config .\config\lalmax-nvr.yaml
.\lalmax-nvr.exe -config .\config\lalmax-nvr.yaml
```

The `init` command defaults to `lalmax-nvr.yaml`. The server defaults to `config/lalmax-nvr.yaml`. The commands above select the same file explicitly. Keep the same working directory if you use relative paths.

### Docker Compose · 容器

From a checkout of the repository, run the following commands and complete setup in the browser. 在源码仓库根目录运行以下命令，按浏览器向导初始化。数据默认保存在宿主机 `./data`。

```sh
docker compose up -d
docker compose ps
```

### Source checkout · 源码

Use the Go version in `go.mod`, Node.js 22 and npm. From the repository root on Linux or macOS, run the following commands. Windows scripts live under `scripts/windows/`.

```sh
./scripts/unix/build.sh
./scripts/unix/run.sh
```

## 2. Check the first recording · 验证首段录像

1. Add an RTSP camera or publish an encoder stream. 添加摄像头或向 NVR 推流。
2. Open stream details and play the stream. 在流详情中确认画面，记下 `stream_id`。
3. Create an enabled continuous plan for that stream. 在录像计划中为该流启用连续录像。
4. Wait for the first segment to close, then play it from the timeline. 首段完成并建立索引后，在时间轴回放。

Use the returned `play_urls` for clients. When connecting remotely, replace `localhost` with the NVR address and configure `media.lalmax_public_url` for the client network.

## Command line

```
./lalmax-nvr -h
```

| Flag | Description | Default |
|------|-------------|---------|
| `-config` | Config file path | `config/lalmax-nvr.yaml` |
| `-version` | Print version | |

## Default ports · 默认端口

Enable and expose only the protocols you use. The Compose file publishes a subset of these ports.

| Port | Use |
|------|-----|
| **9090** | Web UI + NVR API + WebDAV |
| 12090 | lalmax HTTP (WHIP ingest, LL-HLS, WHEP, fMP4) |
| 4888 | WebRTC ICE mux (WHIP/WHEP) |
| 15544 | RTSP play |
| 18080 | HLS-TS / HTTP-FLV |
| 11935 | RTMP ingest (when enabled) |
| 19000 | SRT ingest (when enabled) |
| 1078/tcp, 1078/udp | JT1078 ingest (enabled by default in embedded mode) |
| 808/tcp | JT808 signaling (when enabled; live, playback, query, upload, PTZ). See the configuration guide |
| 2121 | FTP (plain FTP with global-account bcrypt support) |
| 5060 | GB28181 SIP |
| 8200 | DLNA HTTP (when enabled; discovery uses UDP 1900 multicast) |


## Guides · 文档

[English](https://github.com/lalmax-pro/lalmax-nvr/blob/main/docs/en/README.md) · [中文](https://github.com/lalmax-pro/lalmax-nvr/blob/main/docs/zh/README.md) · [GitHub Wiki](https://github.com/lalmax-pro/lalmax-nvr/wiki) · [Website](https://lalmax-pro.github.io/lalmax-nvr/)
