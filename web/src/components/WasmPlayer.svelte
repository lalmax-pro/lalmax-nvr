<script lang="ts">
  import { onDestroy, onMount, getContext, untrack } from 'svelte';
  import { t } from '$lib/i18n';
  import { Maximize, Minimize, AlertCircle, RefreshCw, Volume2, VolumeX } from 'lucide-svelte';
  import { getAuthHeader } from '$lib/api';
  import type { StreamState } from '$lib/hls-errors';
  import { getPlaybackTier, detectWebCodecs, detectWebGL2 } from '$lib/webcodecs-player/capabilities';
  import { decodeVideoFrame } from '$lib/webcodecs-player/protocol';
  import { AudioPlayer, audioSupported } from '$lib/webcodecs-player/audio';
  import { ConnectionManager, type ConnectionState } from '$lib/webcodecs-player/connection';
  import type { ReconnectCoordinator } from '$lib/reconnect-coordinator.svelte';
  import type { PlaybackQualitySession } from '$lib/playback-quality';
import { WebGPURenderer } from '$lib/webgpu-renderer';
  import AiOverlay from './AiOverlay.svelte';
  import type { Detection } from '$lib/ai-detection/inference';
import { registerBrowserDetector, detectBrowserFrame, disposeBrowserDetector } from '$lib/ai-detection/inference-client';
import { getAiBackendConfig } from '$lib/api/ai';

  let {
    cameraId,
    cameraName,
    showNameBar = true,
    expanded = false,
    tabVisible = true,
    wsPath = '',
    onFallbackNeeded,
    qoe,
  }: {
    cameraId: string;
    cameraName: string;
    showNameBar?: boolean;
    expanded?: boolean;
    tabVisible?: boolean;
    wsPath?: string;
    onFallbackNeeded?: (fallback: 'hls') => void;
    qoe?: PlaybackQualitySession;
  } = $props();

  // Reconnection coordinator from Dashboard context
  const coordinator = getContext<ReconnectCoordinator | undefined>('reconnect-coordinator');

  type PlayerState = StreamState | 'loading' | 'disconnected' | 'offline';

  let streamState: PlayerState = $state('loading');
  let canvasEl: HTMLCanvasElement | undefined = $state();
  let unsupportedMsg: string | null = $state(null);
  let destroyed = false;

  // WebGL2 rendering
  let gl: WebGL2RenderingContext | null = null;
  let glProgram: WebGLProgram | null = null;
  let glTexture: WebGLTexture | null = null;
  let glVao: WebGLVertexArrayObject | null = null;

