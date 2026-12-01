# Linux systemd OTA 安装包

此安装包用于 Linux amd64 或 arm64、独占 SQLite 和内嵌媒体引擎。部署使用与发行版配套的 NVR 和独立更新器。保留首次安装前可用的程序、配置、密钥与 SQLite 一致性备份，并确认签名发行包的来源。该流程需要有权管理本机 systemd 的维护者操作。

系统需提供 `systemctl` 和支持 JSON 输出的 `busctl`，以检查已加载的恢复依赖和启动命令。Ubuntu 20.04 的 systemd 245 已通过该检查。

## 首次引导

1. 安装可解码本机录像格式的 FFmpeg，创建专用服务账户，并为升级器和 NVR 保留下面模板中的路径。已有安装应先完成备份和有计划的停机，再将数据放到模板目录或同步调整单元、tmpfiles 和升级器设置。数据库需使用 `data_dir/lalmax-nvr.db`，访问配置和数据的服务账户须保持一致。
2. 创建账户和固定目录，然后放置受信任的程序和设置。以下命令从引导发行包的 `ota` 目录运行。将 `/path/to/lalmax-nvr` 替换为同一引导发行包内已验证的 NVR 程序。
3. 引导既有安装时，在启动前部署原 NVR 的兼容配置和所用密钥。模板读取 `/var/lib/lalmax-nvr/lalmax-nvr.yaml`，其中的 `storage.root_dir` 要与 `updater.json` 的 `data_dir` 一致。确认监听地址和登录初始化状态，并确保现有 NVR 服务已停止，避免两个实例打开同一 SQLite。

```bash
getent group lalmax-nvr >/dev/null || sudo groupadd --system lalmax-nvr
id -u lalmax-nvr >/dev/null 2>&1 || sudo useradd --system --gid lalmax-nvr --no-create-home lalmax-nvr
sudo install -m 0644 lalmax-nvr-updater.conf /etc/tmpfiles.d/lalmax-nvr-updater.conf
sudo systemd-tmpfiles --create /etc/tmpfiles.d/lalmax-nvr-updater.conf
sudo install -d -m 0755 /usr/local/libexec /etc/lalmax-nvr
sudo install -o root -g root -m 0755 /path/to/lalmax-nvr /opt/lalmax-nvr/lalmax-nvr
sudo install -o root -g root -m 0755 ./lalmax-nvr-updater /usr/local/libexec/lalmax-nvr-updater
sudo install -o root -g root -m 0644 updater.json /etc/lalmax-nvr/updater.json
sudo install -o root -g root -m 0644 lalmax-nvr.service lalmax-nvr-updater.service \
  lalmax-nvr-updater-recover.service /etc/systemd/system/
sudo /usr/local/libexec/lalmax-nvr-updater status
sudo systemctl daemon-reload
sudo systemctl start lalmax-nvr.service
sudo systemctl status lalmax-nvr.service lalmax-nvr-updater.service
```

确认原有录像与回放后，可用 `sudo systemctl enable lalmax-nvr.service` 配置开机启动。NVR 单元会启动恢复单元和独立更新器。更新器在收到已准备包的安装确认后异步运行，安装期间 Web 会短暂断开。更新器参与停服和重启时，保持自身单元运行，任务由磁盘日志恢复。

配置不同实例时，使用独立的服务账户、单元、程序、数据、更新缓存和两个 Unix 套接字。在 `unit` 和 `recovery_unit` 中填写单元，保留模板中的恢复依赖和首条 `ExecStartPre=+` 检查。检查和恢复命令均须使用与运行中独立更新器相同的程序和设置文件。更新器检查 systemd 加载的依赖与命令，所以修改单元后需执行 `daemon-reload`。更新器设置文件和自身二进制、状态目录、当前程序及试运行标记的父目录必须由 root 控制。NVR 只需读取试运行标记。使用自定义的媒体配置或文件型加密密钥时，同步填写 `media_config`、`encryption_key`。程序目录、状态盘和 SQLite 盘都需要额外空间来容纳版本和快照。

