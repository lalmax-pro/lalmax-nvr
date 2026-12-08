export interface PlaybackQualityMetrics {
  firstFrameMs: number | null;
  stallCount: number;
  stallMs: number;
  isStalled: boolean;
  failures: number;
  recoveryMs: number | null;
  bufferMs: number | null;
  droppedFrames: number | null;
  renderFps: number | null;
  liveEdgeMs: number | null;
  fragmentDownloadMs: number | null;
  fragmentFailures: number | null;
  rttMs: number | null;
  packetLossPercent: number | null;
  jitterBufferMs: number | null;
}

interface VideoQualityOptions {
  buffer?: boolean;
  droppedFrames?: boolean;
  readMetrics?: () => Partial<PlaybackQualityMetrics>;
}

const sampleIntervalMs = 1000;
const trendIntervalMs = 2000;
const trendWindowMs = 5 * 60 * 1000;
const trendMetricMaxAgeMs = {
  rttMs: 6000,
  packetLossPercent: 6000,
  jitterBufferMs: 6000,
  liveEdgeMs: 6000,
  fragmentDownloadMs: 15000,
  bufferMs: 6000,
  droppedFrames: 6000,
  renderFps: 6000,
};

type PeriodicTrendMetric = keyof typeof trendMetricMaxAgeMs;
const periodicTrendMetrics = Object.keys(trendMetricMaxAgeMs) as PeriodicTrendMetric[];
export type PlaybackQualityTrendMetric = 'stallMs' | PeriodicTrendMetric;

export interface PlaybackQualityTrendSample {
  elapsedMs: number;
  values: Record<PlaybackQualityTrendMetric, number | null>;
}

function trendVisible(): boolean {
  return typeof document === 'undefined' || !document.hidden;
}

export class PlaybackQualitySession {
  private metrics: PlaybackQualityMetrics = {
    firstFrameMs: null,
    stallCount: 0,
    stallMs: 0,
    isStalled: false,
    failures: 0,
    recoveryMs: null,
    bufferMs: null,
    droppedFrames: null,
    renderFps: null,
    liveEdgeMs: null,
    fragmentDownloadMs: null,
    fragmentFailures: null,
    rttMs: null,
    packetLossPercent: null,
    jitterBufferMs: null,
  };
  private readonly listeners = new Set<(metrics: PlaybackQualityMetrics) => void>();
  private readonly trendListeners = new Set<(samples: readonly PlaybackQualityTrendSample[]) => void>();
  private readonly trendMetricUpdatedAt = new Map<PeriodicTrendMetric, number>();
  private trendSamples: readonly PlaybackQualityTrendSample[] = [];
  private trendTimer: ReturnType<typeof setInterval> | undefined;
  private firstAttemptAt: number | null = null;
  private attemptHasFrame = false;
  private attemptFailed = false;
  private recoveryStartedAt: number | null = null;
  private stallStartedAt: number | null = null;

  constructor(private readonly now: () => number = () => performance.now()) {}

  subscribe(listener: (metrics: PlaybackQualityMetrics) => void): () => void {
    this.listeners.add(listener);
    listener(this.metrics);
    return () => this.listeners.delete(listener);
  }

  subscribeTrend(listener: (samples: readonly PlaybackQualityTrendSample[]) => void): () => void {
    this.trendListeners.add(listener);
    this.startTrendSampling();
    listener(this.trendSamples);

    return () => {
      this.trendListeners.delete(listener);
      if (this.trendListeners.size > 0 || this.trendTimer === undefined) return;
      clearInterval(this.trendTimer);
      this.trendTimer = undefined;
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', this.trendVisibilityChanged);
    };
  }

  private startTrendSampling(): void {
    if (this.trendTimer !== undefined || this.trendListeners.size === 0 || this.firstAttemptAt === null) return;
    this.trendSamples = this.recentTrendSamples(this.now() - this.firstAttemptAt);
    this.trendTimer = setInterval(() => this.sampleTrend(), trendIntervalMs);
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', this.trendVisibilityChanged);
  }

  private readonly trendVisibilityChanged = () => {
    this.trendMetricUpdatedAt.clear();
    // Preserve the gap even if the browser suspends background timers.
    if (!trendVisible()) this.sampleTrend();
  };

  private recentTrendSamples(elapsedMs: number): readonly PlaybackQualityTrendSample[] {
    return this.trendSamples.filter(sample => sample.elapsedMs >= elapsedMs - trendWindowMs);
  }