// WebGPU renderer (tier 1)
let webgpuRenderer: WebGPURenderer | null = null;

  // Connection manager (WebSocket + reconnect + zombie detection)
  let cm: ConnectionManager | null = null;

  // Web Worker
  let worker: Worker | null = null;

  // Audio playback (optional — only when the stream carries an audio track)
  let audioPlayer: AudioPlayer | null = null;
  let audioAvailable = $state(false);
  let audioMuted = $state(true);

  // Freeze frame — prevents black flash during reconnection
  let frozenFrameUrl: string | null = $state(null);
  let showFrozenFrame = $state(false);
  let freezeClearTimer: ReturnType<typeof setTimeout> | null = null;
  let lastTabVisible = true;
  // AI detection overlay state
  let detections: Detection[] = $state([]);
  let aiOverlayVisible = $derived(detections.length > 0);
  let canvasWidth = $state(0);
  let canvasHeight = $state(0);
  let browserAI = $state(false);
  let aiFrameBusy = false;
  let aiInitError = $state('');
  let lastAIEventAt = 0;
  // Decode error tracking for mid-stream fallback
  let decodeErrorCount = 0;
  const MAX_DECODE_ERRORS = 10;
  let decodeErrorTimer: ReturnType<typeof setTimeout> | null = null;

  const qualitySampleIntervalMs = 1000;
  const qualityStallThresholdMs = 1000;
  let qualityAttempt = 0;
  let qualityAttemptPrepared = false;
  let qualityAttemptFailed = false;
  let qualityHasFrame = false;
  let qualityWaiting = false;
  let qualityLastFrameAt: number | null = null;
  let qualitySampleAt = 0;
  let qualityRenderedFrames = 0;
  let qualityTimer: ReturnType<typeof setInterval> | null = null;
  let onQualityFrameRendered: (() => void) | undefined;

  function startQualityAttempt(recovery: boolean) {
    if (!qoe) return;
    const session = qoe;
    const attempt = ++qualityAttempt;
    qualityAttemptFailed = false;
    qualityHasFrame = false;
    qualityWaiting = false;
    qualityLastFrameAt = null;
    session.startAttempt({ recovery });
    onQualityFrameRendered = () => {
      if (destroyed || attempt !== qualityAttempt || qualityAttemptFailed || document.hidden || !tabVisible) return;
      const now = performance.now();
      qualityLastFrameAt = now;
      if (!qualityHasFrame) qualitySampleAt = now;
      qualityRenderedFrames++;
      if (!qualityHasFrame || qualityWaiting) {
        qualityHasFrame = true;
        qualityWaiting = false;
        session.markFrame();
      }
    };
    startQualitySampling(session);
  }

  function prepareQualityAttempt() {
    if (!qoe) return;
    startQualityAttempt(false);
    qualityAttemptPrepared = true;
  }

  function startQualitySampling(session: PlaybackQualitySession) {
    stopQualitySampling();
    if (qualityAttempt === 0 || qualityAttemptFailed || !tabVisible || document.hidden) return;
    qualitySampleAt = performance.now();
    qualityRenderedFrames = 0;
    qualityTimer = setInterval(() => {
      if (!tabVisible || document.hidden) return;
      const now = performance.now();
      if (qualityLastFrameAt !== null && now - qualityLastFrameAt >= qualityStallThresholdMs && !qualityWaiting) {
        qualityWaiting = true;
        session.markWaiting();
      }
      const elapsed = now - qualitySampleAt;
      if (elapsed < qualitySampleIntervalMs) return;
      if (qualityHasFrame) {
        session.setMetrics({ renderFps: qualityRenderedFrames * 1000 / elapsed });
      }
      worker?.postMessage({ type: 'quality-sample', attempt: qualityAttempt });
      qualitySampleAt = now;
      qualityRenderedFrames = 0;
    }, 250);
  }

  function stopQualitySampling() {
    if (qualityTimer !== null) {
      clearInterval(qualityTimer);
      qualityTimer = null;
    }
  }

  function pauseQualitySampling() {
    stopQualitySampling();
    qualityLastFrameAt = null;
    qualityWaiting = false;
    qoe?.markResumed();
  }

  function failQualityAttempt() {
    if (!qoe || qualityAttemptFailed || !tabVisible || document.hidden) return;
    qualityAttemptFailed = true;
    stopQualitySampling();
    qoe.markFailure();
  }

  $effect(() => {
    const session = qoe;
    const visible = tabVisible;
    if (!session) return;
    const updateVisibility = () => {
      if (!visible || document.hidden) pauseQualitySampling();
      else startQualitySampling(session);
    };
    updateVisibility();
    document.addEventListener('visibilitychange', updateVisibility);
    return () => document.removeEventListener('visibilitychange', updateVisibility);
  });

  onMount(() => {
    let cancelled = false;
    void getAiBackendConfig().then(async (config) => {
      if (cancelled || !config.enabled || config.backend !== 'browser') return;
      try {
        await registerBrowserDetector(cameraId, config.model_url || '/models/yolo11n.onnx', config.inference_timeout_ms, {
          confidenceThreshold: config.confidence_threshold,
          frameSkip: Math.max(1, config.frame_skip_rate),
        });
        if (!cancelled) browserAI = true;
      } catch (error) {
        if (!cancelled) aiInitError = error instanceof Error ? error.message : String(error);
      }
    }).catch((error) => {
      if (!cancelled) aiInitError = error instanceof Error ? error.message : String(error);
    });
    return () => { cancelled = true; };
  });

  function analyzeFrame(frame: VideoFrame) {
    if (!browserAI || aiFrameBusy) return;
    aiFrameBusy = true;
    const width = frame.displayWidth;
    const height = frame.displayHeight;
    try {
      void detectBrowserFrame(cameraId, frame.clone()).then((results) => {
        detections = results;
        if (results.length > 0 && Date.now() - lastAIEventAt >= 30000) {
          lastAIEventAt = Date.now();
          const headers: Record<string, string> = { 'Content-Type': 'application/json' };
          const auth = getAuthHeader();
          if (auth) headers.Authorization = auth;
          const body = {
            camera_id: cameraId,
            timestamp: Date.now(),
            detections: results.map((d) => ({
              label: d.label,
              confidence: d.confidence,
              box: [d.bbox[0] / width, d.bbox[1] / height, (d.bbox[2] - d.bbox[0]) / width, (d.bbox[3] - d.bbox[1]) / height],
            })),
          };
          void fetch('/api/ai/webhook', { method: 'POST', headers, body: JSON.stringify(body) }).catch(() => {});
        }
      }).catch((error) => {
        if (import.meta.env.DEV) console.warn('[WasmPlayer] browser AI inference failed:', error);
      }).finally(() => { aiFrameBusy = false; });
    } catch {
      frame.close();
      aiFrameBusy = false;
    }
  }

  // ─── Freeze frame helpers ──────────────────────────────────────────────

  function captureFreezeFrame() {
    if (!canvasEl) return;
    if (frozenFrameUrl) URL.revokeObjectURL(frozenFrameUrl);
    try {
      frozenFrameUrl = canvasEl.toDataURL('image/jpeg', 0.8);
      showFrozenFrame = true;
    } catch {
      // canvas may be empty
    }
  }

  function clearFreezeFrame() {
    if (freezeClearTimer) { clearTimeout(freezeClearTimer); freezeClearTimer = null; }
    showFrozenFrame = false;
    freezeClearTimer = setTimeout(() => {
      frozenFrameUrl = null;
      freezeClearTimer = null;
    }, 350);
  }

  // ─── State dispatch ────────────────────────────────────────────────────

  function dispatchStateChange(state: PlayerState) {
    const event = new CustomEvent('statechange', {
      bubbles: true,
      detail: { cameraId, state },
    });
    canvasEl?.parentElement?.dispatchEvent(event);
  }

  $effect(() => {
    dispatchStateChange(streamState);
  });

  function updateState(newState: PlayerState) {
    // Capture frame before leaving 'playing'
    if (streamState === 'playing' && newState !== 'playing') {
      captureFreezeFrame();
    }
    // Fade out freeze frame after stream resumes
    if (newState === 'playing' && frozenFrameUrl) {
      clearFreezeFrame();
    }
    streamState = newState;
  }

  // ─── WebGL2 setup ─────────────────────────────────────────────────────

  function initWebGL2(): boolean {
    if (!canvasEl) return false;

    const ctx = canvasEl.getContext('webgl2', {
      alpha: false,
      antialias: false,
      depth: false,
      stencil: false,
      preserveDrawingBuffer: true, // needed for freeze-frame capture
    });
    if (!ctx) return false;
    gl = ctx;

    // Vertex shader — full-screen quad
    const vsSource = `#version 300 es
      in vec2 aPosition;
      out vec2 vTexCoord;
      void main() {
        // Map [-1,1] quad to [0,1] texture coords
        vTexCoord = aPosition * 0.5 + 0.5;
        gl_Position = vec4(aPosition, 0.0, 1.0);
      }
    `;

    // Fragment shader — sample VideoFrame texture
    const fsSource = `#version 300 es
      precision mediump float;
      in vec2 vTexCoord;
      uniform sampler2D uTexture;
      out vec4 fragColor;
      void main() {
        // Flip Y coordinate (WebGL origin is bottom-left, video is top-left)
        fragColor = texture(uTexture, vec2(vTexCoord.x, 1.0 - vTexCoord.y));
      }
    `;

    const vs = compileShader(gl, gl.VERTEX_SHADER, vsSource);
    const fs = compileShader(gl, gl.FRAGMENT_SHADER, fsSource);
    if (!vs || !fs) return false;

    const program = gl.createProgram()!;
    gl.attachShader(program, vs);
    gl.attachShader(program, fs);
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
      if (import.meta.env.DEV) console.warn('WebGL2 program link failed:', gl.getProgramInfoLog(program));
      return false;
    }
    glProgram = program;

    // Full-screen quad (two triangles)
    const vertices = new Float32Array([
      -1, -1,
       1, -1,
      -1,  1,
      -1,  1,
       1, -1,
       1,  1,
    ]);

    const vao = gl.createVertexArray()!;
    glVao = vao;
    gl.bindVertexArray(vao);

    const vbo = gl.createBuffer()!;
    gl.bindBuffer(gl.ARRAY_BUFFER, vbo);
    gl.bufferData(gl.ARRAY_BUFFER, vertices, gl.STATIC_DRAW);

    const aPos = gl.getAttribLocation(program, 'aPosition');
    gl.enableVertexAttribArray(aPos);
    gl.vertexAttribPointer(aPos, 2, gl.FLOAT, false, 0, 0);

    // Texture for VideoFrame
    glTexture = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, glTexture);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);

    gl.bindVertexArray(null);

    return true;
  }

  function compileShader(
    glCtx: WebGL2RenderingContext,
    type: number,
    source: string,
  ): WebGLShader | null {
    const shader = glCtx.createShader(type);
    if (!shader) return null;
    glCtx.shaderSource(shader, source);
    glCtx.compileShader(shader);
    if (!glCtx.getShaderParameter(shader, glCtx.COMPILE_STATUS)) {
      if (import.meta.env.DEV) console.warn('WebGL2 shader compile failed:', gl.getShaderInfoLog(shader));
      glCtx.deleteShader(shader);
      return null;
    }
    return shader;
  }

  function renderFrame(frame: VideoFrame): boolean {
    if (!gl || !glProgram || !glTexture || !glVao || !canvasEl) return false;
    if (onQualityFrameRendered && gl.isContextLost()) return false;

    // Resize canvas to match frame if needed
    if (canvasEl.width !== frame.displayWidth || canvasEl.height !== frame.displayHeight) {
      canvasEl.width = frame.displayWidth;
      canvasEl.height = frame.displayHeight;
      canvasWidth = frame.displayWidth;
      canvasHeight = frame.displayHeight;
      gl.viewport(0, 0, canvasEl.width, canvasEl.height);
    }

    gl.useProgram(glProgram);

    // Upload VideoFrame directly to texture — WebGL2 supports VideoFrame in texImage2D
    gl.activeTexture(gl.TEXTURE0);
    gl.bindTexture(gl.TEXTURE_2D, glTexture);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, frame);

    // Draw full-screen quad
    gl.bindVertexArray(glVao);
    gl.drawArrays(gl.TRIANGLES, 0, 6);
    gl.bindVertexArray(null);
    return true;
  }

  function cleanupWebGL2() {
    if (gl) {
      if (glTexture) { gl.deleteTexture(glTexture); glTexture = null; }
      if (glProgram) { gl.deleteProgram(glProgram); glProgram = null; }
      if (glVao) { gl.deleteVertexArray(glVao); glVao = null; }
      gl = null;
    }
  }

