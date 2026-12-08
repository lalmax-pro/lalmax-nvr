<script lang="ts">
  import { onMount } from 'svelte';
  import type { Chart } from 'chart.js';
  import { createStreamMetricChart, loadChart, updateStreamMetricChart } from '$lib/charts';
  import { t } from '$lib/i18n';
  import type { PlaybackQualityTrendMetric, PlaybackQualityTrendSample } from '$lib/playback-quality';

  let { protocol, samples }: { protocol: string; samples: readonly PlaybackQualityTrendSample[] } = $props();

  interface MetricOption {
    metric: PlaybackQualityTrendMetric;
    label: string;
    unit: string;
    digits?: number;
  }

  let selection = $state<PlaybackQualityTrendMetric>();
  let canvas = $state<HTMLCanvasElement>();
  let ChartConstructor = $state<typeof Chart>();
  let chart = $state.raw<Chart | null>(null);
  let themeVersion = $state(0);
  let chartError = $state(false);

  let choices: MetricOption[] = $derived([
    ...(protocol === 'webrtc' ? [
      { metric: 'rttMs', label: 'qoe.rtt', unit: 'ms' },
      { metric: 'packetLossPercent', label: 'qoe.videoPacketLoss', unit: '%', digits: 1 },
      { metric: 'jitterBufferMs', label: 'qoe.jitterBuffer', unit: 'ms' },
    ] as const : []),
    ...(protocol === 'hls' || protocol === 'll-hls' ? [
      { metric: 'liveEdgeMs', label: 'qoe.liveEdge', unit: 'ms' },
      { metric: 'fragmentDownloadMs', label: 'qoe.fragmentDownload', unit: 'ms' },
      { metric: 'droppedFrames', label: 'qoe.playerDrops', unit: '' },
    ] as const : []),
    ...(protocol === 'flv' || protocol === 'ws-flv' || protocol === 'fmp4' ? [
      { metric: 'bufferMs', label: 'qoe.forwardBuffer', unit: 'ms' },
      { metric: 'droppedFrames', label: 'qoe.playerDrops', unit: '' },
    ] as const : []),
    ...(protocol === 'wasm' ? [
      { metric: 'renderFps', label: 'qoe.renderFPS', unit: 'fps', digits: 1 },
      { metric: 'droppedFrames', label: 'qoe.decoderDrops', unit: '' },
    ] as const : []),
    { metric: 'stallMs', label: 'qoe.stallDuration', unit: 'ms' },
  ]);
  let metric = $derived(choices.find(choice => choice.metric === selection) ?? choices[0]);
  let values = $derived(samples.map(sample => {
    const value = sample.values[metric.metric];
    return value === null ? null : Number(value.toFixed(metric.digits ?? 0));
  }));
  let hasData = $derived(values.some(value => value !== null));

  function formatElapsed(seconds: number): string {
    const total = Math.max(0, Math.round(seconds));
    return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
  }

  onMount(() => {
    let mounted = true;
    void loadChart().then(ctor => {
      if (mounted) ChartConstructor = ctor;
    }).catch(() => { if (mounted) chartError = true; });

    const themeObserver = new MutationObserver(() => { themeVersion += 1; });
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
    return () => {
      mounted = false;
      themeObserver.disconnect();
    };
  });

  $effect(() => {
    themeVersion;
    const unit = metric.unit;
    const beginAtZero = metric.metric === 'stallMs' || metric.metric === 'packetLossPercent' || metric.metric === 'droppedFrames';
    if (!canvas || !ChartConstructor) return;
    const instance = createStreamMetricChart(ChartConstructor, canvas, [], [
      { label: '', color: 'rgba(139, 92, 246, 0.8)', values: [] },
    ], unit, { formatTime: formatElapsed, showIsolatedPoints: true, beginAtZero });
    chart = instance;
    return () => {
      chart = null;
      instance?.destroy();
    };
  });

  $effect(() => {
    if (!chart) return;
    updateStreamMetricChart(chart, samples.map(sample => sample.elapsedMs / 1000), [
      { label: t(metric.label), values },
    ]);
  });
</script>

<section class="quality-trend" aria-label={t('qoe.trendTitle')}>
  <header>
    <h3>{t('qoe.trendTitle')}</h3>
    <label>
      <span>{t('qoe.trendMetric')}</span>
      <select value={metric.metric} onchange={event => { selection = event.currentTarget.value as PlaybackQualityTrendMetric; }}>
        {#each choices as choice (choice.metric)}
          <option value={choice.metric}>{t(choice.label)}</option>
        {/each}
      </select>
    </label>
  </header>
  {#if chartError}
    <p class="trend-empty" role="status">{t('qoe.trendLoadError')}</p>
  {:else if !hasData || !ChartConstructor}
    <p class="trend-empty" role="status">{t('qoe.trendWaiting')}</p>
  {:else}
    <div class="trend-chart" role="img" aria-label={t('qoe.trendChart', { metric: t(metric.label) })}>
      <canvas bind:this={canvas} aria-hidden="true"></canvas>
    </div>
    <p class="trend-time">{t('qoe.trendTime')}</p>
  {/if}
</section>

<style>
  .quality-trend { border-top: 1px solid var(--border); padding: 0.75rem; }

  header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 0.5rem;
    margin-bottom: 0.5rem;
  }

  h3 { margin: 0; font-size: 0.8125rem; font-weight: 600; }
  label { display: flex; align-items: center; flex-wrap: wrap; gap: 0.375rem; min-width: 0; font-size: 0.75rem; }
  label span, .trend-time, .trend-empty { color: var(--text-secondary); }
  select {
    max-width: 100%;
    padding: 0.375rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-md, 8px);
    color: var(--text-primary);
    background: var(--bg-secondary);
    font: inherit;
  }

  select:focus-visible { outline: 2px solid var(--color-primary); outline-offset: 2px; }
  .trend-chart { position: relative; height: 8.75rem; }
  .trend-time { margin: 0.2rem 0 0; text-align: end; font-size: 0.6875rem; }
  .trend-empty { display: grid; place-items: center; min-height: 8.75rem; margin: 0; font-size: 0.8125rem; }
</style>
