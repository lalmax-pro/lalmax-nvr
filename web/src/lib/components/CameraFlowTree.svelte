<script lang="ts">
  import { onMount } from 'svelte';
  import { Camera, ChevronRight, GitFork, HardDrive, MonitorPlay, Radio, RefreshCw, Route } from 'lucide-svelte';
  import { getCameraFlow, getStreamFlow } from '$lib/api';
  import type { CameraFlow, CameraFlowState } from '$lib/api/flow';
  import { t } from '$lib/i18n';

  interface Props {
    cameraId?: string;
    streamId?: string;
    id?: string;
  }

  let { cameraId, streamId, id }: Props = $props();
  const componentId = $props.id();
  let flow = $state<CameraFlow | null>(null);
  let error = $state('');
  let refreshing = $state(false);
  let request: AbortController | undefined;

  let targetId = $derived(streamId || cameraId);
  let detail = $derived(Boolean(streamId));
  let headingId = $derived(`${id ?? componentId}-heading`);
  let path = $derived(flow?.path ?? (flow?.engine ? 'media' : 'unbound'));
  let sourceState = $derived(flow?.source.status ?? (flow?.source.active ? 'active' : 'unknown'));
  let mediaState = $derived(flow?.media_status ?? (flow?.engine ? (flow.engine.active ? 'active' : 'idle') : 'unknown'));
  let recordingState = $derived(flow?.recording.paused ? 'paused' : (flow?.recording.status ?? 'unknown'));
  let protocols = $derived(Object.entries(flow?.viewers_by_protocol ?? {})
    .filter(([, count]) => count > 0)
    .sort(([a, aCount], [b, bCount]) => bCount - aCount || a.localeCompare(b)));
  let sessions = $derived(protocols.reduce((total, [, count]) => total + count, 0));

  async function refresh() {
    if (request || !targetId) return;
    const load = streamId ? getStreamFlow : getCameraFlow;
    const next = new AbortController();
    request = next;
    refreshing = true;
    try {
      const result = await load(targetId, next.signal);
      if (next.signal.aborted) return;
      flow = result;
      error = '';
    } catch (e) {
      if (!next.signal.aborted) error = e instanceof Error ? e.message : t('flow.unavailable');
    } finally {
      if (request === next) {
        request = undefined;
        refreshing = false;
      }
    }
  }

  $effect(() => {
    request?.abort();
    request = undefined;
    flow = null;
    error = '';
    refreshing = false;
    void refresh();
  });

  onMount(() => {
    const refreshVisible = () => { if (!document.hidden) void refresh(); };
    const timer = window.setInterval(refreshVisible, 10000);
    document.addEventListener('visibilitychange', refreshVisible);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', refreshVisible);
      request?.abort();
    };
  });

  function metricsLink(streamId: string): string {
    return `#/streams/${encodeURIComponent(streamId)}?tab=metrics`;
  }

  function fullPathLink(streamId: string): string {
    return `#/streams/${encodeURIComponent(streamId)}?tab=flow`;
  }

  function mediaStateLabel(state: CameraFlowState): string | undefined {
    const status = flow?.stream_status;
    if (path === 'media' && state === 'idle' && (status === 'offline' || status === 'waiting')) {
      return t(`streams.status.${status}`);
    }
  }

  function protocolName(protocol: string): string {
    const known: Record<string, string> = { 'http-flv': 'HTTP-FLV', 'ws-flv': 'WS-FLV', 'webrtc': 'WebRTC', 'fmp4': 'fMP4' };
    if (!protocol || protocol === 'unknown') return t('flow.unknownProtocol');
    return known[protocol] ?? protocol.toUpperCase();
  }
</script>

