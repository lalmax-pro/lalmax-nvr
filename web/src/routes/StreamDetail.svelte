<script lang="ts">
  import { onMount, onDestroy, tick } from 'svelte';
  import { getStream, unbindCamera, promoteStream, deleteStream, kickPublisher, deleteCamera, listStreamHistory, getStreamMetricsHistory, getStreamingSettings, subscribeNvrEvents, streamMediaURL, updateStream } from '$lib/api';
  import type { StreamHistorySession, StreamInfo, StreamMetricSample, StreamMetricsPeriod } from '$lib/api';
  import { getStreamStatus } from '$lib/api/streams';
  import { loadChart, createStreamMetricChart, updateStreamMetricChart } from '$lib/charts';
  import { t } from '$lib/i18n';
  import { loadGBChannelNames, gbDisplayName, type ChannelNames } from '$lib/gb-channel-names';
  import { showToast } from '$lib/toast';
  import {
    ArrowLeft,
    RefreshCw,
    AlertCircle,
    Play,
    Pause,
    Radio,
    Users,
    Video,
    AudioLines,
    Activity,
    BarChart3,
    Link,
    Unlink,
    ArrowUpCircle,
    CalendarClock,
    Trash2,
    UserMinus,
    Copy,
    Clock,
    GitFork,
    Wifi,
    WifiOff,
    Pencil,
  } from 'lucide-svelte';
  import VideoPlayer from '../components/VideoPlayer.svelte';
  import WebRTCPlayer from '../components/WebRTCPlayer.svelte';
  import FlvPlayer from '../components/FlvPlayer.svelte';
  import CopyableStreamURL from '$lib/components/CopyableStreamURL.svelte';
  import CameraFlowTree from '$lib/components/CameraFlowTree.svelte';
  import PlaybackQualityPanel from '$lib/components/PlaybackQualityPanel.svelte';
  import { PlaybackQualitySession } from '$lib/playback-quality';
  import { listStreamTranscodeVariants, transcodePreviewFLVURL, acquireTranscodeDemandLease, renewTranscodeDemandLease, releaseTranscodeDemandLease, type TranscodeDemandLease, type TranscodeVariant } from '$lib/api/transcoding';

  let { streamId = '', initialTab = '' }: { streamId?: string; initialTab?: string } = $props();

  let stream = $state<StreamInfo | null>(null);
  let loading = $state(true);
  let error = $state('');
  let refreshTimer: number | undefined;
  let streamRequest: AbortController | undefined;
  let streamHistory = $state<StreamHistorySession[]>([]);
  let historyLoading = $state(true);

  // Tabs
  type DetailTab = 'detail' | 'flow' | 'metrics' | 'urls' | 'actions';
  let activeTab = $derived<DetailTab>(initialTab === 'flow' || initialTab === 'metrics' || initialTab === 'urls' || initialTab === 'actions' ? initialTab : 'detail');

  $effect(() => {
    if (activeTab === 'flow' || activeTab === 'metrics') window.scrollTo({ top: 0, behavior: 'instant' });
  });

  // Live metrics tab
  let metricsPeriod = $state<StreamMetricsPeriod>('15m');
  let metricSamples = $state<StreamMetricSample[]>([]);
  let metricsLoading = $state(false);
  let metricsError = $state('');
  let latestMetric = $derived(metricSamples.at(-1));
  let fpsCanvas = $state<HTMLCanvasElement>();
  let bitrateCanvas = $state<HTMLCanvasElement>();
  let subscribersCanvas = $state<HTMLCanvasElement>();
  let ChartJs: any = null;
  let fpsChart: any = null;
  let bitrateChart: any = null;
  let subsChart: any = null;

  // Player state
  // Empty until resolved from the configured default protocol (Settings page)
  // or the first available protocol — avoids rendering the wrong player first.
  let selectedProtocol = $state<string>('');
  // Default playback protocol from Settings; applied until the user picks one.
  let configuredDefaultProtocol = $state<string>('wasm');
  let userPickedProtocol = $state(false);
  let selectedVariantJobID = $state(''); // empty = original media stream
  let currentDemandLease = $state<TranscodeDemandLease | null>(null);
  let demandRenewTimer: number | undefined;
  let demandPollTimer: number | undefined;
  let outputSelectionSerial = 0;
  let derivedVariants = $state<TranscodeVariant[]>([]);
  let derivedVariantsError = $state('');
  let derivedRequest = 0;
  let selectedVariant = $derived(derivedVariants.find(v => v.job_id === selectedVariantJobID));
  const webPlayableProtocols = new Set(['hls', 'll-hls', 'flv', 'ws-flv', 'webrtc', 'fmp4', 'wasm']);

  // Dialog states
  let showPromoteDialog = $state(false);
  let promoteName = $state('');
  let promoteDescription = $state('');
  let promoteLocation = $state('');
  let operating = $state(false);
  let editingName = $state(false);
  let nameInput = $state('');
  let nameInputEl: HTMLInputElement | undefined = $state();
  let savingName = $state(false);

  let gbNames = $state<ChannelNames>(new Map());
  let displayName = $derived(stream ? gbDisplayName(gbNames, [stream.stream_id, stream.camera_id], stream.name || stream.camera_name || stream.stream_id) : '');

  // Lazy-loaded players
  let WasmPlayerComponent = $state<any>(null);
  let wasmPlayerLoading = $state(false);
  let FMP4PlayerComponent = $state<any>(null);
  let fmp4PlayerLoading = $state(false);

  async function loadWasmPlayer() {
    if (WasmPlayerComponent || wasmPlayerLoading) return;
    wasmPlayerLoading = true;
    try {
      const mod = await import('../components/WasmPlayer.svelte');
      WasmPlayerComponent = mod.default;
    } catch (e) {
      console.error('Failed to load WasmPlayer:', e);
    } finally {
      wasmPlayerLoading = false;
    }
  }

  async function loadFMP4Player() {
    if (FMP4PlayerComponent || fmp4PlayerLoading) return;
    fmp4PlayerLoading = true;
    try {
      const mod = await import('../components/FMP4Player.svelte');
      FMP4PlayerComponent = mod.default;
    } catch (e) {
      console.error('Failed to load FMP4Player:', e);
    } finally {
      fmp4PlayerLoading = false;
    }
  }

  function updateStreamState(next: StreamInfo) {
    if (!stream || stream.stream_id !== next.stream_id) {
      stream = next;
      return;
    }

    const current = stream as StreamInfo & Record<string, unknown>;
    const incoming = next as StreamInfo & Record<string, unknown>;

    // Preserve play_urls reference if contents are identical to avoid
    // triggering unnecessary player re-renders via the {#key} block.
    const currentPlayUrls = current.play_urls;
    const incomingPlayUrls = incoming.play_urls;
    const currentIngestUrls = current.ingest_urls;
    const incomingIngestUrls = incoming.ingest_urls;
    delete current.play_urls;
    delete incoming.play_urls;
    delete current.ingest_urls;
    delete incoming.ingest_urls;

    for (const key of Object.keys(current)) {
      if (!(key in incoming)) {
        delete current[key];
      }
    }
    Object.assign(current, incoming);

    // Restore play_urls: keep old reference if JSON content is the same.
    if (currentPlayUrls && incomingPlayUrls &&
        JSON.stringify(currentPlayUrls) === JSON.stringify(incomingPlayUrls)) {
      current.play_urls = currentPlayUrls;
    } else {
      current.play_urls = incomingPlayUrls;
    }
    if (currentIngestUrls && incomingIngestUrls &&
        JSON.stringify(currentIngestUrls) === JSON.stringify(incomingIngestUrls)) {
      current.ingest_urls = currentIngestUrls;
    } else {
      current.ingest_urls = incomingIngestUrls;
    }
  }

  async function loadStream() {
    streamRequest?.abort();
    const controller = new AbortController();
    streamRequest = controller;
    const { signal } = controller;
    loading = stream === null;
    error = '';
    try {
      const next = await getStream(streamId, signal);
      if (signal.aborted) return;
      updateStreamState(next);
      void loadRecentHistory(signal);
    } catch (e) {
      if (!signal.aborted) error = e instanceof Error ? e.message : t('streams.loadFailed');
    } finally {
      if (!signal.aborted) loading = false;
    }
  }

  function derivedStateLabel(state: string): string {
    const key = `transcode.variantState.${state}`;
    const label = t(key);
    return label === key ? state : label;
  }

  async function loadDerivedVariants() {
    const request = ++derivedRequest;
    try {
      const result = await listStreamTranscodeVariants(streamId);
      if (request !== derivedRequest) return;
      derivedVariants = result.variants ?? [];
      derivedVariantsError = '';
    } catch (e) {
      if (request !== derivedRequest) return;
      // A disabled/unavailable transcode service must never block original playback.
      // If the user already selected a variant, retain selection and fail closed.
      derivedVariants = [];
      derivedVariantsError = e instanceof Error ? e.message : t('transcode.outputLoadFailed');
    }
  }

  // Consumer leases are only created by explicit user choice. They are never
  // attached to the original stream and never start on component mount.
  async function selectPlaybackOutput(jobID: string) {
    const serial = ++outputSelectionSerial;
    const oldLease = currentDemandLease;
    currentDemandLease = null;
    selectedVariantJobID = jobID;
    derivedVariantsError = '';
    if (oldLease) void releaseTranscodeDemandLease(streamId, oldLease.token).catch(() => {});
    if (!jobID) return;
    const job = derivedVariants.find(variant => variant.job_id === jobID);
    if (job?.run_policy === 'on_demand') {
      try {
        const result = await acquireTranscodeDemandLease(streamId, job.job_id, job.generation);
        if (outputSelectionSerial !== serial) {
          void releaseTranscodeDemandLease(streamId, result.lease.token).catch(() => {});
          return;
        }
        currentDemandLease = result.lease;
      } catch (e) {
        if (outputSelectionSerial === serial) {
          derivedVariantsError = e instanceof Error ? e.message : t('transcode.demandFailed');
        }
      }
    }
    if (outputSelectionSerial === serial) void loadDerivedVariants();
  }

  async function renewSelectedDemandLease() {
    const lease = currentDemandLease;
    if (!lease || selectedVariantJobID !== lease.job_id) return;
    try {
      const next = await renewTranscodeDemandLease(streamId, lease.token);
      if (currentDemandLease?.token === lease.token) currentDemandLease = next;
    } catch {
      if (currentDemandLease?.token === lease.token) {
        currentDemandLease = null;
        derivedVariantsError = t('transcode.demandExpired');
      }
    }
  }

  async function loadRecentHistory(signal: AbortSignal) {
    historyLoading = streamHistory.length === 0;
    try {
      const response = await listStreamHistory(streamId, 10, signal);
      if (!signal.aborted) streamHistory = response.history;
    } catch (e) {
      if (!signal.aborted) console.warn('[StreamDetail] load recent stream history failed', e);
    } finally {
      if (!signal.aborted) historyLoading = false;
    }
  }

  function goBack() {
    window.location.hash = '#/streams';
  }

  // ── Live metrics tab ────────────────────────────────────────────────────

  $effect(() => {
    const id = stream?.stream_id;
    const period = metricsPeriod;
    if (activeTab !== 'metrics' || !id) return;

    const streamID = id;
    const controller = new AbortController();
    const { signal } = controller;
    let running = false;
    metricSamples = [];
    metricsError = '';
    metricsLoading = true;

    async function refreshMetrics() {
      if (running) return;
      running = true;
      try {
        const samples = await getStreamMetricsHistory(streamID, period, signal);
        if (signal.aborted) return;
        metricSamples = samples;
        metricsError = '';
        metricsLoading = false;
        await tick();
        if (!signal.aborted) await renderMetricCharts(samples, signal);
      } catch (e) {
        if (!signal.aborted) metricsError = e instanceof Error ? e.message : t('streams.loadFailed');
      } finally {
        if (!signal.aborted) metricsLoading = false;
        running = false;
      }
    }

    void refreshMetrics();
    const timer = window.setInterval(() => { if (!document.hidden) void refreshMetrics(); }, 5000);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      destroyMetricCharts();
    };
  });

  async function renderMetricCharts(samples: StreamMetricSample[], signal: AbortSignal) {
    if (!samples.length) {
      destroyMetricCharts();
      return;
    }
    ChartJs ??= await loadChart();
    if (signal.aborted || !fpsCanvas || !bitrateCanvas || !subscribersCanvas) return;

    const fps = [{ label: t('streams.metricFps'), color: 'rgba(56, 189, 248, 0.85)', values: samples.map(s => s.in_fps > 0 ? +s.in_fps.toFixed(1) : null) }];
    const bitrate = [
      { label: t('streams.metricIngress'), color: 'rgba(59, 130, 246, 0.9)', values: samples.map(s => s.in_kbps ?? null) },
      { label: t('streams.metricEgress'), color: 'rgba(139, 92, 246, 0.9)', values: samples.map(s => s.out_kbps ?? null) },
    ];
    const subscribers = [{ label: t('streams.metricSubscribers'), color: 'rgba(16, 185, 129, 0.85)', values: samples.map(s => s.subscribers) }];
    const timestamps = samples.map(s => s.ts);

    if (fpsChart && bitrateChart && subsChart) {
      updateStreamMetricChart(fpsChart, timestamps, fps);
      updateStreamMetricChart(bitrateChart, timestamps, bitrate);
      updateStreamMetricChart(subsChart, timestamps, subscribers);
    } else {
      fpsChart = createStreamMetricChart(ChartJs, fpsCanvas, timestamps, fps, 'fps');
      bitrateChart = createStreamMetricChart(ChartJs, bitrateCanvas, timestamps, bitrate, 'kbps');
      subsChart = createStreamMetricChart(ChartJs, subscribersCanvas, timestamps, subscribers, '');
    }
  }

  function destroyMetricCharts() {
    fpsChart?.destroy();
    bitrateChart?.destroy();
    subsChart?.destroy();
    fpsChart = bitrateChart = subsChart = null;
  }

  function switchTab(tab: DetailTab) {
    if (tab === activeTab) return;
    const path = `#/streams/${encodeURIComponent(streamId)}`;
    window.location.hash = tab === 'detail' ? path : `${path}?tab=${tab}`;
  }

  function getPlayURL(protocol: string): string {
    if (!stream?.play_urls) return '';
    const found = stream.play_urls.find(p => p.protocol === protocol);
    return found?.url || '';
  }

  function getPlayerURL(protocol: string): string {
    if (!stream) return '';
    if (protocol === 'flv' || protocol === 'ws-flv') return streamMediaURL(stream.stream_id, protocol);
    if (protocol === 'hls') return streamMediaURL(stream.stream_id, 'hls');
    if (protocol === 'll-hls') return streamMediaURL(stream.stream_id, 'll-hls');
    if (protocol === 'fmp4') return streamMediaURL(stream.stream_id, 'fmp4');
    if (protocol === 'webrtc') return streamMediaURL(stream.stream_id, 'webrtc');
    if (protocol === 'wasm') return streamMediaURL(stream.stream_id, 'ws');
    return getPlayURL(protocol);
  }

  // Protocols that imply a browser-decodable H.264/H.265 video transport.
  // WebCodecs ("wasm") plays these over the generic WebSocket endpoint.
  const videoTransports = ['hls', 'll-hls', 'flv', 'ws-flv', 'webrtc', 'fmp4'];

  function getAvailableProtocols(): string[] {
    if (!stream?.play_urls) return [];
    const backend = stream.play_urls
      .map(p => p.protocol)
      .filter(protocol => webPlayableProtocols.has(protocol));
    // Offer WebCodecs as the preferred option whenever the stream exposes a
    // decodable video transport — it needs no backend play_url of its own.
    if (backend.some(p => videoTransports.includes(p)) && !backend.includes('wasm')) {
      return ['wasm', ...backend];
    }
    return backend;
  }

  function protocolLabel(protocol: string): string {
    switch (protocol) {
      case 'hls': return 'HLS';
      case 'll-hls': return 'LL-HLS';
      case 'flv': return 'FLV';
      case 'ws-flv': return 'WS-FLV';
      case 'webrtc': return 'WHEP';
      case 'fmp4': return 'fMP4';
      case 'wasm': return 'WebCodecs';
      case 'rtmp': return 'RTMP';
      case 'rtsp': return 'RTSP';
      case 'whip': return 'WHIP';
      default: return protocol.toUpperCase();
    }
  }

  function sourceTypeLabel(type: string): string {
    switch (type) {
      case 'camera': return t('streams.sourceCamera');
      case 'voip': return t('streams.sourceVoIP');
      case 'iptv': return t('streams.sourceIPTV');
      case 'emby': return t('streams.sourceEmby');
      case 'gb28181': return t('streams.sourceGB28181');
      case 'rtmp_push': return t('streams.sourceRTMPPush');
      case 'srt_push': return t('streams.sourceSRTPush');
      case 'whip_push': return t('streams.sourceWHIPPush');
      case 'local_video': return '本地视频循环';
      case 'relay_pull': return t('streams.sourceRelayPull');
      case 'push': return t('streams.sourcePush');
      default: return t('streams.sourceStream');
    }
  }

  let status = $derived(stream ? getStreamStatus(stream) : 'waiting');
  // Keep the GB28181 player attached while signaling is established and video is still arriving.
  let canPlay = $derived(
    (status === 'online' || (status === 'waiting' && stream?.gb28181_playing)) && getAvailableProtocols().length > 0
  );
  let derivedPlayable = $derived(selectedVariant?.state === 'running' && (
    selectedVariant.run_policy !== 'on_demand' || !!currentDemandLease
  ));
  let previewKey = $derived.by(() => {
    if (!stream || activeTab === 'flow' || activeTab === 'metrics') return '';
    if (selectedVariantJobID) return derivedPlayable ? `${stream.stream_id}:variant:${selectedVariantJobID}` : '';
    return canPlay && selectedProtocol ? `${stream.stream_id}:${selectedProtocol}:${getPlayerURL(selectedProtocol)}` : '';
  });
  let previewQuality = $derived(previewKey ? new PlaybackQualitySession() : undefined);

  function formatTime(value?: string): string {
    if (!value) return t('streams.unknown');
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return value;
    return date.toLocaleString();
  }

  function formatDuration(startedAt?: string): string {
    if (!startedAt) return '—';
    const start = new Date(startedAt);
    if (Number.isNaN(start.getTime())) return '—';
    const now = new Date();
    const diff = Math.floor((now.getTime() - start.getTime()) / 1000);
    const hours = Math.floor(diff / 3600);
    const minutes = Math.floor((diff % 3600) / 60);
    const seconds = diff % 60;
    if (hours > 0) return `${hours}h ${minutes}m ${seconds}s`;
    if (minutes > 0) return `${minutes}m ${seconds}s`;
    return `${seconds}s`;
  }

  function formatElapsed(durationSec: number): string {
    const totalSeconds = Math.max(0, Math.floor(durationSec || 0));
    const hours = Math.floor(totalSeconds / 3600);
    const minutes = Math.floor((totalSeconds % 3600) / 60);
    const seconds = totalSeconds % 60;
    if (hours > 0) return `${hours}h ${minutes}m`;
    if (minutes > 0) return `${minutes}m ${seconds}s`;
    return `${seconds}s`;
  }

  function offlineReasonLabel(reason?: string): string {
    if (!reason) return t('streams.offlineReason.unknown');
    const labels: Record<string, string> = {
      unknown: t('streams.offlineReason.unknown'),
      publisher_stopped: t('streams.offlineReason.publisherStopped'),
      relay_pull_stopped: t('streams.offlineReason.relayPullStopped'),
      source_ended: t('streams.offlineReason.sourceEnded'),
      media_stopped: t('streams.offlineReason.mediaStopped'),
      playback_completed: t('streams.offlineReason.playbackCompleted'),
      stopped: t('streams.offlineReason.stopped'),
      process_restarted: t('streams.offlineReason.processRestarted'),
      upstream_error: t('streams.offlineReason.upstreamError'),
    };
    return labels[reason] || reason;
  }

  function formatBitrate(kbits?: number | null): string {
    if (kbits == null || kbits < 0) return '—';
    if (kbits >= 1000) return `${(kbits / 1000).toFixed(2)} Mbps`;
    return `${kbits.toFixed(0)} kbps`;
  }

  async function handleUnbind() {
    if (!stream) return;
    if (!confirm(t('streams.confirmUnbind'))) return;
    operating = true;
    try {
      await unbindCamera(stream.stream_id);
      showToast(t('streams.unbindSuccess'), 'success');
      await loadStream();
    } catch (e) {
      showToast(e instanceof Error ? e.message : t('streams.unbindFailed'), 'error');
    } finally {
      operating = false;
    }
  }

  async function handleDemote() {
    if (!stream) return;
    if (!confirm(t('streams.confirmDemote'))) return;
    operating = true;
    try {
      await deleteCamera(stream.camera_id || stream.stream_id);
      showToast(t('streams.demoteSuccess'), 'success');
      await loadStream();
    } catch (e) {
      showToast(e instanceof Error ? e.message : t('streams.demoteFailed'), 'error');
    } finally {
      operating = false;
    }
  }

  async function handlePromote() {
    if (!stream || !promoteName) return;
    operating = true;
    try {
      await promoteStream(stream.stream_id, {
        name: promoteName,
        description: promoteDescription,
        location: promoteLocation,
      });
      showToast(t('streams.promoteSuccess'), 'success');
      showPromoteDialog = false;
      promoteName = '';
      promoteDescription = '';
      promoteLocation = '';
      await loadStream();
    } catch (e) {
      showToast(e instanceof Error ? e.message : t('streams.promoteFailed'), 'error');
    } finally {
      operating = false;
    }
  }

  async function handleDelete() {
    if (!stream) return;
    if (!confirm(t('streams.confirmDelete'))) return;
    operating = true;
    try {
      await deleteStream(stream.stream_id);
      showToast(t('streams.deleteSuccess'), 'success');
      goBack();
    } catch (e) {
      showToast(e instanceof Error ? e.message : t('streams.deleteFailed'), 'error');
    } finally {
      operating = false;
    }
  }

  function startEditName() {
    nameInput = displayName;
    editingName = true;
  }

  function cancelEditName() {
    editingName = false;
    nameInput = displayName;
  }

  async function saveDisplayName() {
    if (!stream || savingName) {
      editingName = false;
      return;
    }
    const trimmed = nameInput.trim();
    if (trimmed === displayName) {
      editingName = false;
      return;
    }
    savingName = true;
    try {
      const next = await updateStream(stream.stream_id, { name: trimmed });
      updateStreamState(next);
      showToast(t('streams.nameUpdated'), 'success');
    } catch (e) {
      showToast(e instanceof Error ? e.message : t('streams.nameUpdateFailed'), 'error');
    } finally {
      savingName = false;
      editingName = false;
    }
  }

  $effect(() => {
    if (editingName && nameInputEl) {
      nameInputEl.focus();
      nameInputEl.select();
    }
  });

  async function handleKickPublisher() {
    if (!stream) return;
    if (!confirm(t('streams.confirmKick'))) return;
    operating = true;
    try {
      await kickPublisher(stream.stream_id);
      showToast(t('streams.kickSuccess'), 'success');
      await loadStream();
    } catch (e) {
      showToast(e instanceof Error ? e.message : t('streams.kickFailed'), 'error');
    } finally {
      operating = false;
    }
  }

  function closePromoteDialog() {
    showPromoteDialog = false;
  }

  function handleDialogOverlayKeydown(event: KeyboardEvent, close: () => void) {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      close();
      return;
    }
    if (event.key === 'Escape') {
      event.preventDefault();
      close();
    }
  }

  function handleDialogKeydown(event: KeyboardEvent) {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
    }
  }

  function stopDialogClick(event: MouseEvent) {
    event.stopPropagation();
  }

  $effect(() => {
    const available = getAvailableProtocols();
    if (available.length === 0) return;
    // Until the user explicitly picks a protocol, prefer the configured default
    // (Settings → default playback protocol) when it is available here.
    if (!userPickedProtocol && available.includes(configuredDefaultProtocol)) {
      if (selectedProtocol !== configuredDefaultProtocol) {
        selectedProtocol = configuredDefaultProtocol;
      }
      return;
    }
    if (!available.includes(selectedProtocol)) {
      selectedProtocol = available[0];
    }
  });

  $effect(() => {
    if (!stream) return;
    const available = getAvailableProtocols();
    console.info('[StreamDetail] player selection', {
      streamId: stream.stream_id,
      selectedProtocol,
      availableProtocols: available,
      // Never print token-bearing media URLs or playback credentials.
    });
  });

  $effect(() => {
    if (selectedProtocol === 'wasm') loadWasmPlayer();
    if (selectedProtocol === 'fmp4') loadFMP4Player();
  });

  $effect(() => {
    const cameraId = stream?.camera_id;
    if (cameraId) return subscribeNvrEvents({ camera_id: cameraId }, () => { void loadStream(); }, { debounceMs: 400 });
  });

  onMount(() => {
    void loadGBChannelNames().then(names => { gbNames = names; }).catch(() => {});
    if (!streamId) {
      error = t('streams.streamIdRequired');
      loading = false;
      return;
    }
    loadStream();
    void loadDerivedVariants();
    demandPollTimer = window.setInterval(() => {
      if (selectedVariantJobID && !document.hidden) void loadDerivedVariants();
    }, 2000);
    demandRenewTimer = window.setInterval(() => { void renewSelectedDemandLease(); }, 45000);
    // Resolve the configured default playback protocol (Settings page).
    getStreamingSettings()
      .then(config => {
        if (config.default_protocol) configuredDefaultProtocol = config.default_protocol;
      })
      .catch(() => { /* keep fallback default */ });
    refreshTimer = window.setInterval(() => {
      void loadDerivedVariants();
      void loadStream();
      void loadGBChannelNames().then(names => { gbNames = names; }).catch(() => {});
    }, 15000);
  });

  onDestroy(() => {
    ++outputSelectionSerial;
    if (demandPollTimer) window.clearInterval(demandPollTimer);
    if (demandRenewTimer) window.clearInterval(demandRenewTimer);
    if (currentDemandLease) void releaseTranscodeDemandLease(streamId, currentDemandLease.token).catch(() => {});
    currentDemandLease = null;
    streamRequest?.abort();
    if (refreshTimer) {
      window.clearInterval(refreshTimer);
    }
  });
