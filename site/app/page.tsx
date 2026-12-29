import Image from "next/image";

const basePath = process.env.NEXT_PUBLIC_BASE_PATH ?? "";

const capabilities = [
  {
    number: "01",
    title: "直播与录像共用一路流",
    text: "内嵌模式下，直播和录像可订阅同一个流组。修改录像计划时，正在观看的直播可以继续播放。",
  },
  {
    number: "02",
    title: "多源设备与流接入",
    text: "用 ONVIF 发现摄像头，通过 RTSP 拉流。也可接收 RTMP、SRT、WHIP 和 JT1078 推流，或接入 IPTV、Emby 与小米摄像头。",
  },
  {
    number: "03",
    title: "多协议实时预览",
    text: "浏览器可选 WebCodecs、fMP4、WebRTC、FLV 和 HLS。其他播放器可直接使用流详情中的 RTSP 或 RTMP 地址。",
  },
  {
    number: "04",
    title: "GB28181 国标能力",
    text: "注册国标设备、同步通道目录，点播实时画面或检索设备录像。SIP VoIP 还可连接电话、门禁与 PBX。",
  },
  {
    number: "05",
    title: "计划录像与连续回放",
    text: "按流配置连续、定时、事件或自适应录像。沿时间轴跨文件回看，锁定需要长期保留的片段。",
  },
  {
    number: "06",
    title: "AI 检测与事件联动",
    text: "支持浏览器 ONNX、Webhook 检测与可选多模态分析；事件可联动录像、Webhook 和云台预置位。",
  },
  {
    number: "07",
    title: "健康监控与自愈",
    text: "提供多层健康探测、事件记录与可配置的自动修复；结合指标、日志和 OpenTelemetry 定位异常。",
  },
  {
    number: "08",
    title: "跨平台部署",
    text: "Docker、预构建二进制与源码构建，覆盖 Linux、macOS、Windows 和 ARM；核心服务无需 CGO，可选媒体工具按需安装。",
  },
  {
    number: "09",
    title: "Home Assistant 与集成",
    text: "将流发布为 HA 摄像头，支持事件、录像、PTZ 与可选 WebRTC；并提供 MQTT、DLNA、WebDAV / FTP 等集成。",
  },
];

const gbItems = [
  {
    tag: "DEVICE MGMT",
    title: "设备注册与目录管理",
    text: "设备通过 REGISTER 接入，支持通道目录、在线状态、业务分组与行政区划管理。",
  },
  {
    tag: "CASCADE",
    title: "多级平台级联",
    text: "作为下级平台向国标平台注册，支持级联转发与跨域互通。",
  },
  {
    tag: "PLAYBACK",
    title: "录像回放与下载",
    text: "按时间范围检索国标设备录像，支持回放控制与文件下载。",
  },
  {
    tag: "INTERCOM",
    title: "语音对讲与报警",
    text: "双向语音对讲通道，设备报警上送平台，事件联动可配置。",
  },
];

const specRows = [
  { k: "运行时", v: "Go 1.26 · 核心单二进制 · CGO_ENABLED=0" },
  { k: "数据库", v: "SQLite · PostgreSQL · MySQL" },
  { k: "媒体引擎", v: "嵌入式 lal / lalmax · 统一接入与分发" },
  { k: "录像", v: "MP4 分段 · 连续 VOD · 保留与锁定" },
  { k: "内容源", v: "IPTV / M3U · Emby · 本地上传视频" },
  { k: "可观测", v: "Prometheus · OpenTelemetry · 健康事件" },
  { k: "集成", v: "Home Assistant · MQTT · DLNA · WebDAV / FTP" },
  { k: "授权", v: "MIT License · 开源可商用" },
];

const specChips = [
  "Linux", "macOS", "Windows", "ARM / 树莓派", "x86_64", "Docker",
];

const protocols = [
  "RTSP", "ONVIF", "GB28181", "JT1078", "SIP VoIP", "RTMP", "SRT", "WHIP / WHEP",
  "WebRTC", "HLS", "HTTP-FLV", "fMP4", "WebCodecs", "IPTV", "小米 P2P",
];

const wikiUrl = "https://github.com/lalmax-pro/lalmax-nvr/wiki";

