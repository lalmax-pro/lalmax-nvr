<script lang="ts">
  import { Activity, ChevronDown } from 'lucide-svelte';
  import PlaybackQualityTrend from './PlaybackQualityTrend.svelte';
  import { t } from '$lib/i18n';
  import type { PlaybackQualityMetrics, PlaybackQualitySession, PlaybackQualityTrendSample } from '$lib/playback-quality';

  let { session, protocol }: { session: PlaybackQualitySession; protocol: string } = $props();
  let metrics = $state<PlaybackQualityMetrics>();
  let open = $state(false);
  let trend = $state.raw<{ session: PlaybackQualitySession; samples: readonly PlaybackQualityTrendSample[] }>();

  $effect(() => session.subscribe(sample => { metrics = sample; }));
  $effect(() => {
    const current = session;
    return current.subscribeTrend(samples => { trend = { session: current, samples }; });
  });

  const missing = '—';

  function format(value: number | null | undefined, unit = '', digits = 0): string {
    return value == null ? missing : `${value.toFixed(digits)}${unit}`;
  }

  let hls = $derived(protocol === 'hls' || protocol === 'll-hls');
  let buffered = $derived(protocol === 'flv' || protocol === 'ws-flv' || protocol === 'fmp4');
  let rows = $derived([
    { label: 'qoe.firstFrame', value: format(metrics?.firstFrameMs, ' ms') },
    { label: 'qoe.stallCount', value: format(metrics?.stallCount) },
    { label: 'qoe.stallDuration', value: format(metrics?.stallMs, ' ms') },
    { label: 'qoe.failures', value: format(metrics?.failures) },
    { label: 'qoe.recovery', value: format(metrics?.recoveryMs, ' ms') },
    ...(hls ? [
      { label: 'qoe.liveEdge', value: format(metrics?.liveEdgeMs, ' ms') },
      { label: 'qoe.fragmentDownload', value: format(metrics?.fragmentDownloadMs, ' ms') },
      { label: 'qoe.fragmentFailures', value: format(metrics?.fragmentFailures) },
    ] : []),
    ...(buffered ? [{ label: 'qoe.forwardBuffer', value: format(metrics?.bufferMs, ' ms') }] : []),
    ...(hls || buffered || protocol === 'wasm' ? [
      { label: protocol === 'wasm' ? 'qoe.decoderDrops' : 'qoe.playerDrops', value: format(metrics?.droppedFrames) },
    ] : []),
    ...(protocol === 'wasm' ? [{ label: 'qoe.renderFPS', value: format(metrics?.renderFps, ' fps', 1) }] : []),
    ...(protocol === 'webrtc' ? [
      { label: 'qoe.rtt', value: format(metrics?.rttMs, ' ms') },
      { label: 'qoe.videoPacketLoss', value: format(metrics?.packetLossPercent, '%', 1) },
      { label: 'qoe.jitterBuffer', value: format(metrics?.jitterBufferMs, ' ms') },
    ] : []),
  ]);
</script>

<details class="quality-panel" bind:open>
  <summary>
    <Activity size={15} aria-hidden="true" />
    <span>{t('qoe.title')}</span>
    {#if metrics?.isStalled}
      <span class="quality-status">{t('qoe.stalling')}</span>
    {/if}
    <ChevronDown size={15} class="quality-chevron" aria-hidden="true" />
  </summary>
  <dl>
    {#each rows as row (row.label)}
      <div class="quality-metric">
        <dt>{t(row.label)}</dt>
        <dd>{row.value}</dd>
      </div>
    {/each}
  </dl>
  {#if open}
    {#key session}
      <PlaybackQualityTrend {protocol} samples={trend?.session === session ? trend.samples : []} />
    {/key}
  {/if}
</details>

<style>
  .quality-panel {
    flex: none;
    color: var(--text-primary);
    background: var(--bg-elevated);
    border: 1px solid var(--border);
    border-radius: var(--radius-md, 8px);
  }

  summary {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-height: 2.5rem;
    padding: 0.5rem 0.75rem;
    font-size: 0.8125rem;
    font-weight: 600;
    cursor: pointer;
    list-style: none;
  }

  summary::-webkit-details-marker { display: none; }
  summary:focus-visible { outline: 2px solid var(--color-primary); outline-offset: 2px; }
  summary :global(.quality-chevron) { margin-inline-start: auto; }
  details[open] summary :global(.quality-chevron) { transform: rotate(180deg); }

  .quality-status { color: var(--text-secondary); font-weight: 400; }

  dl {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 8.5rem), 1fr));
    gap: 0.75rem 1.25rem;
    margin: 0;
    padding: 0.75rem;
    border-top: 1px solid var(--border);
  }

  dt { color: var(--text-secondary); font-size: 0.75rem; }
  dd { margin: 0.125rem 0 0; font-size: 0.875rem; font-weight: 600; font-variant-numeric: tabular-nums; }
</style>
