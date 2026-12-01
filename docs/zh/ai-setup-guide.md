# AI 配置指南

本指南介绍如何为 lalmax-nvr 配置 AI 智能分析功能，包括本地 YOLO 检测和云端大模型分析。

## 功能概述

lalmax-nvr 支持两种目标检测接入方式，以及可选的多模态大模型分析：

| 模式 | 用途 | 延迟 | 成本 |
|------|------|------|------|
| **浏览器 ONNX** | 使用当前浏览器对 WebCodecs 直播画面做目标检测 | 取决于设备 | 免费 |
| **第三方 Webhook** | 由外部检测器处理摄像头流并回调检测结果 | 取决于服务 | 取决于服务 |
| **大模型分析** | 场景理解、异常分析、自然语言描述 | 2-10s | API 费用 |

浏览器 ONNX 和第三方 Webhook 是可选择的目标检测方式；多模态大模型可独立配置用于场景分析。

## 独立 AI 区域布控

`ai-detector` 可以独立部署。对启用布控的摄像头，检测器读取 NVR 发布的 RTSP，执行区域入侵规则，并把触发帧作为 JPEG 回传到 NVR 的事件中心。NVR 继续负责直播、录像和事件联动。

### 配置一条区域入侵规则

1. 在 NVR 中选择一台启用且有可用 RTSP 播放地址的摄像头，记下它的摄像头 ID。已推流但未登记的流，先在「流管理」中登记为摄像头。
2. 将下例保存为 `config/ai-rules.json`，把 `camera_id` 改为实际 ID。`points` 按多边形边界依次填写，画面左上角为 `[0, 0]`，右下角为 `[1, 1]`。规则检查检测框的中心点，首次观测到目标位于区域内或目标从外部进入时报警，持续停留期间同一轨迹只报一次。

   ```json
   {
     "rules": [
       {
         "id": "entrance-person",
         "camera_id": "front-door",
         "zone_id": "entrance",
         "label": "person",
         "points": [[0.45, 0.2], [0.95, 0.2], [0.95, 0.9], [0.45, 0.9]]
       }
     ]
   }
   ```

3. 为 NVR 和检测器设置同一个 `NVR_AI_ALARM_TOKEN`。`NVR_AUTH` 是用于读取摄像头列表和播放地址的 NVR HTTP Basic 凭据。以下命令用同一份 Compose 启动两个服务。

   ```sh
   export NVR_AI_RULES_PATH=./config/ai-rules.json
   export NVR_AI_ALARM_TOKEN="$(openssl rand -hex 32)"
   export NVR_AUTH="$(printf '%s' 'admin:your-nvr-password' | base64 | tr -d '\n')"
   docker compose -f docker-compose.ai.yml up -d --build
   ```

   单独部署检测器时，先把同一个报警令牌配置到 NVR 进程或容器，再用 `docker-compose.ai-detector.yml` 启动检测器。`NVR_URL` 指向检测器可访问的 NVR HTTP 地址。`NVR_RTSP_HOST` 可覆盖播放地址中的主机名，端口沿用 NVR 返回值。若 NVR 的 RTSP 启用了原生认证，配置 `RTSP_USER` 和 `RTSP_PASSWORD`。若启用了每流播放令牌，配置 `NVR_RTSP_PLAYBACK_TOKENS`，例如 `{"front-door-stream":"your-playback-token"}`，键为流 ID。

4. 进入「事件中心」，在「区域入侵」事件上点击「查看报警截图」。修改规则文件后重新创建或重启检测器容器。默认挂载的 `config/ai-rules.example.json` 没有启用规则。

启用「设置 → AI 检测」中的 Webhook 后端后，可在「AI 检测」页按摄像头查看最新上报的画面和帧内人数，再从近期记录打开某一帧的检测框、置信度与追踪 ID。

布控检测器使用 `POST /api/ai/alarms` 回传报警，使用专用 Bearer 令牌。事件中心同时支持现有的录像、PTZ 和 Webhook 联动。区域入侵规则根据 rebucca 的布控逻辑实现。

### 按现场画面调参

先用默认值和实际机位的白天、夜间片段验证。让多边形覆盖人员实际通过的位置。报警判断取检测框中心，检测框边缘擦到区域时，中心仍可能在区域外。观察同一目标在画面中有无稳定检测框，以及进入、停留、退出和再次进入的报警是否符合预期。

下列变量适用于两份 Docker Compose，也会影响同一检测器处理的各路摄像头。

