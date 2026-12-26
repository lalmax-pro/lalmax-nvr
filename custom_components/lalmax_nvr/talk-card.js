// HA's camera card supplies the return audio. The microphone uses a separate,
// short-lived socket and never receives the NVR account or camera address.
class LalmaxTalkCard extends HTMLElement {
  constructor() {
    super();
    this.attachShadow({ mode: "open" }).innerHTML = `
      <style>
        :host{display:block}
        section{display:flex;align-items:center;gap:12px;padding:14px 16px}
        button{border:none;border-radius:20px;background:var(--primary-color,#0079bd);color:var(--text-primary-color,white);font:inherit;font-weight:600;min-height:42px;padding:0 18px;cursor:pointer}
        button[aria-pressed=true]{background:var(--error-color,#bc3333)}
        button:disabled{opacity:.5;cursor:default}
        output{color:var(--secondary-text-color);font-size:13px}
      </style>
      <ha-card><div></div><section><button type="button"></button><output aria-live="polite"></output></section></ha-card>`;
    this.button = this.shadowRoot.querySelector("button");
    this.output = this.shadowRoot.querySelector("output");
    this.button.onclick = () => (this.session ? this.stop() : this.start());
    this.hide = () => {
      if (document.hidden) this.stop();
    };
  }

  connectedCallback() {
    document.addEventListener("visibilitychange", this.hide);
  }
  disconnectedCallback() {
    document.removeEventListener("visibilitychange", this.hide);
    this.stop();
  }

  setConfig(config) {
    if (!config.entity?.startsWith("camera."))
      throw new Error("Select a camera entity");
    this.stop();
    this.config = config;
    window.loadCardHelpers().then((helpers) => {
      if (this.config !== config) return;
      this.camera = helpers.createCardElement({
        type: "picture-entity",
        entity: config.entity,
        camera_view: "live",
      });
      if (this.home) this.camera.hass = this.home;
      this.shadowRoot.querySelector("div").replaceChildren(this.camera);
    });
  }

  set hass(hass) {
    this.home = hass;
    if (this.camera) this.camera.hass = hass;
    const camera = hass.states[this.config.entity];
    const available =
      hass.user?.is_admin &&
      camera?.attributes.talk_supported &&
      camera.state !== "unavailable";
    if (!available && this.session) this.stop();
    this.button.disabled = !available;
    if (!this.session)
      this.button.textContent = this.text("开始对讲", "Start talking");
    if (!available)
      this.output.textContent = this.text(
        "需要管理员和支持对讲的在线设备",
        "An online talk camera and administrator access are required",
      );
    else if (!this.session && !this.failed)
      this.output.textContent = this.text(
        "打开预览声音收听",
        "Unmute the preview to listen",
      );
  }

  text(zh, en) {
    return this.home?.language?.startsWith("zh") ? zh : en;
  }

  stop(failed = false) {
    const s = this.session;
    this.session = null;
    this.failed = failed;
    if (s) {
      clearTimeout(s.timer);
      s.mic?.getTracks().forEach((t) => t.stop());
      s.socket?.close();
      s.processor?.disconnect();
      s.audio?.close();
      s.encoder?.close();
    }
    this.button.setAttribute("aria-pressed", "false");
    this.button.textContent = this.text("开始对讲", "Start talking");
    this.output.textContent = failed
      ? this.text(
          "已断开，请检查麦克风、权限和设备",
          "Disconnected. Check microphone, permissions and device.",
        )
      : "";
  }

  async start() {
    const s = (this.session = {});
    const fail = () => {
      if (this.session === s) this.stop(true);
    };
    this.button.setAttribute("aria-pressed", "true");
    this.button.textContent = this.text("结束对讲", "Stop talking");
    this.output.textContent = this.text("正在连接…", "Connecting…");
    s.timer = setTimeout(fail, 45000);
    try {
      const mic = await navigator.mediaDevices.getUserMedia({
        audio: {
          channelCount: 1,
          echoCancellation: true,
          noiseSuppression: true,
        },
      });
      if (this.session !== s) {
        mic.getTracks().forEach((t) => t.stop());
        return;
      }
      s.mic = mic;
      mic.getAudioTracks()[0].onended = fail;
      const { path } = await this.home.callWS({
        type: "auth/sign_path",
        path: "/api/lalmax_nvr/talk/" + encodeURIComponent(this.config.entity),
        expires: 30,
      });
      if (this.session !== s) return;
      const url = new URL(path, location.href);
      url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
      const socket = (s.socket = new WebSocket(url));
      socket.onclose = socket.onerror = fail;
      socket.onmessage = async (e) => {
        if (this.session !== s || s.audio) return;
        try {
          const { codec } = JSON.parse(e.data);
          const encoder = await createTalkAudioEncoder(
            codec,
            (packet) => {
              if (this.session !== s || socket.readyState !== 1) return;
              if (socket.bufferedAmount > 16000) {
                fail();
                return;
              }
              socket.send(packet);
            },
            fail,
          );
          if (this.session !== s) {
            encoder.close();
            return;
          }
          s.encoder = encoder;
          const audio = (s.audio = new AudioContext({
            sampleRate: encoder.sampleRate,
          }));
          if (audio.sampleRate !== encoder.sampleRate)
            throw new Error("Unsupported sample rate");
          await audio.resume();
          if (this.session !== s) return;
          const processor = (s.processor = audio.createScriptProcessor(
            1024,
            1,
            1,
          ));
          processor.onaudioprocess = (frame) => {
            try {
              encoder.push(frame.inputBuffer.getChannelData(0));
            } catch {
              fail();
            }
          };
          audio.createMediaStreamSource(mic).connect(processor);
          processor.connect(audio.destination);
          clearTimeout(s.timer);
          this.output.textContent = this.text("麦克风已开启", "Microphone on");
        } catch {
          fail();
        }
      };
    } catch {
      fail();
    }
  }
}

