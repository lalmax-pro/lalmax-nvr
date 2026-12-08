<script lang="ts">
  import { onMount } from 'svelte';
  import type { Chart, ChartConfiguration } from 'chart.js';
  import { ArrowDownLeft, ArrowUpDown, ArrowUpRight, ChevronDown, RefreshCw } from 'lucide-svelte';
  import Pagination from '../../components/Pagination.svelte';
  import { apiRequest } from '$lib/api';
  import { getChartThemeColors, loadChart } from '$lib/charts';
  import { i18nState, t } from '$lib/i18n';

  const periods = ['5m', '15m', '30m', '1h', '6h', '24h'] as const;
  type Period = typeof periods[number];
  type TrafficTotals = {
    in_kbps: number | null;
    out_kbps: number | null;
    publishers: number;
    subscribers: number;
    unknown_in: number;
    unknown_out: number;
  };
  type Sample = TrafficTotals & { ts: number };
  type StreamTraffic = TrafficTotals & { stream_id: string; app_name?: string; name?: string };
  type ProtocolTraffic = TrafficTotals & { protocol: string };
  type Snapshot = { sample: Sample | null; streams: StreamTraffic[]; protocols: ProtocolTraffic[] };
  type SortMetric = 'in_kbps' | 'out_kbps' | 'subscribers';
  type ChartPoint = { x: number; y: number | null };
  type TrafficChart = Chart<'line', ChartPoint[], number>;

  let { period = $bindable('6h'), streamNames }: { period?: Period; streamNames?: ReadonlyMap<string, string> } = $props();
  let snapshot = $state<Snapshot | null>(null);
  let now = $state(Date.now());
  let currentError = $state('');
  let currentLoading = $state(true);
  let currentRequest: AbortController | undefined;
  let history = $state<Sample[]>([]);
  let historyError = $state('');
  let historyLoading = $state(true);
  let historyRequest: AbortController | undefined;
  let historyPeriod: Period | undefined;
  let chartMetric = $state<'rates' | 'sessions'>('rates');
  let chartError = $state(false);
  let ChartConstructor = $state<typeof Chart>();
  let canvas = $state<HTMLCanvasElement>();
  let themeVersion = $state(0);
  let chart: TrafficChart | undefined;
  let chartCanvas: HTMLCanvasElement | undefined;
  let chartLoad: Promise<void> | undefined;

  const PAGE_SIZE = 10;
  let sortMetric = $state<SortMetric>('out_kbps');
  let descending = $state(true);
  let page = $state(1);
  const columns: { metric: SortMetric; label: string }[] = [
    { metric: 'in_kbps', label: 'stats.traffic.ingress' },
    { metric: 'out_kbps', label: 'stats.traffic.egress' },
    { metric: 'subscribers', label: 'stats.traffic.subscriptionSessions' },
  ];
  const directions = [
    { label: 'stats.traffic.ingress', icon: ArrowDownLeft, className: 'incoming', sessions: 'publishers', unknown: 'unknown_in', metric: 'in_kbps', sessionLabel: 'stats.traffic.inputCount' },
    { label: 'stats.traffic.egress', icon: ArrowUpRight, className: 'outgoing', sessions: 'subscribers', unknown: 'unknown_out', metric: 'out_kbps', sessionLabel: 'stats.traffic.outputCount' },
  ] as const;

  let sample = $derived(snapshot?.sample);
  let stale = $derived(Boolean(sample && (currentError || now - sample.ts * 1000 > 15_000)));
  let hasChartData = $derived(chartMetric === 'sessions' || history.some(point =>
    knownRate(point.in_kbps, point.publishers, point.unknown_in) !== null ||
    knownRate(point.out_kbps, point.subscribers, point.unknown_out) !== null,
  ));
  let sortedStreams = $derived.by(() => [...(snapshot?.streams ?? [])].sort((a, b) => {
    const left = a[sortMetric];
    const right = b[sortMetric];
    if (left === null && right !== null) return 1;
    if (right === null && left !== null) return -1;
    if (left !== right) return ((left ?? 0) - (right ?? 0)) * (descending ? -1 : 1);
    return a.stream_id.localeCompare(b.stream_id);
  }));
  let totalPages = $derived(Math.max(1, Math.ceil(sortedStreams.length / PAGE_SIZE)));
  let currentPage = $derived(Math.min(page, totalPages));
  let visibleStreams = $derived(sortedStreams.slice((currentPage - 1) * PAGE_SIZE, currentPage * PAGE_SIZE));

  function formatRate(value: number, lang = i18nState.currentLang): string {
    if (value >= 1000) return `${(value / 1000).toLocaleString(lang, { maximumFractionDigits: 2 })} Mbps`;
    return `${value.toLocaleString(lang)} kbps`;
  }

  function knownRate(rate: number | null, sessions: number, unknown: number): number | null {
    return sessions > 0 && unknown === sessions ? null : rate;
  }

  function timestamp(ts: number): string {
    return new Date(ts * 1000).toLocaleTimeString(i18nState.currentLang, {
      hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
    });
  }

  function sortBy(metric: SortMetric) {
    descending = sortMetric === metric ? !descending : true;
    sortMetric = metric;
    page = 1;
  }

  async function refreshCurrent() {
    now = Date.now();
    if (currentRequest) return;
    const request = new AbortController();
    currentRequest = request;
    currentLoading = true;
    try {
      const next = await apiRequest<Snapshot>('/metrics/traffic/current', { signal: request.signal, cache: 'no-store' });
      if (request.signal.aborted) return;
      snapshot = next;
      currentError = '';
      page = Math.min(page, Math.max(1, Math.ceil(next.streams.length / PAGE_SIZE)));
    } catch (e) {
      if (!request.signal.aborted) currentError = e instanceof Error ? e.message : String(e);
    } finally {
      if (currentRequest === request) {
        currentRequest = undefined;
        currentLoading = false;
        now = Date.now();
      }
    }
  }

  async function refreshHistory(range: Period) {
    if (historyRequest && historyPeriod === range) return;
    if (historyPeriod !== range) {
      historyRequest?.abort();
      history = [];
      historyError = '';
    }
    const request = new AbortController();
    historyRequest = request;
    historyPeriod = range;
    historyLoading = true;
    try {
      const next = await apiRequest<Sample[]>(`/metrics/traffic/history?period=${range}`, { signal: request.signal, cache: 'no-store' });
      if (request.signal.aborted) return;
      history = next ?? [];
      historyError = '';
    } catch (e) {
      if (!request.signal.aborted) historyError = e instanceof Error ? e.message : String(e);
    } finally {
      if (historyRequest === request) {
        historyRequest = undefined;
        historyLoading = false;
      }
    }
  }

  function refresh() {
    void refreshCurrent();
    void refreshHistory(period);
  }

  function destroyChart() {
    chart?.destroy();
    chart = undefined;
    chartCanvas = undefined;
  }

  function renderChart(target: HTMLCanvasElement, samples: Sample[], sessions: boolean, range: Period, lang: string) {
    if (!ChartConstructor) return;
    const { gridColor, textColor } = getChartThemeColors();
    const colors = getComputedStyle(target);
    const shortRange = (samples.at(-1)?.ts ?? 0) - samples[0].ts < 300;
    const timeLabels = new Intl.DateTimeFormat(lang, {
      ...(range === '24h' ? { month: 'numeric', day: 'numeric' } : {}),
      ...(shortRange ? { second: '2-digit' } : {}),
      hour: '2-digit', minute: '2-digit', hour12: false,
    });
    const fullTime = new Intl.DateTimeFormat(lang, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
    const bucketSize = range === '24h' ? 120 : range === '6h' ? 60 : range === '1h' ? 30 : 5;
    const data = ([0, 1] as const).map(direction => {
      const isInput = direction === 0;
      const points: ChartPoint[] = [];
      for (const point of samples) {
        const previous = points.at(-1);
        if (previous && point.ts - previous.x > bucketSize * 2) points.push({ x: previous.x + bucketSize, y: null });
        const value = isInput
          ? knownRate(point.in_kbps, point.publishers, point.unknown_in)
          : knownRate(point.out_kbps, point.subscribers, point.unknown_out);
        points.push({ x: point.ts, y: sessions ? (isInput ? point.publishers : point.subscribers) : (value === null ? null : value / 1000) });
      }
      const color = colors.getPropertyValue(isInput ? '--color-info' : '--color-primary').trim();
      return {
        data: points,
        label: t(sessions ? (isInput ? 'stats.traffic.inputSessions' : 'stats.traffic.subscriptionSessions') : (isInput ? 'stats.traffic.ingress' : 'stats.traffic.egress')),
        borderColor: color,
        backgroundColor: color,
        borderWidth: 2,
        pointRadius: samples.length < 3 ? 3 : 0,
        pointHoverRadius: 4,
      };
    });
    const config: ChartConfiguration<'line', ChartPoint[], number> = {
      type: 'line',
      data: { datasets: data },
      options: {
        animation: false,
        responsive: true,
        maintainAspectRatio: false,
        parsing: false,
        interaction: { mode: 'index', intersect: false, axis: 'x' },
        layout: { padding: { right: 8 } },
        scales: {
          x: {
            type: 'linear',
            grid: { display: false },
            border: { color: gridColor },
            ticks: { color: textColor, maxTicksLimit: 6, maxRotation: 0, callback: value => timeLabels.format(Number(value) * 1000) },
          },
          y: {
            beginAtZero: true,
            grid: { color: gridColor },
            border: { display: false },
            ticks: { color: textColor, maxTicksLimit: 5, precision: sessions ? 0 : undefined },
          },
        },
        plugins: {
          legend: { position: 'top', align: 'end', labels: { color: textColor, usePointStyle: true, boxWidth: 8, boxHeight: 8 } },
          tooltip: {
            callbacks: {
              title: items => items.length ? fullTime.format(items[0].parsed.x! * 1000) : '',
              label: item => `${item.dataset.label} · ${sessions ? item.formattedValue : formatRate(item.parsed.y! * 1000, lang)}`,
            },
          },
        },
      },
    };
    if (chart && chartCanvas === target) {
      chart.data = config.data;
      chart.options = config.options!;
      chart.update('none');
    } else {
      destroyChart();
      chart = new ChartConstructor(target, config);
      chartCanvas = target;
    }
  }

  $effect(() => { void refreshHistory(period); });

  $effect(() => {
    if (!history.length || !hasChartData || ChartConstructor || chartLoad) return;
    chartLoad = loadChart().then(ctor => { ChartConstructor = ctor; }).catch(() => { chartError = true; });
  });

  $effect(() => {
    themeVersion;
    if (canvas && history.length) renderChart(canvas, history, chartMetric === 'sessions', period, i18nState.currentLang);
    else destroyChart();
  });

  onMount(() => {
    void refreshCurrent();
    const timer = window.setInterval(() => { if (!document.hidden) refresh(); }, 5000);
    const onVisibility = () => { if (!document.hidden) refresh(); };
    document.addEventListener('visibilitychange', onVisibility);
    const observer = new MutationObserver(() => { themeVersion += 1; });
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisibility);
      observer.disconnect();
      currentRequest?.abort();
      historyRequest?.abort();
      destroyChart();
    };
  });