| 环境变量 | 独立检测器默认值 | NVR 和检测器一起部署的默认值 | 调整用途 |
| --- | --- | --- | --- |
| `NVR_AI_YOLO_MODEL` | `yolov8n.pt` | `yolov8s.pt` | 使用包含 `person` 类别的检测权重。远处小目标漏检时，可以在算力允许的情况下试用更大的模型。 |
| `NVR_AI_CONFIDENCE` | `0.5` | `0.15` | YOLO 检测置信度阈值，取值 0–1。有误检时逐步上调，确实存在低置信度漏检时逐步下调。 |
| `NVR_AI_FRAME_SKIP` | `5` | `5` | 每 N 帧做一次推理，N 为正整数。快速通过窄区域时可先从 5 降到 3，同时观察多路并发的资源占用。 |
| `NVR_AI_NMS_THRESHOLD` | `0.4` | `0.4` | YOLO 的重叠框去重 IoU 阈值，取值 0–1。值越低，模型抑制重叠框越积极。 |

一次改一项，再用同一段视频复测。检测框连续出现但轨迹 ID 频繁变化时，优先检查遮挡和抽帧间隔。逐帧检测框数量反映该帧的识别结果，轨迹 ID 用来关联连续帧中的同一目标。区域入侵记录每次触发的报警。净进出或客流统计需要独立的有向越线规则与去重口径。