export default function Home() {
  return (
    <main>
      {/* 导航 */}
      <nav className="nav wrap">
        <a className="brand" href="#top">
          <span className="brand-mark">
            <i />
            <i />
            <i />
          </span>
          <span>
            lalmax<span className="brand-accent">-nvr</span>
          </span>
        </a>
        <div className="nav-links">
          <a href="#features">能力</a>
          <a href="#gb">国标</a>
          <a href="#architecture">架构</a>
          <a href={wikiUrl} target="_blank" rel="noreferrer">知识库</a>
          <a href="#quickstart">快速开始</a>
          <a href={`${basePath}/docs/`}>API</a>
        </div>
        <a
          className="nav-github"
          href="https://github.com/lalmax-pro/lalmax-nvr"
          target="_blank"
          rel="noreferrer"
        >
          GitHub ↗
        </a>
      </nav>

      {/* Hero */}
      <section className="hero wrap" id="top">
        <div className="hero-copy">
          <p className="eyebrow">
            <span /> OPEN SOURCE · NVR
          </p>
          <h1>
            接入摄像头，
            <br />
            <span>直播与录像</span>一起管。
          </h1>
          <p className="hero-lede">
            lalmax-nvr 是开源的网络视频录像机。用浏览器查看多路实时画面，按计划或事件保存录像，再从时间轴找到需要的片段。
          </p>
          <div className="hero-actions">
            <a className="button primary" href="#quickstart">
              快速开始
            </a>
            <a
              className="button quiet"
              href="https://github.com/lalmax-pro/lalmax-nvr"
              target="_blank"
              rel="noreferrer"
            >
              查看源码 ↗
            </a>
          </div>
          <div className="hero-proof">
            <div>
              <b>单二进制</b>
              <span>核心服务 · CGO_ENABLED=0</span>
            </div>
            <div>
              <b>多协议</b>
              <span>WebRTC · WebCodecs · HLS / FLV</span>
            </div>
            <div>
              <b>MIT</b>
              <span>开源可商用</span>
            </div>
          </div>
        </div>
        <div className="hero-visual">
          <div className="hero-screenshot">
            <div className="browser-bar">
              <span className="browser-dot red" />
              <span className="browser-dot yellow" />
              <span className="browser-dot green" />
              <span className="browser-url">localhost:9090</span>
            </div>
            <Image unoptimized width={1440} height={900} loading="eager" src={`${basePath}/dashboard.jpg`} alt="lalmax-nvr 控制台预览" />
          </div>
        </div>
      </section>

      {/* 协议条 */}
      <section className="protocols">
        <div className="wrap protocols-inner">
          <span className="protocols-label">支持协议</span>
          {protocols.map((p) => (
            <span key={p}>{p}</span>
          ))}
        </div>
      </section>

      {/* 核心能力 */}
      <section className="section wrap" id="features">
        <div className="section-head">
          <p className="eyebrow">
            <span /> 核心能力
          </p>
          <h2>从接入设备到回看录像</h2>
          <p>
            摄像头负责提供画面，流可以独立播放。为需要留存的流设置录像计划，或按事件保存相关片段。
          </p>
        </div>
        <div className="capability-grid">
          {capabilities.map((item) => (
            <article className="capability" key={item.number}>
              <div className="capability-num">{item.number}</div>
              <h3>{item.title}</h3>
              <p>{item.text}</p>
            </article>
          ))}
        </div>
      </section>

      {/* 国标 + 规格 合并区 */}
      <section className="feature-band" id="gb">
        <div className="wrap">
          <div className="section-head">
            <p className="eyebrow">
              <span /> GB28181 · 国标能力
            </p>
            <h2>管理国标设备与通道</h2>
            <p>
              设备通过 SIP 注册并上报通道目录。发起点播后，设备向媒体服务推送 PS/RTP。可用的回放、下载与对讲功能取决于设备支持。
            </p>
          </div>
          <div className="gb-grid">
            {gbItems.map((item) => (
              <div className="gb-item" key={item.tag}>
                <em>{item.tag}</em>
                <b>{item.title}</b>
                <p>{item.text}</p>
              </div>
            ))}
          </div>

          <div className="specs-grid">
            <div>
              <h3>技术规格</h3>
              <p className="specs-desc">
                核心服务由 Go 实现并禁用 CGO，媒体引擎与 Web 控制台随同一个可执行文件分发。默认使用纯 Go SQLite，也可连接 PostgreSQL / MySQL；可选转码、快照与媒体检测按需使用 FFmpeg / GStreamer。
              </p>
              <div className="spec-chips">
                {specChips.map((c) => (
                  <span key={c}>{c}</span>
                ))}
              </div>
            </div>
            <div className="spec-list">
              {specRows.map((row) => (
                <div className="spec-row" key={row.k}>
                  <span>{row.k}</span>
                  <span>{row.v}</span>
                </div>
              ))}
            </div>
          </div>
        </div>
      </section>

      {/* 架构 */}
      <section className="architecture wrap" id="architecture">
        <div className="section-head">
          <p className="eyebrow"><span /> 内嵌模式</p>
          <h2>直播与录像共用输入</h2>
          <p>直播直接从流组获取画面。录像调度器根据计划和事件控制写盘，片段保存后才写入索引。回放时，系统按时间找到对应文件。</p>
        </div>
        <figure className="arch-figure">
          <a href={`${basePath}/architecture.html`} aria-label="在交互图中查看直播、录像与回放路径">
            <Image unoptimized src={`${basePath}/architecture.svg`} width={902} height={460} loading="lazy"
              alt="摄像头与推流端进入 lalmax 流组，直播与组录像分别订阅，录像文件和数据库索引共同支持回放" />
          </a>
          <figcaption>
            <span>适用于内嵌模式的 H.264 / H.265 组录像</span>
            <a href={`${basePath}/architecture.html`}>打开交互图 →</a>
            <a href={`${wikiUrl}/Architecture`}>架构与端口 →</a>
            <a href={`${wikiUrl}/Project-Structure`}>项目结构 →</a>
          </figcaption>
        </figure>
      </section>

      {/* 快速开始 */}
      <section className="quickstart" id="quickstart">
        <div className="wrap">
          <div className="section-head">
            <p className="eyebrow">
              <span /> 快速开始
            </p>
            <h2>从启动到第一段录像</h2>
            <p>
              选择一种方式启动，打开 http://localhost:9090。接入摄像头后先确认直播有画面，再为该流创建录像计划。首段关闭后，就能在时间轴上回看。
            </p>
          </div>
          <div className="qs-grid">
            <div className="code-block">
              <span className="comment"># Docker Compose · 在仓库根目录运行</span>
              {"\n"}
              <span className="cmd">$</span> docker compose up -d
              {"\n"}
              <span className="comment"># 浏览器打开 http://localhost:9090 完成初始化</span>
            </div>
            <div className="code-block">
              <span className="comment"># 解压发布包，在 Linux / macOS 下将程序改名为 lalmax-nvr</span>
              {"\n"}
              <span className="cmd">$</span> mkdir -p config
              {"\n"}
              <span className="cmd">$</span> ./lalmax-nvr init --data-dir ./data --config config/lalmax-nvr.yaml
              {"\n"}
              <span className="cmd">$</span> ./lalmax-nvr -config config/lalmax-nvr.yaml
              {"\n"}
              <span className="comment"># init 时按提示设置密码，已有配置跳过 init</span>
            </div>
          </div>
          <div className="quickstart-links">
            <a href={`${wikiUrl}/Getting-Started`} target="_blank" rel="noreferrer">安装与首次录像 →</a>
            <a href="https://github.com/lalmax-pro/lalmax-nvr/releases">下载发布包 →</a>
            <a href={`${wikiUrl}/Troubleshooting`}>排查播放与录像问题 →</a>
            <a href={`${basePath}/docs/`}>浏览 OpenAPI 文档 →</a>
          </div>
        </div>
      </section>

      {/* CTA */}
      <section className="start wrap">
        <p className="eyebrow">
          <span /> 开源可用
        </p>
        <h2>在自己的设备上运行 lalmax-nvr</h2>
        <div className="start-actions">
          <a
            className="button primary"
            href="https://github.com/lalmax-pro/lalmax-nvr"
            target="_blank"
            rel="noreferrer"
          >
            前往 GitHub ↗
          </a>
          <a className="button quiet" href={wikiUrl} target="_blank" rel="noreferrer">
            打开技术知识库 →
          </a>
        </div>
        <p>MIT License · 社区共建 · 欢迎 Star 和 Issue</p>
      </section>

      {/* footer */}
      <footer className="footer wrap">
        <a className="brand" href="#top">
          <span className="brand-mark">
            <i />
            <i />
            <i />
          </span>
          <span>
            lalmax<span className="brand-accent">-nvr</span>
          </span>
        </a>
        <a href={wikiUrl} target="_blank" rel="noreferrer">技术知识库</a>
        <a href={`${basePath}/docs/`}>API 文档</a>
        <a href={`${basePath}/terms/`}>用户协议</a>
        <a href={`${basePath}/privacy/`}>隐私政策</a>
        <span>Built on the lal / lalmax media stack</span>
        <span>© {new Date().getFullYear()} lalmax-nvr</span>
      </footer>
    </main>
  );
}