</script>

{#snippet rateCell(rate: number | null, count: number, unknown: number)}
  <span class="table-rate" class:unreported={rate === null}>{rate === null ? t('stats.traffic.unreported') : formatRate(rate)}</span>
  {#if unknown > 0 && unknown < count}
    <small class="th-text-secondary block">{t('stats.traffic.unreportedCount', { count: unknown })}</small>
  {/if}
{/snippet}

<div class="traffic-stack">
  <section class="card traffic-overview" aria-labelledby="traffic-overview-title">
    <div class="traffic-header">
      <div>
        <h3 id="traffic-overview-title" class="text-lg font-semibold th-text-primary">{t('stats.traffic.overview')}</h3>
        <p class="mt-1 text-sm th-text-secondary">{t('stats.traffic.scope')}</p>
      </div>
      <div class="traffic-actions">
        {#if sample}
          <span class="text-xs th-text-secondary">{t('stats.traffic.sampledAt', { time: timestamp(sample.ts) })}</span>
        {/if}
        <button type="button" class="btn btn-secondary btn-sm" onclick={refresh} disabled={currentLoading}>
          <RefreshCw size={14} aria-hidden="true" />
          {t('common.refresh')}
        </button>
      </div>
    </div>

    {#if currentError}
      <p class="notice" class:warning={stale} role="alert">{t(stale ? 'stats.traffic.stale' : 'stats.traffic.currentError')} <span class="notice-detail">{currentError}</span></p>
    {:else if stale}
      <p class="notice warning" role="status">{t('stats.traffic.stale')}</p>
    {:else if !sample}
      <p class="notice" role="status">{t(currentLoading && !snapshot ? 'common.loading' : 'stats.traffic.awaitingSample')}</p>
    {/if}

    {#if sample}
      <div class="direction-grid">
        {#each directions as direction (direction.metric)}
          {@const Icon = direction.icon}
          {@const sessions = sample[direction.sessions]}
          {@const missing = sample[direction.unknown]}
          {@const rate = knownRate(sample[direction.metric], sessions, missing)}
          <article class="direction {direction.className}">
            <h4><span class="direction-icon"><Icon size={16} aria-hidden="true" /></span>{t(direction.label)}</h4>
            <p class="direction-rate" class:unreported={rate === null}>{rate === null ? t('stats.traffic.unreported') : formatRate(rate)}</p>
            <div class="direction-meta">
              <span>{t(direction.sessionLabel, { count: sessions })}</span>
              {#if sessions > 0}
                <span>{t('stats.traffic.coverage', { reported: sessions - missing, total: sessions })}</span>
              {/if}
            </div>
          </article>
        {/each}
      </div>
    {/if}
  </section>

  <section class="card traffic-history" aria-labelledby="traffic-history-title">
    <div class="traffic-header">
      <div>
        <h3 id="traffic-history-title" class="text-lg font-semibold th-text-primary">{t('stats.traffic.history')}</h3>
        <p class="mt-1 text-xs th-text-secondary">{t('stats.traffic.retention')}</p>
      </div>
      <div class="segmented" role="group" aria-label={t('stats.timeRange')}>
        {#each periods as range (range)}
          <button type="button" aria-pressed={period === range} onclick={() => { period = range; }}>{t(`stats.period${range}`)}</button>
        {/each}
      </div>
    </div>
    {#if historyError}
      <p class="notice warning" role="alert">{t('stats.traffic.historyError')} <span class="notice-detail">{historyError}</span></p>
    {/if}
    {#if history.length > 0}
      <div class="chart-toolbar">
        <div class="segmented" role="group" aria-label={t('stats.traffic.chartMetric')}>
          <button type="button" aria-pressed={chartMetric === 'rates'} onclick={() => { chartMetric = 'rates'; }}>{t('stats.traffic.rates')}</button>
          <button type="button" aria-pressed={chartMetric === 'sessions'} onclick={() => { chartMetric = 'sessions'; }}>{t('stats.traffic.sessions')}</button>
        </div>
        {#if chartMetric === 'rates'}<span class="text-xs th-text-secondary">Mbps</span>{/if}
      </div>
      {#if !hasChartData}
        <p class="notice" role="status">{t('stats.traffic.noReportedRates')}</p>
      {:else if chartError}
        <p class="notice" role="alert">{t('stats.traffic.chartError')}</p>
      {:else}
        <div class="chart-body" role="img" aria-label={t(chartMetric === 'rates' ? 'stats.traffic.rateTrend' : 'stats.traffic.sessionTrend')}>
          <canvas bind:this={canvas} aria-hidden="true"></canvas>
        </div>
      {/if}
    {:else if !historyError}
      <p class="notice" role="status">{t(historyLoading ? 'common.loading' : 'stats.traffic.historyEmpty')}</p>
    {/if}
  </section>

  <section class="card traffic-breakdown" aria-labelledby="traffic-streams-title">
    <div class="traffic-header table-heading">
      <div>
        <h3 id="traffic-streams-title" class="text-lg font-semibold th-text-primary">{t('stats.traffic.byStream')}</h3>
        {#if sample}<p class="mt-1 text-xs th-text-secondary">{t('stats.traffic.streamCount', { count: sortedStreams.length })}</p>{/if}
      </div>
    </div>
    {#if visibleStreams.length > 0}
      <table class="traffic-table">
        <thead>
          <tr>
            <th scope="col">{t('stats.traffic.stream')}</th>
            {#each columns as column (column.metric)}
              <th scope="col" aria-sort={sortMetric === column.metric ? (descending ? 'descending' : 'ascending') : undefined}>
                <button type="button" class="sort-button" onclick={() => sortBy(column.metric)}>
                  <span>{t(column.label)}</span>
                  {#if sortMetric === column.metric}<ChevronDown size={13} class={descending ? '' : 'rotate-180'} aria-hidden="true" />
                  {:else}<ArrowUpDown size={12} class="unsorted-icon" aria-hidden="true" />{/if}
                </button>
              </th>
            {/each}
          </tr>
        </thead>
        <tbody>
          {#each visibleStreams as stream (`${stream.app_name ?? ''}/${stream.stream_id}`)}
            {@const name = stream.name || streamNames?.get(stream.stream_id) || stream.stream_id}
            <tr>
              <th scope="row">
                <a class="stream-link" title={stream.stream_id} href={`#/streams/${encodeURIComponent(stream.stream_id)}?tab=metrics`}>{name}</a>
                {#if name !== stream.stream_id}<small class="stream-id th-text-secondary">{stream.stream_id}</small>{/if}
              </th>
              <td>{@render rateCell(stream.in_kbps, stream.publishers, stream.unknown_in)}</td>
              <td>{@render rateCell(stream.out_kbps, stream.subscribers, stream.unknown_out)}</td>
              <td class="tabular-nums">{stream.subscribers}</td>
            </tr>
          {/each}
        </tbody>
      </table>
      {#if totalPages > 1}
        <Pagination {currentPage} {totalPages} onPageChange={(next) => { page = next; }} />
      {/if}
    {:else}
      <p class="notice table-empty">{t(sample ? 'stats.traffic.noStreams' : 'stats.traffic.noSnapshot')}</p>
    {/if}
    {#if snapshot?.protocols.length}
      <details class="protocols">
        <summary><ChevronDown size={16} aria-hidden="true" />{t('stats.traffic.byProtocol')}</summary>
        <div class="protocol-list">
          {#each snapshot.protocols as protocol (protocol.protocol)}
            <article class="protocol-row">
              <h4>{protocol.protocol === 'unknown' ? t('stats.traffic.unknownProtocol') : protocol.protocol.toUpperCase()}</h4>
              <div class="protocol-stat"><span>{t('stats.traffic.ingress')}</span>{@render rateCell(protocol.in_kbps, protocol.publishers, protocol.unknown_in)}</div>
              <div class="protocol-stat"><span>{t('stats.traffic.egress')}</span>{@render rateCell(protocol.out_kbps, protocol.subscribers, protocol.unknown_out)}</div>
              <small class="th-text-secondary">{t('stats.traffic.inputCount', { count: protocol.publishers })} · {t('stats.traffic.outputCount', { count: protocol.subscribers })}</small>
            </article>
          {/each}
        </div>
      </details>
    {/if}
  </section>
</div>

<style>
  .traffic-stack { display: grid; gap: 1rem; min-width: 0; }
  .traffic-overview, .traffic-history { padding: 1.15rem 1.25rem; }
  .traffic-header { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: .75rem; }
  .traffic-actions { display: flex; align-items: center; gap: .65rem; flex-wrap: wrap; }
  .direction-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .75rem; margin-top: 1rem; }
  .direction { --signal-color: var(--color-info); background: var(--bg-elevated); border: 1px solid var(--border); border-radius: var(--radius-sm); padding: .8rem 1rem; min-width: 0; }
  .direction.outgoing { --signal-color: var(--color-primary); }
  .direction h4, .direction-meta { display: flex; align-items: center; gap: .5rem; color: var(--text-secondary); }
  .direction h4 { font-size: .85rem; font-weight: 550; }
  .direction-icon { color: var(--signal-color); display: inline-grid; place-items: center; width: 1.55rem; height: 1.55rem; border-radius: .375rem; background: color-mix(in srgb, var(--signal-color) 12%, transparent); }
  .direction-rate { color: var(--text-primary); font-size: clamp(1.25rem, 3vw, 1.875rem); font-weight: 650; font-variant-numeric: tabular-nums; line-height: 1.15; margin: .55rem 0; overflow-wrap: anywhere; }
  .direction-meta { flex-wrap: wrap; justify-content: space-between; font-size: .75rem; gap: .25rem .75rem; }
  .notice { margin-top: .75rem; padding: .7rem .85rem; border-radius: var(--radius-sm); background: var(--bg-elevated); color: var(--text-secondary); font-size: .825rem; overflow-wrap: anywhere; }
  .notice.warning { border-inline-start: 3px solid var(--color-warning); }
  .notice-detail { font-size: .75rem; }
  .segmented { display: inline-flex; flex-wrap: wrap; gap: .125rem; padding: .2rem; background: var(--bg-elevated); border: 1px solid var(--border); border-radius: var(--radius-sm); }
  .segmented button { padding: .3rem .55rem; border-radius: .375rem; font-size: .75rem; color: var(--text-secondary); white-space: nowrap; cursor: pointer; }
  .segmented button[aria-pressed='true'] { background: var(--bg-primary); color: var(--text-primary); box-shadow: var(--shadow-sm); font-weight: 650; }
  .segmented button:hover, .sort-button:hover { color: var(--text-primary); }
  .chart-toolbar { display: flex; gap: .65rem; align-items: center; margin: .8rem 0 .25rem; }
  .chart-body { position: relative; height: clamp(180px, 30vh, 235px); }
  .table-heading { padding: 1rem 1.25rem .7rem; }
  .traffic-table, .protocol-row { font-size: .8125rem; }
  .traffic-table { width: 100%; table-layout: fixed; border-collapse: collapse; text-align: end; }
  .traffic-table th, .traffic-table td { padding: .625rem .68rem; border-top: 1px solid var(--border); vertical-align: middle; }
  .traffic-table thead { background: var(--bg-elevated); color: var(--text-secondary); font-size: .75rem; }
  .traffic-table th:first-child { width: 43%; text-align: start; padding-inline-start: 1.25rem; }
  .traffic-table :is(th, td):last-child { width: 17%; padding-inline-end: 1.25rem; }
  .traffic-table tbody tr:hover { background: var(--bg-elevated); }
  .table-rate { color: var(--text-primary); font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
  .unreported { color: var(--text-secondary); }
  .sort-button { display: inline-flex; align-items: center; justify-content: flex-end; gap: .25rem; cursor: pointer; text-align: end; }
  .sort-button span { min-width: 0; overflow-wrap: anywhere; }
  .sort-button :global(svg) { flex: none; }
  .stream-link, .protocol-row h4 { color: var(--text-primary); font-weight: 600; overflow-wrap: anywhere; }
  .stream-link { display: block; }
  .stream-link:hover { color: var(--color-primary); text-decoration: underline; }
  .stream-id { display: block; overflow-wrap: anywhere; font-weight: 400; }
  .table-empty { margin: 0 1.25rem 1.1rem; }
  .protocols { border-top: 1px solid var(--border); }
  .protocols summary { display: flex; align-items: center; gap: .4rem; padding: .8rem 1.25rem; color: var(--text-primary); font-size: .8125rem; font-weight: 550; cursor: pointer; list-style: none; }
  .protocols summary::-webkit-details-marker { display: none; }
  .protocols[open] summary :global(svg) { transform: rotate(180deg); }
  .protocol-list { display: grid; padding: 0 1.25rem .75rem; }
  .protocol-row { display: grid; align-items: start; grid-template-columns: minmax(0, .75fr) repeat(2, minmax(0, 1fr)) minmax(0, 1fr); gap: .35rem 1rem; padding: .55rem 0; border-top: 1px solid var(--border); }
  .protocol-row h4 { font-size: inherit; line-height: inherit; letter-spacing: inherit; }
  .protocol-stat > span:first-child { color: var(--text-secondary); margin-inline-end: .35rem; font-size: .75rem; }
  @media (max-width: 600px) {
    .traffic-overview, .traffic-history { padding: .9rem; }
    .direction { padding: .65rem; }
    .direction-grid { gap: .45rem; }
    .table-heading { padding-inline: .75rem; }
    .traffic-table, .protocol-row { font-size: .75rem; }
    .traffic-table :is(th, td) { padding-inline: .3rem; }
    .traffic-table th:first-child { width: 35%; padding-inline-start: .75rem; }
    .traffic-table :is(th, td):last-child { width: 21%; padding-inline-end: .75rem; }
    .protocol-row { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .protocol-row > :is(h4, small) { grid-column: 1 / -1; }
  }
  @media (max-width: 420px) {
    .sort-button :global(.unsorted-icon) { display: none; }
  }
</style>