{#snippet stateBadge(state: CameraFlowState, label?: string)}
  <span class="flow-state" data-state={state}>{label ?? t(`flow.state.${state}`)}</span>
{/snippet}

{#snippet recorderBranch()}
  {#if flow}
    <div class="branch">
      <div class="branch-title"><HardDrive size={14} aria-hidden="true" /> {t('flow.recording')}</div>
      {@render stateBadge(recordingState, recordingState === 'idle' ? t('flow.notRecording') : undefined)}
      {#if flow.recording.merge_pending > 0}
        <div class="node-meta">{t('flow.mergePending', { n: flow.recording.merge_pending })}</div>
      {/if}
    </div>
  {/if}
{/snippet}

<section {id} class="flow-panel" class:detail aria-labelledby={detail ? headingId : undefined} aria-label={detail ? undefined : t('flow.title')}>
  {#if detail}
    <div class="flow-heading">
      <h2 id={headingId}><Route size={19} aria-hidden="true" />{t('flow.title')}</h2>
      <button type="button" class="btn btn-secondary btn-sm" onclick={() => void refresh()} disabled={refreshing}>
        <RefreshCw size={14} aria-hidden="true" />{t('common.refresh')}
      </button>
    </div>
  {/if}
  {#if error}
    <div class="flow-feedback" role="status">
      <span>{flow ? t('flow.stale') : t('flow.unavailable')}</span>
      <button type="button" class="btn btn-ghost btn-xs" title={error} onclick={() => void refresh()}>{t('common.retry')}</button>
    </div>
  {/if}
  {#if !flow && !error}
    <p class="flow-feedback" role="status">{t(targetId ? 'common.loading' : 'flow.unbound')}</p>
  {:else if flow}
    {@const sourceDetails = [protocolName(flow.protocol || flow.engine?.publisher_protocol || ''), flow.source.url_host, flow.source.transport?.toUpperCase()].filter(Boolean).join(' · ')}
    {@const frameAge = flow.engine?.last_frame_age_s}
    <div class="flow-diagram" class:media-layout={path === 'media'} class:direct-layout={path === 'direct'}>
      <div class="flow-node">
        <span class="flow-icon"><Camera size={15} aria-hidden="true" /></span>
        <div class="node-body">
          <div class="node-line">
            <span class="node-title">{t('flow.source')}</span>
            {@render stateBadge(sourceState, mediaStateLabel(sourceState))}
          </div>
          <div class="node-meta">{sourceDetails}</div>
        </div>
      </div>

      {#if path === 'media'}
        <div class="flow-connector" aria-hidden="true"></div>
        <div class="flow-node media-node">
          <span class="flow-icon"><Radio size={15} aria-hidden="true" /></span>
          <div class="node-body">
            <div class="node-line">
              {#if flow.stream_id}
                <a class="node-title flow-link" href={metricsLink(flow.stream_id)} title={t('flow.viewMetrics')}>
                  {t('flow.engine')} <ChevronRight size={12} aria-hidden="true" />
                </a>
              {:else}
                <span class="node-title">{t('flow.engine')}</span>
              {/if}
              {@render stateBadge(mediaState, mediaStateLabel(mediaState))}
            </div>
            {#if flow.engine}
              <div class="node-meta">
                {[flow.engine.video_codec?.toUpperCase(), flow.engine.audio_codec?.toUpperCase(), flow.engine.fps > 0 ? `${flow.engine.fps.toFixed(1)} fps` : ''].filter(Boolean).join(' · ')}
              </div>
              {#if typeof frameAge === 'number' && frameAge >= 0}
                <div class="node-meta">{t('flow.lastFrame', { sec: frameAge.toFixed(1) })}</div>
              {:else if mediaState === 'active'}
                <div class="node-meta">{t('flow.noFrame')}</div>
              {/if}
            {/if}
          </div>
        </div>
        <div class="branch-grid">
          <div class="branch">
            <div class="branch-title"><MonitorPlay size={14} aria-hidden="true" /> {t('flow.playback')}</div>
            {#if sessions > 0}
              <div class="session-total">{t('flow.sessions', { n: sessions })}</div>
              <ul class="protocols" aria-label={t('flow.protocolSessions')}>
                {#each protocols as [protocol, count] (protocol)}
                  <li>{protocolName(protocol)} <b>{count}</b></li>
                {/each}
              </ul>
            {:else}
              <div class="node-meta">{t(mediaState === 'unknown' ? 'flow.state.unknown' : 'flow.noViewers')}</div>
            {/if}
          </div>
          {@render recorderBranch()}
        </div>
      {:else if path === 'direct'}
        <div class="direct-connection"><Route size={14} aria-hidden="true" /> {t('flow.direct')}</div>
        {@render recorderBranch()}
      {:else}
        <div class="unbound-message">{t('flow.unbound')}</div>
        {@render recorderBranch()}
      {/if}
    </div>
    {#if flow.substream.stream_id || flow.substream.active}
      <div class="flow-substream">
        <GitFork size={14} aria-hidden="true" />
        {#if flow.substream.stream_id && flow.substream.active}
          <a class="flow-link" href={metricsLink(flow.substream.stream_id)}>{t('flow.substream')}</a>
        {:else}
          <span>{t('flow.substream')}</span>
        {/if}
        {@render stateBadge(flow.substream.status ?? (flow.substream.active ? 'active' : 'idle'))}
      </div>
    {/if}
    {#if !detail && path === 'media' && flow.stream_id}
      <div class="flow-footer">
        <a class="flow-link" href={fullPathLink(flow.stream_id)}>{t('flow.viewFullPath')} <ChevronRight size={13} aria-hidden="true" /></a>
      </div>
    {/if}
  {/if}
</section>

<style>
  .flow-panel {
    --flow-line: var(--border-hover);
    container-type: inline-size;
    margin-top: .75rem;
    padding: .625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--bg-secondary);
    font-size: .75rem;
    color: var(--text-secondary);
  }

  .flow-panel.detail {
    margin-top: 0;
    padding: clamp(.9rem, 2vw, 1.4rem);
    border-radius: var(--radius-md);
    font-size: .875rem;
  }

  .flow-heading {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: .7rem;
    margin-bottom: 1rem;
  }

  .flow-heading h2 {
    display: flex;
    align-items: center;
    gap: .5rem;
    font-size: 1.1rem;
    color: var(--text-primary);
    font-weight: 650;
  }

  .detail .flow-diagram { padding-block: .25rem; }
  .detail .flow-node, .detail .branch { padding: .7rem .8rem; }
  .detail .flow-icon { height: 2rem; flex-basis: 2rem; }
  .detail .node-line { flex-wrap: wrap; justify-content: flex-start; gap: .3rem .6rem; }
  .detail .node-meta, .detail .flow-state { font-size: .75rem; }
  .detail .branch-title { margin-bottom: .3rem; }
  .detail .protocols { margin-top: .35rem; }
  .detail .flow-substream { margin-top: .8rem; padding-top: .7rem; }

  .flow-node, .branch {
    min-width: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--bg-primary);
  }

  .flow-node {
    display: flex;
    align-items: flex-start;
    gap: .55rem;
    padding: .45rem .55rem;
  }

  .media-node {
    border-color: color-mix(in srgb, var(--color-primary) 26%, var(--border));
  }

  .flow-icon {
    display: grid;
    place-items: center;
    flex: 0 0 1.7rem;
    height: 1.7rem;
    border-radius: .35rem;
    background: var(--bg-tertiary);
  }

  .media-node .flow-icon {
    background: color-mix(in srgb, var(--color-primary) 12%, var(--bg-primary));
    color: var(--text-primary);
  }

  .node-body { min-width: 0; flex: 1; }
  .node-line, .flow-feedback { display: flex; align-items: center; justify-content: space-between; gap: .4rem; }
  .node-title, .branch-title { font-weight: 650; color: var(--text-primary); }
  .node-meta { overflow-wrap: anywhere; font-size: .72rem; line-height: 1.35; }
  .node-meta:empty { display: none; }
  .flow-link { display: inline-flex; align-items: center; gap: .2rem; text-decoration: underline; text-underline-offset: 3px; }
  .flow-link:hover { color: var(--color-primary-dark); }

  .flow-state {
    display: inline-flex;
    align-items: center;
    gap: .28rem;
    flex: 0 0 auto;
    max-width: 100%;
    font-size: .7rem;
    color: var(--text-secondary);
  }

  .flow-state::before {
    content: '';
    flex: 0 0 .375rem;
    height: .375rem;
    border-radius: 50%;
    background: var(--text-tertiary);
  }

  .flow-state[data-state='active']::before, .flow-state[data-state='writing']::before { background: var(--color-success); }
  .flow-state[data-state='waiting']::before, .flow-state[data-state='paused']::before, .flow-state[data-state='reconnecting']::before { background: var(--color-warning); }
  .flow-state[data-state='error']::before { background: var(--color-danger); }

  .flow-connector {
    position: relative;
    width: 1px;
    height: .6rem;
    margin-left: 1.4rem;
    background: var(--flow-line);
  }

  .flow-connector::after {
    position: absolute;
    bottom: 1px;
    left: -2px;
    width: 5px;
    height: 5px;
    border: solid var(--flow-line);
    border-width: 0 1px 1px 0;
    content: '';
    transform: rotate(45deg);
  }

  .branch-grid {
    position: relative;
    display: grid;
    gap: .4rem;
    margin-left: 1.4rem;
    padding: .5rem 0 0 .75rem;
  }

  .branch-grid::before, .branch-grid .branch::before {
    position: absolute;
    content: '';
    border-color: var(--flow-line);
    border-style: solid;
  }

  .branch-grid::before { top: 0; left: 0; bottom: 0; border-width: 0 0 0 1px; }
  .branch-grid .branch::before { width: .75rem; top: 1rem; right: 100%; border-width: 1px 0 0; }

  .branch {
    position: relative;
    padding: .4rem .55rem;
  }

  .branch-title, .flow-substream, .direct-connection { display: flex; align-items: center; gap: .38rem; }
  .branch-title { margin-bottom: .15rem; }
  .session-total { font-variant-numeric: tabular-nums; }
  .protocols { display: flex; flex-wrap: wrap; gap: .25rem; margin: .25rem 0 0; padding: 0; list-style: none; }
  .protocols li { padding: .08rem .28rem; border-radius: .2rem; background: var(--bg-tertiary); overflow-wrap: anywhere; }
  .protocols b { margin-left: .15em; font-variant-numeric: tabular-nums; color: var(--text-primary); }

  .flow-substream { margin-top: .55rem; padding-top: .4rem; border-top: 1px solid var(--border); }
  .flow-substream .flow-state { margin-left: auto; }
  .direct-connection, .unbound-message { padding: .4rem .55rem; }
  .flow-feedback:not(:last-child) { margin-bottom: .4rem; }
  .flow-footer { display: flex; justify-content: flex-end; padding-top: .6rem; }
  .flow-footer .flow-link { padding-block: .18rem; }

  @container (min-width: 18rem) {
    .flow-panel:not(.detail) .branch-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
      gap: .45rem;
      margin-left: 0;
      padding: .9rem 0 0;
    }
    .flow-panel:not(.detail) .branch-grid::before { top: .4rem; left: 25%; width: 50%; bottom: auto; border-width: 1px 0 0; }
    .flow-panel:not(.detail) .branch-grid::after {
      position: absolute;
      content: '';
      top: 0;
      height: .4rem;
      left: 50%;
      border-left: 1px solid var(--flow-line);
    }
    .flow-panel:not(.detail) .branch-grid .branch::before { width: 0; height: .5rem; top: -.5rem; right: auto; left: 50%; border-width: 0 0 0 1px; }
    .flow-panel:not(.detail) .flow-connector { margin-inline: auto; }
  }

  @container (min-width: 44rem) {
    .detail .media-layout, .detail .direct-layout {
      display: grid;
      align-items: center;
    }

    .detail .media-layout { grid-template-columns: minmax(0, 1fr) 2rem minmax(0, 1fr) minmax(0, 1.35fr); }
    .detail .direct-layout { grid-template-columns: minmax(0, 1fr) auto minmax(0, 1.35fr); }
    .detail .direct-connection { padding-inline: .9rem; }
    .detail .flow-connector { width: auto; height: 1px; margin: 0; }
    .detail .flow-connector::after { inset: auto 2px -2px auto; transform: rotate(-45deg); }

    .detail .branch-grid {
      --branch-link: 1rem;
      --branch-gap: .7rem;
      gap: var(--branch-gap);
      margin: 0;
      padding: 0 0 0 calc(var(--branch-link) * 2);
    }

    .detail .branch-grid::before {
      top: 50%;
      bottom: auto;
      left: 0;
      width: var(--branch-link);
      border-width: 1px 0 0;
    }

    .detail .branch-grid .branch::before {
      top: 50%;
      right: 100%;
      width: var(--branch-link);
    }

    .detail .branch-grid .branch::after {
      position: absolute;
      left: calc(-1 * var(--branch-link) - 1px);
      border-left: 1px solid var(--flow-line);
      content: '';
    }

    .detail .branch-grid .branch:first-child::after { top: 50%; bottom: calc(-.5 * var(--branch-gap) - 1px); }
    .detail .branch-grid .branch:last-child::after { top: calc(-.5 * var(--branch-gap) - 1px); bottom: 50%; }
  }
</style>