function handleWebGpuLost() {
  if (!webgpuRenderer) return;
  webgpuRenderer.destroy();
  webgpuRenderer = null;

  // Fallback to WebGL2
  if (!initWebGL2()) {
    failQualityAttempt();
    streamState = 'error';
    unsupportedMsg = 'WebGPU device lost and WebGL2 init failed';
  }
}
  // ─── Web Worker ────────────────────────────────────────────────────────

  function initWorker(): boolean {
    try {
      const decodingWorker = new Worker(
        new URL('../lib/webcodecs-player/worker.ts', import.meta.url),
        { type: 'module' },
      );
      worker = decodingWorker;

      decodingWorker.onmessage = (event: MessageEvent) => {
        const msg = event.data;
        if (!msg) return;
        if (destroyed || worker !== decodingWorker || (qoe && msg.attempt !== qualityAttempt)) {
          if (msg.type === 'frame' && msg.data instanceof VideoFrame) msg.data.close();
          return;
        }

        if (msg.type === 'frame' && msg.data instanceof VideoFrame) {
          const frame = msg.data;
          analyzeFrame(frame);
          // Track canvas dimensions for AI overlay
          if (canvasEl) {
            if (canvasWidth !== frame.displayWidth || canvasHeight !== frame.displayHeight) {
              canvasWidth = frame.displayWidth;
              canvasHeight = frame.displayHeight;
            }
          }
          if (webgpuRenderer) {
            webgpuRenderer.render(frame, onQualityFrameRendered); // Takes ownership and closes frame
          } else {
            try {
              if (renderFrame(frame)) onQualityFrameRendered?.();
            } finally {
              frame.close();
            }
          }
          if (streamState !== 'playing') {
            updateState('playing');
          }
        } else if (msg.type === 'error') {
          if (import.meta.env.DEV) console.warn(`WasmPlayer worker error: ${msg.error}`);
          decodeErrorCount++;
          // Reset counter window on each error
          if (decodeErrorTimer) clearTimeout(decodeErrorTimer);
          decodeErrorTimer = setTimeout(() => { decodeErrorCount = 0; }, 5000);
          // Persistent decode errors → fallback to HLS
          if (decodeErrorCount >= MAX_DECODE_ERRORS) {
            if (import.meta.env.DEV) console.warn('[WasmPlayer] Max decode errors reached, falling back to HLS');
            if (decodeErrorTimer) { clearTimeout(decodeErrorTimer); decodeErrorTimer = null; }
            failQualityAttempt();
            onFallbackNeeded?.('hls');
          }
        } else if (msg.type === 'quality-sample' && !qualityAttemptFailed && tabVisible && !document.hidden
          && (qualityHasFrame || msg.droppedFrames > 0)) {
          qoe?.setMetrics({ droppedFrames: msg.droppedFrames });
        }
      };

      decodingWorker.onerror = (event: ErrorEvent) => {
        if (import.meta.env.DEV) console.warn('WasmPlayer worker error:', event.message);
      };

      return true;
    } catch (e) {
      if (import.meta.env.DEV) console.warn('Failed to create Web Worker:', e);
      return false;
    }
  }

  function terminateWorker() {
    if (worker) {
      worker.postMessage({ type: 'close' });
      worker.terminate();
      worker = null;
    }
  }

  // ─── Connection management ────────────────────────────────────────────

  function buildWsUrl(): string {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const path = wsPath || `/api/cameras/${cameraId}/stream/ws`;
    let url = `${proto}//${location.host}${path}`;
    const authHeader = getAuthHeader();
    if (authHeader) {
      const token = authHeader.startsWith('Basic ') ? authHeader.slice(6) : authHeader;
      url += `?token=${encodeURIComponent(token)}`;
    }
    return url;
  }

  function initConnection() {
    if (cm) return;
    cm = new ConnectionManager({
      url: buildWsUrl(),
      onAttempt: qoe ? (recovery) => {
        if (qualityAttemptPrepared) qualityAttemptPrepared = false;
        else startQualityAttempt(recovery);
      } : undefined,
      onInterruption: qoe ? failQualityAttempt : undefined,
      onStateChange: (state: ConnectionState) => {
        if (state === 'error' || state === 'disconnected' || state === 'offline') failQualityAttempt();
        updateState(state);
      },
      onCodecInfo: (ci) => {
        if (!worker) return;
        worker.postMessage({
          type: 'codec-info',
          ...(qoe ? { attempt: qualityAttempt } : {}),
          data: {
            codec: ci.codec,
            profile: ci.profile,
            level: ci.level,
            sps: ci.sps,
            pps: ci.pps,
            vps: ci.vps,
          },
        });
      },
      onFrame: (data: ArrayBuffer) => {
        if (!worker) return;
        try {
          const frame = decodeVideoFrame(data);
          worker.postMessage({
            type: 'video-frame',
            data: {
              pts: frame.pts,
              isKeyframe: frame.isKeyframe,
              nalus: frame.nalus,
            },
          });
        } catch (e) {
          if (import.meta.env.DEV) console.warn('WasmPlayer: failed to decode VideoFrame:', e);
        }
      },
      onAudioCodecInfo: (aci) => {
        if (!audioSupported()) return;
        if (!audioPlayer) audioPlayer = new AudioPlayer();
        audioPlayer.configure(aci);
        audioAvailable = audioPlayer.configured;
        // Keep mute state across reconnects.
        audioPlayer.setMuted(audioMuted);
      },
      onAudioFrame: (af) => {
        audioPlayer?.decodeFrame(af.pts, af.data);
      },
      onFreezeFrame: () => {
        captureFreezeFrame();
      },
      onCameraOffline: () => {
        // EOS received — connection.ts already set state to 'offline'
        // Stop zombie detection and capture freeze frame
        captureFreezeFrame();
      },
      coordinator: coordinator ?? undefined,
      cameraId,
    });
    cm.connect();
  }

  function disconnectConnection() {
    if (cm) {
      cm.destroy();
      cm = null;
    }
  }


  function handleReconnect() {
    captureFreezeFrame();
    disconnectConnection();
    terminateWorker();
    prepareQualityAttempt();
    if (!initWorker()) {
      failQualityAttempt();
      return;
    }
    initConnection();
  }

  // Toggle audio. Unmuting must happen inside the click handler so the
  // AudioContext resume() counts as a user gesture (browser autoplay policy).
  async function toggleAudio(e: MouseEvent) {
    e.stopPropagation();
    if (!audioPlayer) return;
    if (audioMuted) {
      audioMuted = false;
      await audioPlayer.resume();
    } else {
      audioMuted = true;
      audioPlayer.setMuted(true);
    }
  }


  // ─── Tier detection ────────────────────────────────────────────────────

  function checkTier(): string | null {
    const tier = getPlaybackTier();
    if (tier === 'tier3') {
      // Trigger auto-fallback to HLS instead of showing error
      failQualityAttempt();
      onFallbackNeeded?.('hls');
      return null; // Don't set error state — parent will switch protocol
    }
    if (!detectWebGL2()) {
      return 'WebGL2 is required for rendering';
    }
    return null;
  }

  // ─── Main lifecycle ────────────────────────────────────────────────────

  $effect(() => {
    const _id = cameraId;
    if (!_id) return;
    untrack(prepareQualityAttempt);

    // Tier detection at mount
    const msg = checkTier();
    if (msg) {
      untrack(failQualityAttempt);
      unsupportedMsg = msg;
      streamState = 'error';
      return;
    }
    // If checkTier() triggered fallback, stop initialization
    if (!detectWebCodecs()) {
      return;
    }
    unsupportedMsg = null;

    // Initialize renderer + Worker + WebSocket
    let cancelled = false;
    const timer = setTimeout(async () => {
      if (destroyed || cancelled) return;

      // Try WebGPU first for tier 1
      if (canvasEl) {
        const tier = getPlaybackTier();
        if (import.meta.env.DEV) console.log(`[WasmPlayer] tier=${tier}, canvas=${!!canvasEl}`);
        if (tier === 'tier1') {
          const wgpuRenderer = new WebGPURenderer(() => {
            handleWebGpuLost();
          });
          if (destroyed || cancelled) { wgpuRenderer.destroy(); return; }

          const wgpuOk = await wgpuRenderer.init(canvasEl);
          if (destroyed || cancelled) { wgpuRenderer.destroy(); return; }

          if (wgpuOk) {
            if (import.meta.env.DEV) console.log('[WasmPlayer] WebGPU init success');
            webgpuRenderer = wgpuRenderer;
          } else {
            if (import.meta.env.DEV) console.warn('[WasmPlayer] WebGPU init failed, falling back to WebGL2');
            wgpuRenderer.destroy();
          }
        }
      }

      // WebGL2 fallback (or tier 2 direct)
      if (!webgpuRenderer) {
        if (!initWebGL2()) {
          console.error('[WasmPlayer] WebGL2 init failed — canvas context types:', canvasEl ? (canvasEl as unknown as Record<string, unknown>).__svelte_context || 'unknown' : 'no canvas');
          unsupportedMsg = 'Failed to initialize WebGL2';
          streamState = 'error';
          failQualityAttempt();
          return;
        }
        if (import.meta.env.DEV) console.log('[WasmPlayer] WebGL2 init success');
      }

      if (!initWorker()) {
        unsupportedMsg = 'Failed to initialize Web Worker';
        streamState = 'error';
        failQualityAttempt();
        return;
      }

      initConnection();
    }, 50);

    return () => {
      cancelled = true;
      clearTimeout(timer);
      pauseQualitySampling();
      if (webgpuRenderer) {
        webgpuRenderer.destroy();
        webgpuRenderer = null;
      }
      disconnectConnection();
      terminateWorker();
      cleanupWebGL2();
    };
  });

  // Coordinated visibility — pause when tab hidden, resume when visible
  // Supplements ConnectionManager's internal visibility handling
  $effect(() => {
    const visible = tabVisible;
    const becameVisible = visible && !lastTabVisible;
    lastTabVisible = visible;

    if (!visible) {
      // Tab hidden — disconnect WebSocket to release resources
      if (cm && !destroyed) {
        cm.disconnect();
      }
    } else if (becameVisible) {
      // Tab visible — reconnect if we were playing
      if (!destroyed && cm) {
        captureFreezeFrame();
        cm.connect();
      }
    }
  });

  // ─── Cleanup ───────────────────────────────────────────────────────────