  private sampleTrend(): void {
    if (this.firstAttemptAt === null) return;
    const now = this.now();
    const elapsedMs = now - this.firstAttemptAt;
    const visible = trendVisible();
    const activeStallMs = this.stallStartedAt === null ? 0 : now - this.stallStartedAt;
    const values = {
      stallMs: visible && this.metrics.firstFrameMs !== null ? this.metrics.stallMs + activeStallMs : null,
    } as PlaybackQualityTrendSample['values'];
    for (const metric of periodicTrendMetrics) {
      const updatedAt = this.trendMetricUpdatedAt.get(metric);
      values[metric] = visible && !this.attemptFailed && updatedAt !== undefined && now - updatedAt <= trendMetricMaxAgeMs[metric]
        ? this.metrics[metric]
        : null;
    }

    const samples = this.recentTrendSamples(elapsedMs).filter(sample => sample.elapsedMs < elapsedMs);
    this.trendSamples = [...samples, { elapsedMs, values }];
    for (const listener of this.trendListeners) listener(this.trendSamples);
  }

  setMetrics(patch: Partial<PlaybackQualityMetrics>): void {
    let observedAt: number | undefined;
    for (const metric of periodicTrendMetrics) {
      if (!(metric in patch)) continue;
      if (finite(patch[metric]) && trendVisible()) {
        observedAt ??= this.now();
        this.trendMetricUpdatedAt.set(metric, observedAt);
      } else {
        this.trendMetricUpdatedAt.delete(metric);
      }
    }
    const keys = Object.keys(patch) as (keyof PlaybackQualityMetrics)[];
    if (keys.every(key => this.metrics[key] === patch[key])) return;
    this.metrics = { ...this.metrics, ...patch };
    for (const listener of this.listeners) listener(this.metrics);
  }

  startAttempt({ recovery = true } = {}): void {
    const now = this.now();
    this.markResumed();
    if (!recovery) this.recoveryStartedAt = null;
    else if (this.attemptHasFrame) this.recoveryStartedAt ??= now;
    this.firstAttemptAt ??= now;
    this.attemptHasFrame = false;
    this.attemptFailed = false;
    this.trendMetricUpdatedAt.clear();
    this.setMetrics({
      bufferMs: null,
      droppedFrames: null,
      renderFps: null,
      liveEdgeMs: null,
      rttMs: null,
      packetLossPercent: null,
      jitterBufferMs: null,
    });
    this.startTrendSampling();
  }

  markFrame(): void {
    if (this.firstAttemptAt === null) return;
    this.markResumed();
    if (this.attemptHasFrame && this.recoveryStartedAt === null) return;
    const now = this.now();
    this.attemptHasFrame = true;
    this.attemptFailed = false;
    this.setMetrics({
      firstFrameMs: this.metrics.firstFrameMs ?? now - this.firstAttemptAt,
      recoveryMs: this.recoveryStartedAt === null ? this.metrics.recoveryMs : now - this.recoveryStartedAt,
    });
    this.recoveryStartedAt = null;
  }

  markFailure(): void {
    if (this.firstAttemptAt === null || this.attemptFailed) return;
    this.markResumed();
    this.attemptFailed = true;
    this.recoveryStartedAt ??= this.now();
    this.trendMetricUpdatedAt.clear();
    this.setMetrics({
      failures: this.metrics.failures + 1,
      bufferMs: null,
      liveEdgeMs: null,
      renderFps: null,
      rttMs: null,
      packetLossPercent: null,
      jitterBufferMs: null,
    });
  }

  markWaiting(): void {
    if (!this.attemptHasFrame || this.attemptFailed || this.stallStartedAt !== null) return;
    this.stallStartedAt = this.now();
    this.setMetrics({ stallCount: this.metrics.stallCount + 1, isStalled: true });
  }

  markResumed(): void {
    if (this.stallStartedAt === null) return;
    const elapsed = this.now() - this.stallStartedAt;
    this.stallStartedAt = null;
    this.setMetrics({ stallMs: this.metrics.stallMs + elapsed, isStalled: false });
  }