</script>

<div class="stream-detail-page">
  <main class="stream-detail-shell">
    <!-- Loading state -->
    {#if loading && !stream}
      <div class="loading-card">
        <div class="spinner"></div>
        <p>{t('common.loading')}</p>
      </div>
    {:else if error}
      <div class="error-card">
        <AlertCircle size={48} />
        <div>
          <h3>{t('common.error')}</h3>
          <p>{error}</p>
        </div>
        <div class="error-actions">
          <button class="btn btn-primary btn-sm" onclick={loadStream}>
            <RefreshCw size={14} />
            {t('common.retry')}
          </button>
          <button class="btn btn-secondary btn-sm" onclick={goBack}>
            {t('streams.backToList')}
          </button>
        </div>
      </div>
    {:else if stream}
      {@const encodedStreamId = encodeURIComponent(stream.stream_id)}
      <!-- Header -->
      <header class="detail-header glass">
        <div class="header-left">
          <button class="btn btn-ghost btn-sm header-back" onclick={goBack}>
            <ArrowLeft size={16} />
            {t('streams.title')}
          </button>
          <div class="header-info">
            {#if editingName}
              <input
                bind:this={nameInputEl}
                type="text"
                class="header-name-input"
                bind:value={nameInput}
                maxlength="128"
                aria-label={t('streams.displayName')}
                disabled={savingName}
                onkeydown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    void saveDisplayName();
                  }
                  if (e.key === 'Escape') {
                    e.preventDefault();
                    cancelEditName();
                  }
                }}
                onblur={() => { void saveDisplayName(); }}
              />
            {:else}
              <div class="header-title-row">
                <h1>{displayName}</h1>
                <button
                  type="button"
                  class="btn btn-ghost btn-xs"
                  title={t('streams.editName')}
                  aria-label={t('streams.editName')}
                  onclick={startEditName}
                >
                  <Pencil size={14} />
                </button>
              </div>
            {/if}
            <div class="header-meta">
              <span class="stream-id-badge">{stream.stream_id}</span>
              <span class="status-badge" class:status-active={status === 'online'} class:status-offline={status === 'offline'} class:status-inactive={status === 'waiting'}>
                {#if status === 'online'}
                  <Radio size={12} />
                {:else if status === 'waiting'}
                  <Pause size={12} />
                {:else}
                  <WifiOff size={12} />
                {/if}
                {t(`streams.status.${status}`)}
              </span>
              <span class="source-badge">{sourceTypeLabel(stream.source_type)}</span>
              {#if stream.managed}
                <span class="managed-badge">
                  <Link size={12} />
                  {t('streams.managed')}
                </span>
              {/if}
            </div>
          </div>
        </div>
        <div class="header-actions">
          <button class="btn btn-ghost btn-sm" onclick={loadStream} disabled={loading}>
            <RefreshCw size={14} style={loading ? 'animation: spin 1s linear infinite;' : undefined} />
            {t('common.refresh')}
          </button>
        </div>
      </header>

      <!-- Main content -->
      <div class="detail-body">
        {#if activeTab !== 'flow' && activeTab !== 'metrics'}
        <section class="player-section glass">
          <div class="section-header">
            <h2>
              <Play size={18} />
              {t('streams.player')}
            </h2>
            {#if derivedVariants.length > 0 || selectedVariantJobID}
              <label class="input-label" for="stream-derived-output">{t('transcode.playbackOutput')}</label>
              <select
                id="stream-derived-output"
                class="form-input"
                value={selectedVariantJobID}
                onchange={e => void selectPlaybackOutput(e.currentTarget.value)}
              >
                <option value="">{t('transcode.originalOutput')}</option>
                {#each derivedVariants as variant (variant.job_id)}
                  <option value={variant.job_id}>
                    {t('transcode.derivedOutputOption', { profile: variant.profile_id, job: variant.job_id, state: derivedStateLabel(variant.state) })}
                  </option>
                {/each}
                {#if selectedVariantJobID && !selectedVariant}
                  <option value={selectedVariantJobID}>{t('transcode.selectedOutputUnavailable')}</option>
                {/if}
              </select>
            {/if}
            {#if !selectedVariantJobID && stream.play_urls?.length}
              <div class="protocol-selector">
                {#each getAvailableProtocols() as protocol}
                  <button
                    class="protocol-btn"
                    class:active={selectedProtocol === protocol}
                    onclick={() => {
                      console.info('[StreamDetail] protocol click', {
                        streamId: stream.stream_id,
                        protocol,
                        // No media URL in diagnostics (it can contain bearer credentials).
                      });
                      userPickedProtocol = true;
                      selectedProtocol = protocol;
                    }}
                  >
                    {protocolLabel(protocol)}
                  </button>
                {/each}
              </div>
            {/if}
          </div>

          {#if selectedVariantJobID}
            <div class="player-container">
              {#if derivedPlayable}
                {#key previewKey}
                  <FlvPlayer
                    cameraId={encodedStreamId}
                    cameraName={displayName + ' · ' + t('transcode.derivedStream')}
                    streamUrl={transcodePreviewFLVURL(stream.stream_id, selectedVariantJobID)}
                    allowSnapshotFallback={false}
                    protocol="flv"
                    expanded={true}
                    qoe={previewQuality}
                  />
                {/key}
              {:else}
                <div class="player-inactive" role="status">
                  <WifiOff size={40} />
                  <p>{t('transcode.outputNotReady', { reason: derivedVariantsError || selectedVariant?.error_code || (selectedVariant ? derivedStateLabel(selectedVariant.state) : t('transcode.outputUnavailable')) })}</p>
                  <p class="hint">{t('transcode.outputNotReadyHint')}</p>
                </div>
              {/if}
            </div>
          {:else if canPlay}
              <div class="player-container">
                {#if !selectedProtocol}
                  <!-- Resolving the configured default protocol -->
                  <div class="player-loading"><div class="spinner"></div></div>
                {:else}
                {#key previewKey}
                  {#if selectedProtocol === 'webrtc'}
                    <WebRTCPlayer
                      cameraId={encodedStreamId}
                      cameraName={displayName}
                      whepUrl={streamMediaURL(stream.stream_id, 'webrtc')}
                      expanded={true}
                      qoe={previewQuality}
                    />
                  {:else if selectedProtocol === 'flv' || selectedProtocol === 'ws-flv'}
                    <FlvPlayer
                      cameraId={encodedStreamId}
                      cameraName={displayName}
                      streamUrl={getPlayerURL(selectedProtocol)}
                      protocol={selectedProtocol === 'ws-flv' ? 'ws-flv' : 'flv'}
                      expanded={true}
                      qoe={previewQuality}
                    />
                  {:else if selectedProtocol === 'wasm' && WasmPlayerComponent}
                    {@const WasmPlayer = WasmPlayerComponent}
                    <WasmPlayer
                      cameraId={encodedStreamId}
                      cameraName={displayName}
                      wsPath={streamMediaURL(stream.stream_id, 'ws')}
                      expanded={true}
                      qoe={previewQuality}
                      onFallbackNeeded={() => {
                        const fallback = getAvailableProtocols().find(p => p !== 'wasm');
                        if (fallback) selectedProtocol = fallback;
                      }}
                    />
                  {:else if selectedProtocol === 'fmp4' && FMP4PlayerComponent}
                    {@const FMP4Player = FMP4PlayerComponent}
                    <FMP4Player
                      cameraId={encodedStreamId}
                      cameraName={displayName}
                      streamUrl={streamMediaURL(stream.stream_id, 'fmp4')}
                      expanded={true}
                      qoe={previewQuality}
                    />
                  {:else if selectedProtocol === 'wasm' || selectedProtocol === 'fmp4'}
                    <div class="player-loading"><div class="spinner"></div></div>
                  {:else}
                    <VideoPlayer
                      cameraId={encodedStreamId}
                      cameraName={displayName}
                      streamUrl={getPlayerURL(selectedProtocol) || getPlayerURL('hls')}
                      cameraProtocol={selectedProtocol}
                      protocol={selectedProtocol}
                      expanded={true}
                      qoe={previewQuality}
                    />
                  {/if}
                {/key}
                {/if}
              </div>
          {:else}
            <div class="player-inactive" role="status">
              <WifiOff size={48} />
              {#if status === 'offline'}
                <p>{t('streams.streamOffline')}</p>
                <p class="hint">{t('streams.streamOfflineHint')}</p>
              {:else if status === 'waiting'}
                <p>{t('streams.streamInactive')}</p>
                <p class="hint">{t('streams.streamInactiveHint')}</p>
              {:else}
                <p>{t('streams.noBrowserPlayback')}</p>
              {/if}
            </div>
          {/if}
          {#if previewQuality}
            <div class="player-quality">
              <PlaybackQualityPanel session={previewQuality} protocol={selectedVariantJobID ? 'flv' : selectedProtocol} />
            </div>
          {/if}
        </section>
        {/if}

        <!-- Tab navigation -->
        <nav class="detail-tabs">
          <button class="detail-tab" class:active={activeTab === 'detail'} aria-current={activeTab === 'detail' ? 'page' : undefined} onclick={() => switchTab('detail')}>
            <Activity size={15} />
            {t('streams.tabDetail')}
          </button>
          <button class="detail-tab" class:active={activeTab === 'flow'} aria-current={activeTab === 'flow' ? 'page' : undefined} onclick={() => switchTab('flow')}>
            <GitFork size={15} />
            {t('flow.title')}
          </button>
          <button class="detail-tab" class:active={activeTab === 'metrics'} aria-current={activeTab === 'metrics' ? 'page' : undefined} onclick={() => switchTab('metrics')}>
            <BarChart3 size={15} />
            {t('streams.tabMetrics')}
          </button>
          <button class="detail-tab" class:active={activeTab === 'urls'} aria-current={activeTab === 'urls' ? 'page' : undefined} onclick={() => switchTab('urls')}>
            <Copy size={15} />
            {t('streams.tabUrls')}
          </button>
          <button class="detail-tab" class:active={activeTab === 'actions'} aria-current={activeTab === 'actions' ? 'page' : undefined} onclick={() => switchTab('actions')}>
            <Trash2 size={15} />
            {t('streams.tabActions')}
          </button>
        </nav>

        {#if activeTab === 'detail'}
        <!-- Stream info section -->
        <section class="info-section glass">
          <div class="section-header">
            <h2>
              <Activity size={18} />
              {t('streams.streamInfo')}
            </h2>
          </div>

          <div class="info-grid">
            <div class="info-item">
              <Video size={16} />
              <div>
                <span class="info-label">{t('streams.videoCodec')}</span>
                <strong>{stream.video_codec || '—'}</strong>
              </div>
            </div>
            <div class="info-item">
              <AudioLines size={16} />
              <div>
                <span class="info-label">{t('streams.audioCodec')}</span>
                <strong>{stream.audio_codec || '—'}</strong>
              </div>
            </div>
            <div class="info-item">
              <Activity size={16} />
              <div>
                <span class="info-label">{t('streams.inputFPS')}</span>
                <strong>{stream.in_fps ? stream.in_fps.toFixed(1) : '—'}</strong>
              </div>
            </div>
            <div class="info-item">
              <Activity size={16} />
              <div>
                <span class="info-label">{t('streams.metricIngress')}</span>
                <strong>{formatBitrate(stream.publisher?.read_bitrate_kbits)}</strong>
              </div>
            </div>
            <div class="info-item">
              <Users size={16} />
              <div>
                <span class="info-label">{t('streams.metricSubscribers')}</span>
                <strong>{stream.subscribers?.length || 0}</strong>
              </div>
            </div>
            <div class="info-item">
              <Clock size={16} />
              <div>
                <span class="info-label">{t('streams.lastFrame')}</span>
                <strong>{formatTime(stream.last_frame_time)}</strong>
              </div>
            </div>
            <div class="info-item">
              <Wifi size={16} />
              <div>
                <span class="info-label">{t('streams.engine')}</span>
                <strong>{stream.engine}</strong>
              </div>
            </div>
          </div>

          {#if stream.audio_transcode}
            {@const audio = stream.audio_transcode}
            <section class="publisher-section shared-audio">
              <h3>
                <AudioLines size={16} />
                {t('streams.sharedAudio')}
                <span>{audio.input_codec} → {audio.output_codec}</span>
              </h3>
              <dl>
                <div><dt>{t('streams.audioEncoders')}</dt><dd>{audio.encoders}</dd></div>
                <div><dt>{t('streams.audioConsumers')}</dt><dd>{audio.readers}</dd></div>
                <div><dt>{t('streams.audioStarts')}</dt><dd>{audio.starts}</dd></div>
                <div><dt>{t('streams.audioFailures')}</dt><dd>{audio.errors}</dd></div>
                {#if audio.source_av_offset_ms != null}
                  <div>
                    <dt>{t('streams.sourceAvDelta')}</dt>
                    <dd>{audio.source_av_offset_ms > 0 ? '+' : ''}{audio.source_av_offset_ms} ms</dd>
                  </div>
                {/if}
                {#if audio.output_codec === 'AAC'}
                  <div><dt>{t('streams.paddedAudio')}</dt><dd>{audio.padded_frames}</dd></div>
                  <div><dt>{t('streams.trimmedAudio')}</dt><dd>{audio.trimmed_frames}</dd></div>
                  <div><dt>{t('streams.droppedAudio')}</dt><dd>{audio.dropped_frames}</dd></div>
                {/if}
              </dl>
            </section>
          {/if}

          <!-- Publisher info -->
          {#if stream.publisher}
            <div class="publisher-section">
              <h3>
                <Radio size={16} />
                {t('streams.publisher')}
              </h3>
              <div class="publisher-info">
                <div class="info-item">
                  <span class="info-label">{t('streams.protocol')}</span>
                  <strong>{stream.publisher.protocol}</strong>
                </div>
                <div class="info-item">
                  <span class="info-label">{t('streams.sessionId')}</span>
                  <code>{stream.publisher.session_id}</code>
                </div>
                {#if stream.publisher.remote}
                  <div class="info-item">
                    <span class="info-label">{t('streams.remote')}</span>
                    <code>{stream.publisher.remote}</code>
                  </div>
                {/if}
                <div class="info-item">
                  <span class="info-label">{t('streams.bitrate')}</span>
                  <strong>{formatBitrate(stream.publisher.bitrate_kbits)}</strong>
                </div>
                <div class="info-item">
                  <span class="info-label">{t('streams.readBitrate')}</span>
                  <strong>{formatBitrate(stream.publisher.read_bitrate_kbits)}</strong>
                </div>
                <div class="info-item">
                  <span class="info-label">{t('streams.writeBitrate')}</span>
                  <strong>{formatBitrate(stream.publisher.write_bitrate_kbits)}</strong>
                </div>
              </div>
            </div>
          {/if}

          <!-- Subscribers info -->
          {#if stream.subscribers?.length}
            <div class="subscribers-section">
              <h3>
                <Users size={16} />
                {t('streams.subscribers')} ({stream.subscribers.length})
              </h3>
              <div class="subscribers-list">
                {#each stream.subscribers as sub}
                  <div class="subscriber-item">
                    <span class="sub-protocol">{sub.protocol}</span>
                    <code>{sub.session_id}</code>
                    {#if sub.remote}
                      <span class="sub-remote">{sub.remote}</span>
                    {/if}
                    <span class="sub-remote">{formatBitrate(sub.bitrate_kbits || sub.write_bitrate_kbits || sub.read_bitrate_kbits)}</span>
                  </div>
                {/each}
              </div>
            </div>
          {/if}

          <div class="history-section">
            <h3>
              <Clock size={16} />
              {t('streams.recentOnlineHistory')}
              <span class="history-count">{t('streams.recentOnlineCount', { count: '10' })}</span>
            </h3>
            {#if historyLoading}
              <p class="history-empty">{t('common.loading')}</p>
            {:else if streamHistory.length === 0}
              <p class="history-empty">{t('streams.recentOnlineEmpty')}</p>
            {:else}
              <div class="history-table-wrap">
                <table class="history-table">
                  <thead>
                    <tr>
                      <th>{t('streams.sessionEstablishedAt')}</th>
                      <th>{t('streams.sessionClosedAt')}</th>
                      <th>{t('streams.mediaFirstAvailableAt')}</th>
                      <th>{t('streams.mediaLastEndedAt')}</th>
                      <th>{t('streams.protocol')}</th>
                      <th>{t('streams.offlineReason')}</th>
                      <th>{t('streams.duration')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {#each streamHistory as session (session.id)}
                      <tr>
                        <td>{formatTime(session.started_at)}</td>
                        <td>
                          {#if session.ended_at}
                            {formatTime(session.ended_at)}
                          {:else if status !== 'online'}
                            {t('streams.sessionOpenMediaIdle')}
                          {:else}
                            {t('streams.onlineNow')}
                          {/if}
                        </td>
                        <td>{session.media_started_at ? formatTime(session.media_started_at) : '—'}</td>
                        <td>{session.media_ended_at ? formatTime(session.media_ended_at) : '—'}</td>
                        <td>{session.protocol || '—'}</td>
                        <td>
                          {#if session.ended_at}
                            <span title={session.offline_detail || undefined}>{offlineReasonLabel(session.offline_reason)}</span>
                            {#if session.offline_detail}
                              <small class="history-reason-detail">{session.offline_detail}</small>
                            {/if}
                          {:else}
                            —
                          {/if}
                        </td>
                        <td>{session.ended_at ? formatElapsed(session.duration_sec) : formatDuration(session.started_at)}</td>
                      </tr>
                    {/each}
                  </tbody>
                </table>
              </div>
            {/if}
          </div>
        </section>
        {:else if activeTab === 'flow'}
          <CameraFlowTree id="stream-distribution-path" streamId={stream.stream_id} />
        {:else if activeTab === 'metrics'}
        <!-- Live metrics section -->
        <section class="metrics-section glass">
          <div class="section-header metrics-header">
            <h2>
              <BarChart3 size={18} />
              {t('streams.metrics')}
            </h2>
            <div class="protocol-selector">
              <button class="protocol-btn" class:active={metricsPeriod === '5m'} aria-pressed={metricsPeriod === '5m'} onclick={() => { metricsPeriod = '5m'; }}>
                {t('streams.metricsPeriod5m')}
              </button>
              <button class="protocol-btn" class:active={metricsPeriod === '15m'} aria-pressed={metricsPeriod === '15m'} onclick={() => { metricsPeriod = '15m'; }}>
                {t('streams.metricsPeriod15m')}
              </button>
              <button class="protocol-btn" class:active={metricsPeriod === '30m'} aria-pressed={metricsPeriod === '30m'} onclick={() => { metricsPeriod = '30m'; }}>
                {t('streams.metricsPeriod30m')}
              </button>
            </div>
          </div>

          <p class="metrics-hint">{t('streams.metricsHint')}</p>
          {#if metricsError}
            <p class="metrics-hint th-color-danger" role="alert">{t('streams.metricsLoadError')} {metricsError}</p>
          {/if}

          {#if metricsLoading}
            <div class="metrics-empty" role="status">{t('common.loading')}</div>
          {:else if !latestMetric && !metricsError}
            <div class="metrics-empty">
              <Activity size={32} />
              <p>{t('streams.metricsEmpty')}</p>
            </div>
          {/if}

          {#if latestMetric}
          <dl class="metric-summary">
            <div><dt>{t('streams.metricIngress')}</dt><dd>{formatBitrate(latestMetric.in_kbps)}</dd></div>
            <div>
              <dt>{t('streams.metricEgress')}</dt><dd>{formatBitrate(latestMetric.out_kbps)}</dd>
              {#if latestMetric.unknown_out}<small>{t('streams.metricsMissingEgress', { count: String(latestMetric.unknown_out) })}</small>{/if}
            </div>
            <div><dt>{t('streams.metricFps')}</dt><dd>{latestMetric.in_fps > 0 ? `${latestMetric.in_fps.toFixed(1)} fps` : '—'}</dd></div>
            <div><dt>{t('streams.metricSubscribers')}</dt><dd>{latestMetric.subscribers}</dd></div>
          </dl>
          <p class="metrics-hint metrics-sample-time">{t('streams.metricsSampleTime', { time: formatTime(new Date(latestMetric.ts * 1000).toISOString()) })}</p>
          <div class="metrics-charts">
            <div class="metric-chart-card">
              <span class="metric-chart-title"><Activity size={14} /> {t('streams.metricFps')}</span>
              <div class="metric-chart-canvas" role="img" aria-label={t('streams.metricFps')}><canvas bind:this={fpsCanvas} aria-hidden="true"></canvas></div>
            </div>
            <div class="metric-chart-card">
              <span class="metric-chart-title"><Radio size={14} /> {t('streams.metricBitrate')}</span>
              <div class="metric-chart-canvas" role="img" aria-label={t('streams.metricBitrate')}><canvas bind:this={bitrateCanvas} aria-hidden="true"></canvas></div>
            </div>
            <div class="metric-chart-card">
              <span class="metric-chart-title"><Users size={14} /> {t('streams.metricSubscribers')}</span>
              <div class="metric-chart-canvas" role="img" aria-label={t('streams.metricSubscribers')}><canvas bind:this={subscribersCanvas} aria-hidden="true"></canvas></div>
            </div>
          </div>
          {/if}
        </section>
        {:else if activeTab === 'urls'}
        <!-- Play URLs section -->
        <section class="urls-section glass">
          <div class="section-header">
            <h2>
              <Copy size={18} />
              {t('streams.playUrls')}
            </h2>
          </div>

          {#if stream.play_urls?.length}
            <div class="urls-list">
              {#each stream.play_urls as play}
                <CopyableStreamURL protocol={protocolLabel(play.protocol)} url={play.url} />
              {/each}
            </div>
          {:else}
            <div class="empty-urls">
              <p>{t('streams.noPlayURLs')}</p>
            </div>
          {/if}

          {#if stream.source_type === 'relay_pull'}
            <div class="section-header" style="margin-top: 1.5rem;">
              <h2>
                <Copy size={18} />
                {t('streams.pullSource')}
              </h2>
            </div>
            <p class="th-text-muted text-sm" style="margin: 0 0 0.75rem;">{t('streams.pullSourceHint')}</p>
            {#if stream.source_url}
              <div class="urls-list">
                <CopyableStreamURL protocol={t('streams.inputPull')} url={stream.source_url} />
              </div>
            {:else}
              <div class="empty-urls">
                <p>{t('streams.noPlayURLs')}</p>
              </div>
            {/if}
          {:else}
          <div class="section-header" style="margin-top: 1.5rem;">
            <h2>
              <Copy size={18} />
              {t('streams.ingestUrls')}
            </h2>
          </div>
          <p class="th-text-muted text-sm" style="margin: 0 0 0.75rem;">
            {stream.managed ? t('streams.ingestUrlsHint') : t('streams.ingestUrlsExternalHint')}
          </p>
          {#if stream.ingest_urls?.length}
            <div class="urls-list">
              {#each stream.ingest_urls as ingest}
                <CopyableStreamURL protocol={protocolLabel(ingest.protocol)} url={ingest.url} />
              {/each}
            </div>
          {:else}
            <div class="empty-urls">
              <p>{stream.managed ? t('streams.noIngestURLs') : t('streams.noIngestEnabled')}</p>
            </div>
          {/if}
          {/if}
        </section>
        {:else if activeTab === 'actions'}
        <!-- Actions section -->
        <section class="actions-section glass">
          <div class="section-header">
            <h2>{t('streams.actions')}</h2>
          </div>

          <div class="actions-grid">
            <button class="action-btn" onclick={() => { window.location.hash = `#/recording-plans?stream_id=${encodeURIComponent(stream.stream_id)}`; }}>
              <CalendarClock size={20} />
              <span>{t('streams.recordPlan')}</span>
              <p>{t('streams.recordPlanDesc')}</p>
            </button>
            {#if !stream.managed}
              <button class="action-btn" onclick={() => { showPromoteDialog = true; }}>
                <ArrowUpCircle size={20} />
                <span>{t('streams.promote')}</span>
                <p>{t('streams.promoteDesc')}</p>
              </button>
            {:else if stream.management_type === 'bound'}
              <button class="action-btn" onclick={handleUnbind} disabled={operating}>
                <Unlink size={20} />
                <span>{t('streams.unbindCamera')}</span>
                <p>{t('streams.unbindCameraDesc')}</p>
              </button>
            {:else if stream.management_type === 'promoted'}
              <button class="action-btn" onclick={handleDemote} disabled={operating}>
                <Unlink size={20} />
                <span>{t('streams.demote')}</span>
                <p>{t('streams.demoteDesc')}</p>
              </button>
            {/if}

            {#if stream.publisher}
              <button class="action-btn warning" onclick={handleKickPublisher} disabled={operating}>
                <UserMinus size={20} />
                <span>{t('streams.kickPublisher')}</span>
                <p>{t('streams.kickPublisherDesc')}</p>
              </button>
            {/if}

            <button class="action-btn danger" onclick={handleDelete} disabled={operating}>
              <Trash2 size={20} />
              <span>{t('streams.deleteStream')}</span>
              <p>{t('streams.deleteStreamDesc')}</p>
            </button>
          </div>
        </section>
        {/if}
      </div>
    {/if}
  </main>
</div>

<!-- Promote Stream Dialog -->
{#if showPromoteDialog}
  <div
    class="dialog-overlay"
    role="button"
    tabindex="0"
    aria-label={t('common.cancel')}
    onclick={closePromoteDialog}
    onkeydown={(event) => handleDialogOverlayKeydown(event, closePromoteDialog)}
  >
    <div
      class="dialog glass"
      role="dialog"
      tabindex="-1"
      aria-modal="true"
      aria-labelledby="promote-stream-dialog-title"
      onclick={stopDialogClick}
      onkeydown={handleDialogKeydown}
    >
      <h3 id="promote-stream-dialog-title">{t('streams.promote')}</h3>
      <p>{t('streams.promoteDialogDesc')}</p>
      <div class="dialog-content">
        <label class="form-label">
          {t('streams.cameraName')}
          <input type="text" bind:value={promoteName} class="form-input" placeholder={t('streams.cameraNamePlaceholder')} />
        </label>
        <label class="form-label">
          {t('streams.description')}
          <input type="text" bind:value={promoteDescription} class="form-input" placeholder={t('streams.descriptionPlaceholder')} />
        </label>
        <label class="form-label">
          {t('streams.location')}
          <input type="text" bind:value={promoteLocation} class="form-input" placeholder={t('streams.locationPlaceholder')} />
        </label>
      </div>
      <div class="dialog-actions">
        <button class="btn btn-secondary" onclick={closePromoteDialog}>
          {t('common.cancel')}
        </button>
        <button class="btn btn-primary" onclick={handlePromote} disabled={!promoteName || operating}>
          {operating ? t('common.processing') : t('streams.promoteButton')}
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .stream-detail-page {
    min-height: calc(100vh - 56px);
    background:
      radial-gradient(circle at top left, rgba(37, 99, 235, 0.14), transparent 30%),
      radial-gradient(circle at top right, rgba(14, 165, 233, 0.14), transparent 28%),
      var(--bg-primary);
  }

  .stream-detail-shell {
    max-width: 1400px;
    margin: 0 auto;
    padding: 1rem;
    display: grid;
    gap: 1rem;
  }

  .loading-card,
  .error-card {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 1rem;
    padding: 3rem;
    border-radius: var(--radius-lg);
    border: 1px dashed var(--border);
    color: var(--text-secondary);
    text-align: center;
  }

  .error-card h3 {
    margin: 0;
    color: var(--color-danger);
  }

  .error-actions {
    display: flex;
    gap: 0.5rem;
  }

  .detail-header {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 1rem;
    padding: 1.25rem;
    border-radius: var(--radius-lg);
  }

  .header-left {
    display: flex;
    align-items: flex-start;
    gap: 1rem;
    min-width: 0;
  }

  .header-info { min-width: 0; }
  .header-back, .header-actions { flex-shrink: 0; white-space: nowrap; }

  .header-info h1 {
    margin: 0;
    font-size: 1.5rem;
    font-weight: 700;
    overflow-wrap: anywhere;
  }

  .header-title-row {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    min-width: 0;
  }

  .header-name-input {
    width: min(100%, 28rem);
    font-size: 1.5rem;
    font-weight: 700;
    line-height: 1.2;
    padding: 0.2rem 0.5rem;
    border-radius: var(--radius-md);
    border: 1px solid var(--border);
    background: var(--bg-secondary);
    color: var(--text-primary);
  }

  .header-meta {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    margin-top: 0.5rem;
  }

  .stream-id-badge,
  .status-badge,
  .source-badge,
  .managed-badge {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    padding: 0.25rem 0.6rem;
    border-radius: 999px;
    font-size: 0.75rem;
    font-weight: 600;
  }

  .stream-id-badge {
    background: var(--bg-secondary);
    border: 1px solid var(--border);
    font-family: monospace;
    overflow-wrap: anywhere;
    min-width: 0;
  }

  .status-badge {
    border: 1px solid var(--border);
  }

  .status-active {
    background: rgba(34, 197, 94, 0.15);
    color: var(--color-success);
  }

  .status-inactive {
    background: var(--bg-secondary);
    color: var(--text-secondary);
  }

  .status-offline {
    background: color-mix(in srgb, var(--color-danger) 12%, var(--bg-secondary));
    color: var(--color-danger);
  }

  .source-badge {
    background: rgba(14, 165, 233, 0.15);
    color: var(--color-primary);
  }

  .managed-badge {
    background: rgba(168, 85, 247, 0.15);
    color: #a855f7;
  }

  .header-actions {
    display: flex;
    gap: 0.5rem;
  }

  @media (max-width: 639px) {
    .detail-header {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: center;
      gap: 0.5rem;
      padding: 0.9rem;
    }

    .header-left { display: contents; }
    .header-back { grid-area: 1 / 1; justify-self: start; }
    .header-actions { grid-area: 1 / 2; }
    .header-info { grid-area: 2 / 1 / 3 / -1; }
  }

  .detail-body {
    display: flex;
    flex-direction: column;
    gap: 1rem;
  }

  /* Tab navigation */
  .detail-tabs {
    display: flex;
    gap: 0.25rem;
    flex-wrap: wrap;
    border-bottom: 1px solid var(--border);
    padding-bottom: 0.25rem;
  }

  .detail-tab {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    padding: 0.55rem 1rem;
    border: none;
    background: transparent;
    color: var(--text-secondary);
    font-size: 0.85rem;
    font-weight: 600;
    cursor: pointer;
    border-radius: var(--radius-md) var(--radius-md) 0 0;
    border-bottom: 2px solid transparent;
    transition: all 0.15s ease;
  }

  .detail-tab:hover {
    color: var(--text-primary);
    background: var(--bg-secondary);
  }

  .detail-tab.active {
    color: var(--color-primary);
    border-bottom-color: var(--color-primary);
  }

  .glass {
    background: rgba(255, 255, 255, 0.03);
    border: 1px solid var(--border);
    border-radius: var(--radius-lg);
    backdrop-filter: blur(10px);
  }

  .section-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 1rem 1.25rem;
    border-bottom: 1px solid var(--border);
  }

  .section-header h2 {
    margin: 0;
    font-size: 1rem;
    font-weight: 600;
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }

  /* Live metrics tab */
  .metrics-header {
    flex-wrap: wrap;
    gap: 0.75rem;
  }

  .metrics-hint {
    margin: 0;
    padding: 0.75rem 1.25rem 0;
    font-size: 0.8rem;
    color: var(--text-secondary);
  }

  .metric-summary {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
    margin: 1rem 1.25rem 0;
    padding: 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-md);
    background: var(--bg-secondary);
  }

  .metric-summary dt,
  .metric-summary small {
    color: var(--text-secondary);
    font-size: 0.75rem;
  }

  .metric-summary dd {
    margin: 0.25rem 0 0;
    font-size: 1.25rem;
    font-weight: 650;
    font-variant-numeric: tabular-nums;
  }

  .metrics-sample-time {
    font-size: 0.75rem;
  }

  @media (min-width: 640px) {
    .metric-summary { grid-template-columns: repeat(4, minmax(0, 1fr)); }
  }

  .metrics-charts {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 260px), 1fr));
    gap: 1rem;
    padding: 1rem 1.25rem 1.25rem;
  }

  .metric-chart-card {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding: 0.85rem;
    border-radius: var(--radius-md);
    border: 1px solid var(--border);
    background: rgba(255, 255, 255, 0.02);
    min-width: 0;
  }

  .metric-chart-title {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    font-size: 0.8rem;
    font-weight: 600;
    color: var(--text-secondary);
  }

  .metric-chart-title :global(svg) {
    color: var(--color-primary);
  }

  .metric-chart-canvas {
    position: relative;
    height: 180px;
  }

  .metrics-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 0.75rem;
    padding: 2.5rem 1.25rem;
    color: var(--text-secondary);
    text-align: center;
  }

  .protocol-selector {
    display: flex;
    gap: 0.25rem;
    flex-wrap: wrap;
  }

  .protocol-btn {
    padding: 0.35rem 0.75rem;
    border-radius: var(--radius-md);
    border: 1px solid var(--border);
    background: var(--bg-secondary);
    color: var(--text-secondary);
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
    transition: all 0.15s ease;
  }

  .protocol-btn:hover {
    border-color: var(--color-primary);
    color: var(--color-primary);
  }

  .protocol-btn.active {
    background: var(--color-primary);
    border-color: var(--color-primary);
    color: white;
  }

  .player-container {
    aspect-ratio: 16 / 9;
    background: #000;
    border-radius: 0 0 var(--radius-lg) var(--radius-lg);
    overflow: hidden;
  }

  .player-quality { padding: 0.75rem; }

  .player-inactive {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 1rem;
    padding: 3rem;
    color: var(--text-secondary);
    aspect-ratio: 16 / 9;
  }

  .player-inactive {
    background: rgba(0, 0, 0, 0.2);
    border-radius: 0 0 var(--radius-lg) var(--radius-lg);
  }

  .player-inactive .hint {
    font-size: 0.85rem;
    opacity: 0.7;
  }

  .player-loading {
    display: flex;
    align-items: center;
    justify-content: center;
    aspect-ratio: 16 / 9;
    background: #000;
    border-radius: 0 0 var(--radius-lg) var(--radius-lg);
  }

  .info-grid {
    display: grid;
    grid-template-columns: repeat(2, 1fr);
    gap: 1rem;
    padding: 1.25rem;
  }

  @media (max-width: 640px) {
    .info-grid {
      grid-template-columns: 1fr;
    }
  }

  .info-item {
    display: flex;
    align-items: flex-start;
    gap: 0.75rem;
    padding: 0.75rem;
    border-radius: var(--radius-md);
    border: 1px solid var(--border);
    background: rgba(255, 255, 255, 0.02);
  }

  .info-item :global(svg) {
    color: var(--color-primary);
    flex-shrink: 0;
    margin-top: 0.1rem;
  }

  .info-label {
    display: block;
    font-size: 0.75rem;
    color: var(--text-secondary);
    margin-bottom: 0.15rem;
  }

  .info-item strong {
    font-size: 0.9rem;
  }

  .info-item code {
    font-size: 0.8rem;
    color: var(--text-secondary);
    word-break: break-all;
  }

  .publisher-section,
  .subscribers-section,
  .history-section {
    padding: 1.25rem;
    border-top: 1px solid var(--border);
  }

  .publisher-section h3,
  .subscribers-section h3,
  .history-section h3 {
    margin: 0 0 0.75rem;
    font-size: 0.9rem;
    font-weight: 600;
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }

  .history-count {
    margin-left: auto;
    color: var(--text-secondary);
    font-size: 0.75rem;
    font-weight: 400;
  }

  .history-empty {
    padding: 1.25rem;
    color: var(--text-secondary);
    text-align: center;
    font-size: 0.85rem;
  }

  .history-table-wrap {
    overflow-x: auto;
  }

  .history-table {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.8rem;
    white-space: nowrap;
  }

  .history-table th,
  .history-table td {
    padding: 0.65rem 0.75rem;
    border-bottom: 1px solid var(--border);
    text-align: left;
  }

  .history-table th {
    color: var(--text-secondary);
    font-weight: 500;
  }

  .history-table tr:last-child td {
    border-bottom: 0;
  }

  .history-reason-detail {
    display: block;
    max-width: 24rem;
    overflow: hidden;
    color: var(--text-secondary);
    font-size: 0.72rem;
    text-overflow: ellipsis;
  }

  .shared-audio h3 span {
    margin-left: auto;
    color: var(--color-primary);
    font-size: 0.8rem;
  }

  .shared-audio dl {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 13rem), 1fr));
    gap: 0.75rem 1.5rem;
    margin: 0;
  }

  .shared-audio dl div {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .shared-audio dt {
    color: var(--text-secondary);
    font-size: 0.75rem;
  }

  .shared-audio dd {
    margin: 0;
    white-space: nowrap;
    font-size: 0.875rem;
    font-variant-numeric: tabular-nums;
    font-weight: 600;
  }

  .publisher-info {
    display: grid;
    gap: 0.5rem;
  }

  .subscribers-list {
    display: grid;
    gap: 0.5rem;
  }

  .subscriber-item {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    padding: 0.5rem 0.75rem;
    border-radius: var(--radius-md);
    border: 1px solid var(--border);
    background: rgba(255, 255, 255, 0.02);
    font-size: 0.85rem;
  }

  .sub-protocol {
    padding: 0.15rem 0.5rem;
    border-radius: var(--radius-sm);
    background: var(--bg-secondary);
    font-size: 0.7rem;
    font-weight: 600;
    text-transform: uppercase;
  }

  .sub-remote {
    color: var(--text-secondary);
    font-size: 0.8rem;
  }

  .urls-list {
    padding: 1rem;
    display: grid;
    gap: 0.5rem;
  }

  .empty-urls {
    padding: 2rem;
    text-align: center;
    color: var(--text-secondary);
  }

  .actions-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: 1rem;
    padding: 1.25rem;
  }

  .action-btn {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 0.5rem;
    padding: 1.25rem;
    border-radius: var(--radius-lg);
    border: 1px solid var(--border);
    background: var(--bg-secondary);
    color: var(--text-primary);
    cursor: pointer;
    transition: all 0.15s ease;
    text-align: center;
  }

  .action-btn:hover:not(:disabled) {
    border-color: var(--color-primary);
    transform: translateY(-2px);
  }

  .action-btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .action-btn span {
    font-weight: 600;
    font-size: 0.9rem;
  }

  .action-btn p {
    margin: 0;
    font-size: 0.75rem;
    color: var(--text-secondary);
  }

  .action-btn.warning:hover:not(:disabled) {
    border-color: var(--color-warning);
    background: rgba(234, 179, 8, 0.1);
  }

  .action-btn.warning :global(svg) {
    color: var(--color-warning);
  }

  .action-btn.danger:hover:not(:disabled) {
    border-color: var(--color-danger);
    background: rgba(239, 68, 68, 0.1);
  }

  .action-btn.danger :global(svg) {
    color: var(--color-danger);
  }

  /* Dialog styles */
  .dialog-overlay {
    position: fixed;
    inset: 0;
    background: rgba(0, 0, 0, 0.5);
    display: flex;
    align-items: center;
    justify-content: center;
    z-index: 1000;
    padding: 1rem;
  }

  .dialog {
    width: 100%;
    max-width: 480px;
    padding: 1.5rem;
  }

  .dialog h3 {
    margin: 0 0 0.5rem;
    font-size: 1.1rem;
    font-weight: 600;
  }

  .dialog > p {
    margin: 0 0 1.25rem;
    color: var(--text-secondary);
    font-size: 0.9rem;
  }

  .dialog-content {
    display: grid;
    gap: 1rem;
    margin-bottom: 1.5rem;
  }

  .form-label {
    display: grid;
    gap: 0.35rem;
    font-size: 0.85rem;
    font-weight: 500;
  }

  .form-input {
    padding: 0.6rem 0.75rem;
    border-radius: var(--radius-md);
    border: 1px solid var(--border);
    background: var(--bg-secondary);
    color: var(--text-primary);
    font-size: 0.9rem;
  }

  .form-input:focus {
    outline: none;
    border-color: var(--color-primary);
    box-shadow: 0 0 0 2px rgba(14, 165, 233, 0.2);
  }

  .dialog-actions {
    display: flex;
    justify-content: flex-end;
    gap: 0.75rem;
  }

  @keyframes spin {
    from { transform: rotate(0deg); }
    to { transform: rotate(360deg); }
  }

  /* Button styles */
  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.5rem;
    padding: 0.5rem 1rem;
    border-radius: var(--radius-md);
    font-size: 0.875rem;
    font-weight: 500;
    cursor: pointer;
    transition: all 0.15s ease;
    border: 1px solid transparent;
  }

  .btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .btn-primary {
    background: var(--color-primary);
    color: white;
  }

  .btn-primary:hover:not(:disabled) {
    background: var(--color-primary-hover);
  }

  .btn-secondary {
    background: var(--bg-secondary);
    border-color: var(--border);
    color: var(--text-primary);
  }

  .btn-secondary:hover:not(:disabled) {
    border-color: var(--color-primary);
  }

  .btn-ghost {
    background: transparent;
    color: var(--text-secondary);
  }

  .btn-ghost:hover:not(:disabled) {
    background: var(--bg-secondary);
    color: var(--text-primary);
  }

  .btn-sm {
    padding: 0.35rem 0.75rem;
    font-size: 0.8rem;
  }

  .spinner {
    width: 2rem;
    height: 2rem;
    border: 3px solid var(--border);
    border-top-color: var(--color-primary);
    border-radius: 50%;
    animation: spin 0.8s linear infinite;
  }
</style>