onDestroy(() => {
    destroyed = true;
    pauseQualitySampling();
    if (browserAI || aiInitError) disposeBrowserDetector(cameraId);
    if (freezeClearTimer) { clearTimeout(freezeClearTimer); freezeClearTimer = null; }
    if (decodeErrorTimer) { clearTimeout(decodeErrorTimer); decodeErrorTimer = null; }
    if (frozenFrameUrl) { URL.revokeObjectURL(frozenFrameUrl); frozenFrameUrl = null; }
    if (webgpuRenderer) { webgpuRenderer.destroy(); webgpuRenderer = null; }
    if (cm) { cm.destroy(); cm = null; }
    if (audioPlayer) { audioPlayer.close(); audioPlayer = null; }
    if (coordinator) coordinator.cancelRequest(cameraId);
    terminateWorker();
    cleanupWebGL2();
  });

  // ─── Derived ───────────────────────────────────────────────────────────

  let showOverlay = $derived(
    streamState === 'loading' || streamState === 'error' || streamState === 'buffering' || streamState === 'disconnected' || streamState === 'offline',
  );
  let overlayClass = $derived(
    streamState === 'loading'
      ? 'opacity-100'
      : streamState === 'error'
        ? 'opacity-100'
        : streamState === 'offline'
          ? 'opacity-100'
          : streamState === 'buffering'
            ? 'opacity-60'
            : streamState === 'disconnected'
              ? 'opacity-60'
              : 'opacity-0 pointer-events-none',
  );

  let dotColor = $derived(
    streamState === 'playing'
      ? 'bg-green-500'
      : streamState === 'buffering'
        ? 'bg-yellow-500 animate-pulse'
        : streamState === 'error'
          ? 'bg-red-500'
          : streamState === 'offline'
            ? 'bg-orange-500'
            : streamState === 'disconnected'
              ? 'bg-gray-500'
              : 'bg-gray-400',
  );
  let dotTitle = $derived(
    streamState === 'playing'
      ? t('dashboard.live')
      : streamState === 'buffering'
        ? t('dashboard.buffering')
        : streamState === 'error'
          ? t('dashboard.errorState')
          : streamState === 'offline'
            ? 'Camera Offline'
            : streamState === 'disconnected'
              ? t('live.webrtc.connecting') || 'Disconnected'
              : t('dashboard.snapshotMode'),
  );