联调用固定机位行人视频、YOLOv8n 和 25 fps 输入。置信度 `0.28` 时，左上角为 `[0.40, 0.45]`、右下角为 `[0.80, 0.64]` 的区域在原视频 `3.52、3.84、5.44、7.04` 秒分别检出 `0、1、2、3` 个人员框。每 4 帧推理一次的 RTSP 回放收到两次预期入侵报警。把间隔加到 8 帧做离线轨迹回放时，其中一次短时进入被漏掉。[行人测试视频](https://commons.wikimedia.org/wiki/File:Video_Codec_Test_pedestrian_area_1080p25.y4m.webm)

可把以下样片参数加到 Docker Compose 读取的 `.env`，再用现场画面调整。

```dotenv
NVR_AI_YOLO_MODEL=yolov8n.pt
NVR_AI_CONFIDENCE=0.28
NVR_AI_FRAME_SKIP=4
NVR_AI_NMS_THRESHOLD=0.4
```

在已启动的部署中重新创建检测器，使新环境变量生效。单独部署检测器时，把命令中的文件名改成 `docker-compose.ai-detector.yml`。

```sh
docker compose -f docker-compose.ai.yml up -d --no-deps ai-detector
```

## 浏览器端推理

浏览器端模式使用 ONNX Runtime Web，在 Web Worker 中对 WebCodecs 播放器收到的画面推理。它不需要运行独立 YOLO 服务；ONNX 模型由 NVR 从数据目录提供。浏览器优先尝试 WebGPU，不可用时回退到 WASM。

1. 将兼容的 YOLOv11-nano COCO ONNX 模型放到 NVR 数据目录的 `models/yolo11n.onnx`。数据目录由 `storage.root_dir` 配置；Docker 部署时是挂载给 NVR 的数据目录。
2. 打开 **设置 → AI 检测**，启用 AI，选择 **浏览器端推理**，确认模型地址为 `/models/yolo11n.onnx` 并保存。
3. 在实时预览中选择 **WebCodecs** 播放协议。首次推理会下载模型；浏览器需要能访问 NVR 的 `/models/yolo11n.onnx` 和 `/ort/` 运行时资源。
4. 在 AI 检测页或事件中心查看结果。正向检测会发给 NVR 并归档为 AI 事件；同一摄像头、相同类别组合在 30 秒内会合并抑制重复事件。

可在设置中调整置信度、抽帧间隔和推理超时。当前默认值分别为 `0.3`、每 `3` 帧推理一次和 `30000` 毫秒。第三方检测服务可改选 **Webhook** 模式，继续通过 `POST /api/ai/webhook` 上报检测结果。

## 第三方检测器：Docker 部署

Docker 提供跨平台一致的环境，是最简单的部署方式。

### 前置要求

- 已安装 [Docker Desktop](https://www.docker.com/products/docker-desktop/)
- 至少 4GB 可用内存

### 快速开始

```bash
# 克隆仓库
git clone https://github.com/lalmax-pro/lalmax-nvr.git
cd lalmax-nvr

# 启动 AI 服务
docker compose -f docker-compose.ai.yml up -d
```

### 启用 YOLO 服务

编辑 `docker-compose.ai.yml`，取消注释 `yolo-service` 部分：

```yaml
services:
  # ... 现有服务 ...
  
  yolo-service:
    build:
      context: ./docker/yolo-service
      dockerfile: Dockerfile
    environment:
      - PORT=8080
      - MODEL=yolov8n.pt
      - CONFIDENCE=0.5
      - DEVICE=cpu
    ports:
      - "8080:8080"
    restart: unless-stopped
```

然后重启服务：

```bash
docker compose -f docker-compose.ai.yml up -d
```

### GPU 加速（NVIDIA）

使用 NVIDIA GPU 获得更快的推理速度：

1. 安装 [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/install-guide.html)

2. 编辑 `docker-compose.ai.yml`：

```yaml
  yolo-service:
    # ... 其他配置 ...
    deploy:
      resources:
        reservations:
          devices:
            - driver: nvidia
              count: 1
              capabilities: [gpu]
```

3. 重启服务

## 方案二：本地安装

### macOS 系统

#### 安装 Python 和依赖

```bash
# 安装 Homebrew（如果未安装）
/bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"

# 安装 Python
brew install python@3.11

# 安装 OpenCV 依赖
brew install opencv

# 创建虚拟环境
python3 -m venv ~/yolo-env
source ~/yolo-env/bin/activate

# 安装 Python 包
pip install ultralytics fastapi uvicorn pillow numpy opencv-python-headless
```

#### 运行 YOLO 服务

```bash
cd docker/yolo-service
python main.py
```

#### macOS 常见问题

如果遇到 OpenCV 错误：

```bash
# 安装带 GUI 支持的 OpenCV
brew install opencv
export OPENCV_VIDEOIO_PRIORITY_AVFOUNDATION=1
```

对于 M1/M2 Mac，确保使用 ARM 版本的 Python：

```bash
# 检查架构
uname -m  # 应显示 "arm64"

# 如果使用 Rosetta，重新安装 ARM 版 Python
arch -arm64 brew install python@3.11
```

### Linux 系统（Ubuntu/Debian）

#### 安装系统依赖

```bash
# 更新包列表
sudo apt update

# 安装 Python 和 OpenCV 依赖
sudo apt install -y python3.11 python3.11-venv python3-pip
sudo apt install -y libgl1-mesa-glx libglib2.0-0 libsm6 libxext6 libxrender-dev

# 安装 NVIDIA 驱动（如果使用 GPU）
sudo apt install -y nvidia-driver-535
sudo apt install -y nvidia-container-toolkit
```

#### 创建虚拟环境

```bash
python3 -m venv ~/yolo-env
source ~/yolo-env/bin/activate

pip install ultralytics fastapi uvicorn pillow numpy opencv-python-headless
```

#### 运行服务

进入服务目录并以前台方式启动 YOLO 服务：

```bash
cd /path/to/lalmax-nvr/docker/yolo-service
~/yolo-env/bin/python main.py
```

### Windows 系统

#### 安装 Python

1. 从 [python.org](https://www.python.org/downloads/) 下载 Python 3.11
2. 安装时勾选 "Add Python to PATH"

#### 安装依赖

以管理员身份打开 PowerShell：

```powershell
# 创建虚拟环境
python -m venv C:\yolo-env
C:\yolo-env\Scripts\Activate.ps1

# 安装包
pip install ultralytics fastapi uvicorn pillow numpy opencv-python
```

#### 运行 YOLO 服务

```powershell
cd docker\yolo-service
python main.py
```

#### 设置 Windows 服务

使用 [NSSM](https://nssm.cc/) 将服务注册为 Windows 服务：

```powershell
# 下载 NSSM
# 以管理员身份运行
nssm install YOLOService C:\yolo-env\python.exe main.py
nssm set YOLOService AppDirectory C:\path\to\lalmax-nvr\docker\yolo-service
nssm start YOLOService
```

## 配置大模型分析

### DeepSeek 配置

1. 在 [DeepSeek 开放平台](https://platform.deepseek.com/) 注册账号
2. 获取 API Key
3. 在 lalmax-nvr Web 界面：
   - 进入 设置 → AI 检测
   - 选择 "大模型分析" 作为后端
   - 启用多模态分析
   - 选择 "DeepSeek" 作为提供商
   - 输入 API Key

### OpenAI 配置

1. 从 [OpenAI Platform](https://platform.openai.com/) 获取 API Key
2. 在 lalmax-nvr Web 界面：
   - 进入 设置 → AI 检测
   - 选择 "大模型分析" 作为后端
   - 选择 "OpenAI" 作为提供商
   - 输入 API Key

### 自定义 Provider

对于兼容 OpenAI 接口的服务（通义千问、Kimi 等）：

1. 选择 "自定义" 作为提供商
2. 输入 API 端点 URL
3. 输入模型名称和 API Key

### 行为描述与风险判断

默认提示词要求模型用一句话描述截图中可见的场景。检测框、类别和分数随截图保存在结果中，供页面复核。`ai.multimodal.analysis_prompt` 可以直接设置业务需要的观察目标和输出语言。

需要模型返回风险等级时，可为支持结构化输出的视觉模型设置以下提示词。把行为判断限定在单帧可见的证据内。涉及持续时间、意图或前后经过时，证据不足应返回 `unknown`。

```yaml
ai:
  multimodal:
    analysis_prompt: >-
      用中文描述截图中可直接观察到的人物动作，仅返回 JSON 对象。
      analysis 为一句观察描述，risk_level 为 normal、caution、warning、danger 或 unknown，
      evidence 为支撑风险等级的画面细节字符串数组。无法从当前截图判断风险时，
      将 risk_level 设为 unknown，将 evidence 设为空数组。
```

页面显示带证据的结构化风险等级。普通文本和证据不足的结果显示为「未判定」。检测框中的百分比对应 YOLO 的单目标检测分数。

## 环境检测

lalmax-nvr 会在启动时自动检测可用的 AI 服务。查看状态：

- **Web 界面**：设置 → AI 检测 → 服务状态
- **API 接口**：`GET /api/ai/status`

### 检测逻辑

```
┌─────────────────────────────────────────────────────────────┐
│                    AI 服务检测流程                            │
├─────────────────────────────────────────────────────────────┤
│  1. 检查配置的 YOLO 服务端点                                  │
│  2. 检查大模型 API 连接性                                     │
│  3. 报告状态和可用功能                                        │
└─────────────────────────────────────────────────────────────┘
```

### 状态说明

| 状态 | 含义 |
|------|------|
| `available: true` | 服务就绪 |
| `available: false` | 服务未配置或不可达 |
| `backend: "disabled"` | AI 未启用 |

## 性能优化

### YOLO 模型选择

| 模型 | 速度 | 精度 | 适用场景 |
|------|------|------|----------|
| yolov8n.pt | 最快 | 较低 | 树莓派、实时场景 |
| yolov8s.pt | 快 | 良好 | 通用场景 |
| yolov8m.pt | 中等 | 较好 | 平衡选择 |
| yolov8l.pt | 慢 | 高 | 精度要求高 |
| yolov8x.pt | 最慢 | 最高 | 最高精度 |

### 帧率跳过设置

在 设置 → AI 检测 中调整：
- **1**：每帧都检测（CPU 占用高）
- **3**：每 3 帧检测一次（平衡）
- **10**：每 10 帧检测一次（CPU 占用低）

### 置信度阈值

- **0.3**：检测更多，误报更多
- **0.5**：平衡（推荐）
- **0.7**：检测更少，误报更少

## 故障排除

### YOLO 服务无法启动

```bash
# 查看日志
docker logs yolo-service

# 常见问题：
# 1. 端口被占用
lsof -i :8080

# 2. 内存不足
docker stats

# 3. 模型下载失败
docker exec yolo-service ls -la /root/.cache/ultralytics/
```

### 大模型 API 错误

```bash
# 测试 DeepSeek API
curl -X POST https://api.deepseek.com/v1/chat/completions \
  -H "Authorization: Bearer YOUR_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"deepseek-chat","messages":[{"role":"user","content":"hello"}]}'

# 查看 NVR 日志
docker logs lalmax-nvr | grep -i "ai\|multimodal"
```

### 性能问题

```bash
# 监控 CPU 使用
docker stats

# 检查推理时间
curl http://localhost:8080/api/detect -X POST -d '{"frame":"base64..."}'

# 降低帧率跳过设置
```

## API 参考

### YOLO 服务端点

| 端点 | 方法 | 说明 |
|------|------|------|
| `/health` | GET | 健康检查 |
| `/api/detect` | POST | 目标检测 |
| `/api/models` | GET | 列出可用模型 |
| `/api/labels` | GET | 列出支持的标签 |

### 检测请求

```json
{
  "frame": "base64编码的图片",
  "camera_id": "cam-1",
  "timestamp": 1234567890,
  "confidence": 0.5
}
```

### 检测响应

```json
{
  "detections": [
    {
      "label": "person",
      "confidence": 0.95,
      "box": [0.1, 0.2, 0.3, 0.4]
    }
  ],
  "processing_time_ms": 45.2
}
```

## 相关文档

- [摄像头配置指南](camera-guide.md)
- [配置参考](configuration.md)
- [API 参考](api-reference.md)