if (!customElements.get("lalmax-talk-card"))
  customElements.define("lalmax-talk-card", LalmaxTalkCard);
// MISS speakers consume raw 40 ms frames, never WebM/Ogg containers.
export const MISS_PCM = 1024;
export const MISS_PCMA = 1027;
export const MISS_OPUS = 1032;

function linearToALaw(sample) {
  let pcm = Math.trunc(
    Math.max(-1, Math.min(1, sample)) * (sample < 0 ? 32768 : 32767),
  );
  const mask = pcm >= 0 ? 0xd5 : 0x55;
  if (pcm < 0) pcm = -pcm - 1;
  let compressed;
  if (pcm < 256) compressed = pcm >> 4;
  else {
    let exponent = 7;
    for (let bit = 0x4000; (pcm & bit) === 0 && exponent > 0; bit >>= 1)
      exponent--;
    compressed = (exponent << 4) | ((pcm >> (exponent + 3)) & 0x0f);
  }
  return (compressed ^ mask) & 0xff;
}

export async function createTalkAudioEncoder(codec, send, onError) {
  if (![MISS_PCM, MISS_PCMA, MISS_OPUS].includes(codec))
    throw new Error("unsupported_codec");
  const sampleRate = codec === MISS_OPUS ? 48000 : 8000;
  const frameSamples = sampleRate * 0.04;
  const frame = new Float32Array(frameSamples);
  let used = 0,
    timestamp = 0,
    closed = false;
  let encoder = null;
  const globals = globalThis;

  if (codec === MISS_OPUS) {
    if (!globals.AudioEncoder || !globals.AudioData)
      throw new Error("unsupported_codec");
    // https://www.w3.org/TR/webcodecs-opus-codec-registration/
    const config = {
      codec: "opus",
      sampleRate,
      numberOfChannels: 1,
      bitrate: 32000,
      opus: { format: "opus", frameDuration: 40000 },
    };
    const support = await globals.AudioEncoder.isConfigSupported(config);
    if (!support.supported) throw new Error("unsupported_codec");
    encoder = new globals.AudioEncoder({
      output: (chunk) => {
        if (closed) return;
        const packet = new ArrayBuffer(chunk.byteLength);
        chunk.copyTo(packet);
        send(packet);
      },
      error: (error) => {
        if (!closed) onError(error);
      },
    });
    try {
      encoder.configure(config);
    } catch (error) {
      encoder.close();
      throw error;
    }
  }

  return {
    sampleRate,
    push(samples) {
      if (closed) return;
      for (let offset = 0; offset < samples.length && !closed; ) {
        const count = Math.min(frameSamples - used, samples.length - offset);
        frame.set(samples.subarray(offset, offset + count), used);
        used += count;
        offset += count;
        if (used !== frameSamples) continue;
        used = 0;
        if (codec === MISS_OPUS) {
          if (encoder.encodeQueueSize > 4) {
            onError(new Error("audio_backpressure"));
            return;
          }
          const data = new globals.AudioData({
            format: "f32",
            sampleRate,
            numberOfFrames: frameSamples,
            numberOfChannels: 1,
            timestamp,
            data: frame,
          });
          try {
            encoder.encode(data);
          } finally {
            data.close();
          }
          timestamp += 40000;
        } else if (codec === MISS_PCM) {
          const packet = new ArrayBuffer(frameSamples * 2);
          const view = new DataView(packet);
          for (let i = 0; i < frameSamples; i++) {
            const value = Math.max(-1, Math.min(1, frame[i]));
            view.setInt16(
              i * 2,
              Math.trunc(value * (value < 0 ? 32768 : 32767)),
              true,
            );
          }
          send(packet);
        } else {
          send(Uint8Array.from(frame, linearToALaw).buffer);
        }
      }
    },
    close() {
      closed = true;
      if (encoder && encoder.state !== "closed") encoder.close();
    },
  };
}