  observeVideo(video: HTMLVideoElement, options: VideoQualityOptions = {}): () => void {
    const listeners = new AbortController();
    const { signal } = listeners;
    const hasFrameCallback = typeof video.requestVideoFrameCallback === 'function';
    let frameCallback: number | undefined;

    const presented = () => {
      if (!signal.aborted && video.videoWidth > 0 && video.videoHeight > 0) this.markFrame();
    };
    if (hasFrameCallback) {
      frameCallback = video.requestVideoFrameCallback(() => {
        if (!signal.aborted) this.markFrame();
      });
    }
    else video.addEventListener('loadeddata', presented, { signal });

    video.addEventListener('waiting', () => {
      if (!video.paused && !video.seeking && !video.ended && !document.hidden) this.markWaiting();
    }, { signal });
    video.addEventListener('playing', () => {
      if (!hasFrameCallback) presented();
      this.markResumed();
    }, { signal });
    for (const event of ['pause', 'seeking', 'ended']) {
      video.addEventListener(event, () => this.markResumed(), { signal });
    }
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) this.markResumed();
    }, { signal });

    const sample = options.buffer || options.droppedFrames || options.readMetrics
      ? window.setInterval(() => {
          if (document.hidden || !this.attemptHasFrame || this.attemptFailed) return;
          const metrics = options.readMetrics?.() ?? {};
          if (options.buffer) metrics.bufferMs = forwardBufferMs(video);
          if (options.droppedFrames && typeof video.getVideoPlaybackQuality === 'function') {
            metrics.droppedFrames = video.getVideoPlaybackQuality().droppedVideoFrames;
          }
          this.setMetrics(metrics);
        }, sampleIntervalMs)
      : undefined;

    return () => {
      listeners.abort();
      if (frameCallback !== undefined) video.cancelVideoFrameCallback?.(frameCallback);
      if (sample !== undefined) window.clearInterval(sample);
      this.markResumed();
    };
  }
}

function forwardBufferMs(video: HTMLVideoElement): number {
  const time = video.currentTime;
  const buffered = video.buffered;
  for (let index = 0; index < buffered.length; index++) {
    if (buffered.start(index) <= time && time <= buffered.end(index)) return (buffered.end(index) - time) * 1000;
  }
  return 0;
}

interface InboundVideoStats extends RTCStats {
  kind?: string;
  mediaType?: string;
  packetsReceived?: number;
  packetsLost?: number;
  jitterBufferDelay?: number;
  jitterBufferEmittedCount?: number;
}

function finite(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

function delta(current: number | undefined, previous: number | undefined): number | null {
  return finite(current) && finite(previous) ? current - previous : null;
}

export class WebRTCQualitySampler {
  private previous = new Map<string, InboundVideoStats>();

  reset(): void {
    this.previous.clear();
  }

  sample(report: RTCStatsReport): Pick<PlaybackQualityMetrics, 'rttMs' | 'packetLossPercent' | 'jitterBufferMs'> {
    const current = new Map<string, InboundVideoStats>();
    let received = 0;
    let lost = 0;
    let bufferDelay = 0;
    let bufferFrames = 0;
    let rttMs: number | null = null;

    report.forEach(item => {
      if (item.type === 'transport' && item.selectedCandidatePairId) {
        const pair = report.get(item.selectedCandidatePairId);
        if (finite(pair?.currentRoundTripTime) && pair.currentRoundTripTime >= 0) rttMs = pair.currentRoundTripTime * 1000;
      }
      if (item.type !== 'inbound-rtp' || (item.kind ?? item.mediaType) !== 'video') return;
      current.set(item.id, item);
      const previous = this.previous.get(item.id);
      if (!previous) return;

      const receivedDelta = delta(item.packetsReceived, previous.packetsReceived);
      const lostDelta = delta(item.packetsLost, previous.packetsLost);
      if (receivedDelta !== null && receivedDelta >= 0 && lostDelta !== null) {
        received += receivedDelta;
        lost += Math.max(0, lostDelta);
      }

      const delayDelta = delta(item.jitterBufferDelay, previous.jitterBufferDelay);
      const emittedDelta = delta(item.jitterBufferEmittedCount, previous.jitterBufferEmittedCount);
      if (delayDelta !== null && delayDelta >= 0 && emittedDelta !== null && emittedDelta > 0) {
        bufferDelay += delayDelta;
        bufferFrames += emittedDelta;
      }
    });

    if (rttMs === null) {
      report.forEach(item => {
        if (item.type === 'candidate-pair' && item.selected === true && finite(item.currentRoundTripTime) && item.currentRoundTripTime >= 0) {
          rttMs = item.currentRoundTripTime * 1000;
        }
      });
    }

    this.previous = current;
    return {
      rttMs,
      packetLossPercent: received + lost > 0 ? lost * 100 / (received + lost) : null,
      jitterBufferMs: bufferFrames > 0 ? bufferDelay * 1000 / bufferFrames : null,
    };
  }
}