恢复单元的 `RequiresMountsFor=` 要覆盖程序、试运行标记、更新器状态、SQLite、配置和密钥所在的挂载点。通过 `/etc/fstab` 或 systemd 单元配置持久挂载。若有子挂载，按实际挂载点分别填写。例如 SQLite 存放在独立挂载的 `/srv/nvr/data` 时，把 `/srv/nvr/data` 加入恢复单元，列出已加载的 `Requires` 与 `After` 并确认都包含对应的 `.mount`。更新器在预检记录相关挂载单元，恢复时确认它们仍被依赖、已挂载，再写入回滚文件。缺少挂载或顺序依赖时，先修复挂载与恢复单元并执行 `daemon-reload`，再重试恢复。

升级期间保持实际文件系统和卷根目录一致，包括 Btrfs 子卷。更新器会记录持久路径所在的文件系统身份，并在切换、提交、恢复和清理备份前复核。ext4 和 Btrfs 可由内核文件系统 ID 识别，其他块设备文件系统需要在更新器环境中可见的 `/dev/disk/by-uuid`。tmpfs 的身份只在同一次启动中有效。旧事务缺少此前的文件系统记录时，会核对并记录当前挂载。

## 更换独立更新器

使用可信发行压缩包中的配套更新器。打开维护窗口前先执行 `sudo /usr/local/libexec/lalmax-nvr-updater status`，确认没有安装任务，或最近任务已处于 `succeeded`、`rolled_back`、`failed`、`canceled`。若状态为 `recovery_required`，先按下节恢复。

```bash
sudo systemctl stop lalmax-nvr.service lalmax-nvr-updater.service
sudo /usr/local/libexec/lalmax-nvr-updater status
```

再核对停止后的任务状态。若有安装正在进行，先用原程序恢复任务并确认终态。符合终态条件后，保留引导备份及当前更新器，验证新程序可以读取现有设置和日志，再通过同目录重命名替换。下列命令使用默认安装路径。

```bash
sudo cp -p /usr/local/libexec/lalmax-nvr-updater /usr/local/libexec/lalmax-nvr-updater.previous
sudo install -o root -g root -m 0755 ./lalmax-nvr-updater /usr/local/libexec/lalmax-nvr-updater.new
sudo /usr/local/libexec/lalmax-nvr-updater.new --version
sudo /usr/local/libexec/lalmax-nvr-updater.new status
sudo mv -f /usr/local/libexec/lalmax-nvr-updater.new /usr/local/libexec/lalmax-nvr-updater
sudo sync -f /usr/local/libexec
sudo systemctl restart lalmax-nvr-updater-recover.service
sudo systemctl start lalmax-nvr.service
sudo systemctl status lalmax-nvr.service lalmax-nvr-updater.service
```

确认 Web 更新页可连接独立更新器，再按发布步骤验收新的信任根或协议版本。

## 排查与恢复

```bash
sudo /usr/local/libexec/lalmax-nvr-updater status
sudo journalctl -u lalmax-nvr-updater.service -u lalmax-nvr-updater-recover.service -u lalmax-nvr.service
```

若任务显示需要人工恢复，更新器日志会记录当前程序路径、任务目录和恢复操作。先保留更新器状态目录及其中的快照。修正日志报告的服务、文件或磁盘问题后，在两个服务停止的情况下让更新器重试已记录的恢复步骤。自定义部署的命令使用该实例的单元名、更新器路径和 `--config` 路径。

```bash
sudo systemctl stop lalmax-nvr.service lalmax-nvr-updater.service
sudo /usr/local/libexec/lalmax-nvr-updater retry-recovery
sudo systemctl restart lalmax-nvr-updater-recover.service
sudo systemctl start lalmax-nvr.service
```

若重试期间存储暂时不可用或命令中断，保持 NVR 和更新器服务停止。修正故障后再次运行 `retry-recovery`，它会从已保存的恢复阶段继续。命令成功后再启动服务。

如果保留文件的完整性无法确认，应从引导前的独立备份恢复。核对源程序、SQLite 和配置来自同一次备份，再用已验证的独立服务配置启动。保留录像文件，尤其是试运行中产生的片段。