</script>

<!-- svelte-ignore binding_property_non_reactive -->
<div class="relative w-full h-full bg-black overflow-hidden group">
  <!-- Freeze frame — last good frame shown during reconnection -->
  {#if frozenFrameUrl}
    <img
      src={frozenFrameUrl}
      alt=""
      class="absolute inset-0 w-full h-full object-contain transition-opacity duration-300 {showFrozenFrame ? 'opacity-100' : 'opacity-0 pointer-events-none'}"
      aria-hidden="true"
    />
  {/if}

  <!-- WebGL2 canvas -->
  <canvas
    bind:this={canvasEl}
    class="w-full h-full object-contain"
    aria-label="{cameraName} — {dotTitle}"
  ></canvas>

  <!-- AI detection overlay -->
  <AiOverlay {detections} visible={aiOverlayVisible} width={canvasWidth} height={canvasHeight} />
  {#if aiInitError}
    <div class="absolute top-10 left-2 right-2 z-20 rounded bg-black/75 px-2 py-1 text-xs text-amber-200" role="status">
      浏览器 AI 未启动：{aiInitError}
    </div>
  {:else if browserAI}
    <div class="absolute top-8 left-2 z-20 rounded bg-green-700/80 px-2 py-1 text-[10px] text-white">Browser AI</div>
  {/if}
  <!-- Overlay layer with CSS transition -->
  <div
    class="absolute inset-0 flex items-center justify-center transition-opacity duration-200 {overlayClass}"
  >
    {#if unsupportedMsg}
      <!-- Unsupported browser -->
      <div class="absolute inset-0 bg-black/70"></div>
      <div class="relative flex flex-col items-center gap-3 z-10">
        <AlertCircle size={28} class="text-red-400" />
        <span class="text-white/70 text-xs text-center px-4">{unsupportedMsg}</span>
      </div>
    {:else if streamState === 'loading'}
      <!-- Shimmer loading animation -->
      <div class="absolute inset-0 overflow-hidden">
        <div
          class="absolute inset-0"
          style="background: linear-gradient(90deg, transparent 0%, rgba(255,255,255,0.04) 40%, rgba(255,255,255,0.08) 50%, rgba(255,255,255,0.04) 60%, transparent 100%); background-size: 200% 100%; animation: shimmer 1.8s ease-in-out infinite;"
        ></div>
      </div>
    {:else if streamState === 'error'}
      <!-- Error overlay -->
      <div class="absolute inset-0 bg-black/70"></div>
      <div class="relative flex flex-col items-center gap-3 z-10">
        <AlertCircle size={28} class="text-red-400" />
        <span class="text-white/70 text-xs">{t('live.streamErrorRetries')}</span>
        <button
          onclick={handleReconnect}
          class="flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-white/10 text-white/80 text-xs hover:bg-white/20 transition-colors"
        >
          <RefreshCw size={12} />
          {t('common.retry')}
        </button>
      </div>
    {:else if streamState === 'offline'}
      <!-- Camera offline overlay -->
      <div class="absolute inset-0 bg-black/70"></div>
      <div class="relative flex flex-col items-center gap-3 z-10">
        <AlertCircle size={28} class="text-orange-400" />
        <span class="text-white/70 text-xs">Camera Offline</span>
        <button
          onclick={() => cm?.reconnect()}
          class="flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-white/10 text-white/80 text-xs hover:bg-white/20 transition-colors"
        >
          <RefreshCw size={12} />
          {t('common.retry')}
        </button>
      </div>
    {:else if streamState === 'buffering' || streamState === 'disconnected'}

      <!-- Semi-transparent buffering — small indicator, don't fully block video -->
      <div class="relative flex items-center gap-2">
        <div class="w-3 h-3 border-2 border-white/30 border-t-white/80 rounded-full animate-spin"></div>
        <span class="text-white/50 text-xs">{t('live.loading')}</span>
      </div>
    {/if}
  </div>

  <!-- Stream state indicator dot (top-left) -->
  <span
    class="absolute top-2 left-2 w-2 h-2 {dotColor} rounded-full z-10"
    title={dotTitle}
  ></span>

  {#if showNameBar || audioAvailable}
    <!-- Camera name and audio controls -->
    <div
      class="absolute z-10 {showNameBar ? 'bottom-0 left-0 right-0 bg-gradient-to-t from-black/70 to-transparent px-3 py-2' : 'bottom-10 right-2 bg-black/50 rounded'}"
    >
      <div class="flex items-center gap-2">
        {#if showNameBar}
          <span class="text-white text-sm font-medium truncate">{cameraName || cameraId}</span>
          <span class="text-white/50 text-xs">WebCodecs</span>
        {/if}
        {#if audioAvailable}
          <button
            onclick={toggleAudio}
            class="ml-auto p-1 rounded text-white/70 hover:text-white hover:bg-white/10 transition-colors"
            title={audioMuted ? 'Unmute' : 'Mute'}
            aria-label={audioMuted ? 'Unmute audio' : 'Mute audio'}
          >
            {#if audioMuted}
              <VolumeX size={16} />
            {:else}
              <Volume2 size={16} />
            {/if}
          </button>
        {/if}
      </div>
    </div>
  {/if}

  <!-- Expand/Shrink button (top-right) -->
  {#if expanded}
    <button
      onclick={(e: MouseEvent) => {
        e.stopPropagation();
        canvasEl?.parentElement?.dispatchEvent(new CustomEvent('shrink', { bubbles: true, detail: { cameraId } }));
      }}
      class="absolute top-2 right-2 p-1.5 rounded-md bg-black/50 text-white/70 hover:text-white hover:bg-black/70 transition-all z-10"
      title={t('dashboard.backToGrid')}
    >
      <Minimize size={16} />
    </button>
  {:else}
    <button
      onclick={(e: MouseEvent) => {
        e.stopPropagation();
        canvasEl?.parentElement?.dispatchEvent(new CustomEvent('expand', { bubbles: true, detail: { cameraId } }));
      }}
      class="absolute top-2 right-2 p-1.5 rounded-md bg-black/50 text-white/70 hover:text-white hover:bg-black/70 transition-all opacity-0 group-hover:opacity-100 z-10"
      title={t('dashboard.fullscreen')}
    >
      <Maximize size={16} />
    </button>
  {/if}
</div>

<style>
  @keyframes shimmer {
    0% {
      background-position: -200% 0;
    }
    100% {
      background-position: 200% 0;
    }
  }
</style>
