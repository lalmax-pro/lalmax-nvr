<script lang="ts">
  import { onMount } from 'svelte';
  import {
    getAiStatus,
    subscribeAiEvents,
    subscribeMultimodalEvents,
    getMultimodalStatus,
    listAiDetections,
    listAiAnalyses,
    listCameras,
  } from '$lib/api';
  import type { AiStatusResponse, AiDetectionEvent, Camera, MultimodalStatus, MultimodalAnalysisEvent } from '$lib/api';
  import { loadGBChannelNames, cameraDisplayName, type ChannelNames } from '$lib/gb-channel-names';
  import {
    Brain, RefreshCw, ChevronDown, Cpu, Eye, Frame, ImageOff, Maximize2,
    MessageSquare, Clock, Camera as CameraIcon, X,
  } from 'lucide-svelte';

  const historyLimit = 100;
  const historyBatch = 10;

  // State
  let aiStatus = $state<AiStatusResponse | null>(null);
  let multimodalStatus = $state<MultimodalStatus | null>(null);
  let loading = $state(true);
  let cameras = $state<Camera[]>([]);
  let gbNames = $state<ChannelNames>(new Map());
  let events = $state.raw<AiDetectionEvent[]>([]);
  let multimodalEvents = $state<MultimodalAnalysisEvent[]>([]);
  let statusRequest = 0;
  let appliedStatusRequest = $state(0);
  let activeProvider = $derived(multimodalStatus?.active_provider || '');
  let multimodalAvailable = $derived(multimodalStatus?.providers?.[activeProvider] === true);
  let selectedCamera = $state('');
  let activeTab = $state<'detection' | 'analysis'>('detection');
  let detectionLabel = $state('');
  let analysisLabel = $state('');
  let historyRequest = 0;
  let historyLoading = $state(true);
  let historyUnavailable = $state(false);
  let visibleRecords = $state(historyBatch);
  let latestEvent = $derived(events[0]);
  let latestGroups = $derived(latestEvent ? categoryCounts(latestEvent) : []);
  let latestPeople = $derived(latestGroups.find(({ label }) => label === 'person')?.count || 0);
  let normalizedAnalysisLabel = $derived(normalizeLabel(analysisLabel));
  let analyses = $derived(multimodalEvents.filter((event) =>
    (!selectedCamera || event.camera_id === selectedCamera) &&
    (!normalizedAnalysisLabel ||
      event.labels?.some((label) => normalizeLabel(label).includes(normalizedAnalysisLabel)) ||
      event.trigger_detections?.some(({ label }) => normalizeLabel(label).includes(normalizedAnalysisLabel))),
  ));
  let detailDialog: HTMLDialogElement;
  let detailEvent = $state.raw<AiDetectionEvent | null>(null);

  async function loadAiStatus() {
    const request = ++statusRequest;
    loading = true;
    const [detection, multimodal] = await Promise.allSettled([getAiStatus(), getMultimodalStatus()]);
    if (request !== statusRequest) return;

    aiStatus = detection.status === 'fulfilled' ? detection.value : null;
    multimodalStatus = multimodal.status === 'fulfilled' ? multimodal.value : null;
    // Saving AI settings can replace the server-side manager while its old stream remains open.
    appliedStatusRequest = request;
    loading = false;
  }

  // Load cameras
  async function loadCameras() {
    try {
      const [list, names] = await Promise.all([listCameras(), loadGBChannelNames().catch(() => new Map<string, string>())]);
      cameras = list || [];
      gbNames = names;
    } catch (e) {
      console.warn('Failed to load cameras:', e);
    }
  }

  async function loadDetectionHistory() {
    const request = ++historyRequest;
    historyLoading = true;
    historyUnavailable = false;
    try {
      const history = await listAiDetections({ limit: historyLimit, camera_id: selectedCamera || undefined, label: detectionLabel || undefined });
      if (request === historyRequest) updateRecentDetections([...events, ...(history.detections || [])]);
    } catch (e) {
      if (request !== historyRequest) return;
      historyUnavailable = true;
      console.warn('Failed to load detection history:', e);
    } finally {
      if (request === historyRequest) historyLoading = false;
    }
  }

  async function loadAnalysisHistory() {
    try {
      const analysisHistory = await listAiAnalyses({ limit: 50 });
      multimodalEvents = analysisHistory.analyses || [];
    } catch (e) {
      console.warn('Failed to load analysis history:', e);
    }
  }

  function refresh() {
    void loadAiStatus();
    void loadCameras();
    void loadDetectionHistory();
    void loadAnalysisHistory();
  }

  function applyDetectionFilter() {
    events = events.filter(matchesDetection);
    visibleRecords = historyBatch;
    void loadDetectionHistory();
  }

  $effect(() => {
    if (!appliedStatusRequest || !aiStatus?.available) return;
    return subscribeAiEvents(
      (event) => {
        if (matchesDetection(event)) updateRecentDetections([event, ...events]);
      },
      (error) => {
        console.warn('AI SSE error:', error);
      }
    );
  });

  $effect(() => {
    if (!appliedStatusRequest || !multimodalAvailable) return;
    return subscribeMultimodalEvents(
      (event) => {
        multimodalEvents = [event, ...multimodalEvents.slice(0, 49)];
      },
      (error) => {
        console.warn('Multimodal SSE error:', error);
      }
    );
  });

  // Format confidence as percentage
  function formatConfidence(confidence: number): string {
    return `${Math.round(confidence * 100)}%`;
  }

  // Get backend label
  function getBackendLabel(backend: string): string {
    switch (backend) {
      case 'browser': return '浏览器 ONNX 推理';
      case 'webhook': return 'Webhook 推送';
      case 'disabled': return '已禁用';
      default: return '未知';
    }
  }

  function normalizeLabel(label: string): string {
    return label.trim().toLowerCase();
  }

  function categoryCounts(event: AiDetectionEvent): Array<{ label: string; count: number }> {
    const counts = new Map<string, number>();
    for (const detection of event.detections || []) {
      const label = normalizeLabel(detection.label) || '未知类别';
      counts.set(label, (counts.get(label) || 0) + 1);
    }
    return [...counts].map(([label, count]) => ({ label, count }))
      .sort((left, right) => right.count - left.count || left.label.localeCompare(right.label));
  }

  function matchesDetection(event: AiDetectionEvent): boolean {
    if (selectedCamera && event.camera_id !== selectedCamera) return false;
    return !detectionLabel || (event.detections || []).some(({ label }) => normalizeLabel(label).includes(detectionLabel));
  }

  function captureTime(timestamp?: number): number {
    if (!timestamp || !Number.isFinite(timestamp) || timestamp < 0) return 0;
    const milliseconds = timestamp < 1_000_000_000_000 ? timestamp * 1000 : timestamp;
    return Number.isNaN(new Date(milliseconds).getTime()) ? 0 : milliseconds;
  }

  function formatTime(timestamp?: number): string {
    const milliseconds = captureTime(timestamp);
    return milliseconds ? new Date(milliseconds).toLocaleString() : '时间未知';
  }

  function frameKey(event: AiDetectionEvent): string {
    return JSON.stringify([event.camera_id, captureTime(event.timestamp), event.pts]);
  }

  function updateRecentDetections(frames: AiDetectionEvent[]) {
    const unique = new Map<string, AiDetectionEvent>();
    for (const frame of frames) {
      if (!matchesDetection(frame)) continue;
      const key = frameKey(frame);
      const existing = unique.get(key);
      if (!existing || (!existing.image_url && frame.image_url)) unique.set(key, frame);
    }
    events = [...unique.values()]
      .sort((left, right) => captureTime(right.timestamp) - captureTime(left.timestamp))
      .slice(0, historyLimit);
  }

  function cameraName(id: string): string {
    const camera = cameras.find((item) => item.id === id);
    return camera ? cameraDisplayName(gbNames, camera) : gbNames.get(id) || id;
  }

  function showDetails(event: AiDetectionEvent) {
    detailEvent = event;
    detailDialog.showModal();
  }

  function analysisVerdict(level: MultimodalAnalysisEvent['risk_level']) {
    switch (level) {
      case 'normal': return { label: '正常', tone: 'bg-green-100 text-green-800 dark:bg-green-900 dark:text-green-200' };
      case 'caution': return { label: '注意', tone: 'bg-yellow-100 text-yellow-800 dark:bg-yellow-900 dark:text-yellow-200' };
      case 'warning': return { label: '警告', tone: 'bg-amber-100 text-amber-900 dark:bg-amber-900 dark:text-amber-100' };
      case 'danger': return { label: '危险', tone: 'bg-red-100 text-red-800 dark:bg-red-900 dark:text-red-200' };
      default: return { label: '未判定', tone: 'th-bg-tertiary th-text-secondary' };
    }
  }

  onMount(() => {
    refresh();
    return () => {
      statusRequest++;
      historyRequest++;
    };
  });
</script>

{#snippet detectionTime(timestamp: number | undefined, className = '')}
  {@const milliseconds = captureTime(timestamp)}
  {#if milliseconds}
    <time datetime={new Date(milliseconds).toISOString()} class={className}>{new Date(milliseconds).toLocaleString()}</time>
  {:else}
    <span class={className}>时间未知</span>
  {/if}
{/snippet}

<main class="max-w-[1440px] mx-auto px-4 sm:px-6 lg:px-8 py-5 sm:py-7">
  <header class="mb-5 flex flex-wrap items-center justify-between gap-3">
    <h1 class="flex items-center gap-2 text-2xl font-bold th-text-primary">
      <Brain size={24} aria-hidden="true" />
      AI 智能分析
    </h1>
    <div class="flex flex-wrap items-center gap-2">
      {#if aiStatus}
        <span class="badge badge-neutral">{getBackendLabel(aiStatus.backend)}</span>
        {#if aiStatus.available}
          <span class="availability"><span aria-hidden="true"></span>可用</span>
        {:else}
          <span class="badge badge-neutral">不可用</span>
        {/if}
      {:else if !loading}
        <span class="text-sm th-text-secondary">无法获取 AI 服务状态</span>
      {/if}
      <button type="button" class="btn btn-ghost btn-sm" aria-label="刷新 AI 状态" disabled={loading} onclick={refresh}>
        <RefreshCw size={16} class={loading ? 'animate-spin' : ''} aria-hidden="true" />
      </button>
    </div>
  </header>

  {#if aiStatus?.reason}
    <p class="mb-4 rounded-lg border th-border th-bg-elevated px-4 py-2 text-sm th-text-secondary">{aiStatus.reason}</p>
  {/if}

  <div class="mb-5 flex flex-wrap items-end justify-between gap-3">
    <div class="flex flex-wrap gap-2" role="group" aria-label="分析类型">
      <button
        type="button"
        class="btn btn-sm {activeTab === 'detection' ? 'btn-primary' : 'btn-ghost'}"
        aria-pressed={activeTab === 'detection'}
        onclick={() => activeTab = 'detection'}
      >
        <Eye size={16} aria-hidden="true" />
        实时检测
      </button>
      <button
        type="button"
        class="btn btn-sm {activeTab === 'analysis' ? 'btn-primary' : 'btn-ghost'}"
        aria-pressed={activeTab === 'analysis'}
        onclick={() => activeTab = 'analysis'}
      >
        <MessageSquare size={16} aria-hidden="true" />
        大模型分析
      </button>
    </div>

    <div class="flex w-full min-w-0 gap-2 sm:w-auto">
      <select
        class="input min-w-0 flex-1 sm:w-52 sm:flex-none"
        aria-label="筛选摄像头"
        value={selectedCamera}
        onchange={(event) => {
          selectedCamera = event.currentTarget.value;
          applyDetectionFilter();
        }}
      >
        <option value="">所有摄像头</option>
        {#each cameras as camera (camera.id)}
          <option value={camera.id}>{cameraDisplayName(gbNames, camera)}</option>
        {/each}
      </select>
      {#if activeTab === 'detection'}
        <input
          type="search"
          class="input min-w-0 flex-1 sm:w-36"
          aria-label="按类别检索"
          placeholder="按类别检索"
          value={detectionLabel}
          onchange={(event) => {
            detectionLabel = normalizeLabel(event.currentTarget.value);
            applyDetectionFilter();
          }}
        />
      {/if}
    </div>
  </div>

  {#if activeTab === 'detection'}
    {#if historyUnavailable}
      <p role="alert" class="mb-4 text-sm th-text-secondary">无法加载检测历史。<button type="button" class="btn btn-ghost btn-sm" onclick={loadDetectionHistory}>重试</button></p>
    {/if}

    <section aria-labelledby="ai-latest-heading" class="mb-5">
      <h2 id="ai-latest-heading" class="mb-3 text-lg font-semibold th-text-primary">最新检测</h2>
      {#if latestEvent}
        {@const current = latestEvent}
        <div class="latest-layout">
          <div class="min-w-0 overflow-hidden rounded-xl border th-border th-bg-elevated">
            <div class="flex min-h-12 flex-wrap items-center justify-between gap-x-4 gap-y-1 px-4 py-2">
              <p class="inline-flex min-w-0 items-center gap-2 text-sm font-semibold th-text-primary">
                <CameraIcon size={16} class="shrink-0 th-text-secondary" aria-hidden="true" />
                <span class="break-all">{cameraName(current.camera_id)}</span>
              </p>
              {@render detectionTime(current.timestamp, 'text-sm tabular-nums th-text-secondary')}
            </div>
            {#if current.image_url}
              <button type="button" class="latest-image" aria-label="查看检测图片" onclick={() => showDetails(current)}>
                <img src={current.image_url} alt="最新检测画面" />
                <span class="latest-image-action">
                  <Maximize2 size={14} aria-hidden="true" /> 查看检测图片
                </span>
              </button>
            {:else}
              <div class="latest-empty">
                <ImageOff size={26} aria-hidden="true" />
                <p>该检测未附带画面</p>
                <button type="button" class="btn btn-secondary btn-sm" onclick={() => showDetails(current)}>查看检测详情</button>
              </div>
            {/if}
          </div>

          <section aria-labelledby="ai-frame-summary" class="min-w-0 rounded-xl border th-border th-bg-elevated p-4 sm:p-5">
            <h3 id="ai-frame-summary" class="mb-4 flex items-center gap-2 text-base font-semibold th-text-primary">
              <Frame size={17} class="th-text-secondary" aria-hidden="true" />
              帧内统计
            </h3>
            <dl class="frame-metrics">
              <div class="frame-metric frame-metric-primary">
                <dt class="text-sm th-text-secondary">帧内人数</dt>
                <dd class="mt-1 text-3xl font-semibold tabular-nums th-text-primary">{latestPeople}</dd>
              </div>
              <div class="frame-metric">
                <dt class="text-sm th-text-secondary">目标总数</dt>
                <dd class="mt-1 text-3xl font-semibold tabular-nums th-text-primary">{current.detections?.length || 0}</dd>
              </div>
            </dl>

            {#if latestGroups.length}
              <h4 class="mb-2 mt-5 text-sm font-semibold th-text-primary">按类别</h4>
              <ul class="category-list">
                {#each latestGroups as { label, count } (label)}
                  <li>
                    <span class="min-w-0 break-words">{label}</span>
                    <span class="font-semibold tabular-nums">{count}</span>
                  </li>
                {/each}
              </ul>
            {/if}
          </section>
        </div>
      {:else}
        <div class="rounded-xl border th-border th-bg-elevated px-4 py-12 text-center th-text-secondary">
          <p role="status">{historyLoading ? '正在加载检测记录' : '暂无检测记录'}</p>
        </div>
      {/if}
    </section>

    {#if events.length > 1}
      <section aria-labelledby="ai-history-heading" class="mb-5 overflow-hidden rounded-xl border th-border th-bg-elevated">
        <div class="flex flex-wrap items-center justify-between gap-2 border-b th-border px-4 py-3">
          <h2 id="ai-history-heading" class="text-lg font-semibold th-text-primary">最近检测记录</h2>
          <span class="text-sm tabular-nums th-text-secondary">已显示 {Math.min(visibleRecords, events.length - 1)} / {events.length - 1} 条</span>
        </div>
        <ul class="history-list" aria-label="历史检测帧">
          {#each events.slice(1, visibleRecords + 1) as event (frameKey(event))}
            <li>
              <button type="button" class="history-row" aria-label="查看检测详情" onclick={() => showDetails(event)}>
                <span class="history-thumb">
                  {#if event.image_url}
                    <img src={event.image_url} alt="" loading="lazy" decoding="async" />
                  {:else}
                    <ImageOff size={17} aria-hidden="true" />
                  {/if}
                </span>
                <span class="min-w-0">
                  <span class="block break-all text-sm font-semibold th-text-primary">{cameraName(event.camera_id)}</span>
                  {@render detectionTime(event.timestamp, 'text-xs tabular-nums th-text-secondary')}
                </span>
                <span class="history-counts">
                  {#each categoryCounts(event) as { label, count } (label)}
                    <span class="category-chip">{label} × {count}</span>
                  {:else}
                    <span class="text-xs th-text-secondary">无目标</span>
                  {/each}
                </span>
                <span class="history-action th-text-secondary">详情</span>
              </button>
            </li>
          {/each}
        </ul>
        {#if visibleRecords < events.length - 1}
          <div class="border-t th-border p-3 text-center">
            <button type="button" class="btn btn-secondary btn-sm" onclick={() => visibleRecords += historyBatch}>显示更多记录</button>
          </div>
        {/if}
      </section>
    {/if}
  {/if}

  <!-- Multimodal Analysis Results -->
  {#if activeTab === 'analysis'}
    <div class="card border th-border p-6">
      <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
        <h2 class="text-lg font-semibold th-text-primary flex items-center gap-2">
          <MessageSquare size={20} /> 大模型分析结果
        </h2>

        <input type="search" class="input w-40" aria-label="按分析标签检索" placeholder="按类别检索" bind:value={analysisLabel} />
      </div>

      {#if analyses.length === 0}
        <div class="text-center py-12 th-text-secondary">
          <Brain size={48} class="mx-auto mb-4 opacity-50" />
          <p class="text-lg">暂无分析结果</p>
          <p class="text-sm mt-2">大模型分析结果将显示在这里</p>
          <p class="text-sm mt-1">请确保已配置大模型 API 并启用分析功能</p>
        </div>
      {:else}
        <div class="space-y-4 max-h-[600px] overflow-y-auto">
          {#each analyses as event}
            {@const evidence = Array.isArray(event.evidence) ? event.evidence.filter((item) => typeof item === 'string' && item.trim()) : []}
            {@const verdict = analysisVerdict(evidence.length ? event.risk_level : undefined)}
            <article aria-label="分析记录" class="border rounded-lg th-border overflow-hidden">
              <!-- Header -->
              <div class="p-4 bg-gray-50 dark:bg-gray-800 border-b th-border">
                <div class="flex items-center justify-between">
                  <div class="flex items-center gap-3">
                    <CameraIcon size={18} class="th-text-secondary" />
                    <div>
                      <div class="font-medium th-text-primary">
                        {cameraName(event.camera_id)}
                      </div>
                      <div class="text-sm th-text-secondary">
                        <Clock size={12} class="inline mr-1" />
                        {formatTime(event.timestamp)}
                      </div>
                    </div>
                  </div>

                  <span class="px-3 py-1 text-sm font-medium rounded-full {verdict.tone}">
                    {verdict.label}
                  </span>
                </div>
              </div>

              <!-- Analysis Content -->
              <div class="p-4">
                {#if event.image_url}
                  <img src={event.image_url} alt="分析取样画面" class="mb-4 max-h-72 w-full object-contain rounded border th-border bg-black" />
                {/if}
                <!-- Labels -->
                {#if event.labels && event.labels.length > 0}
                  <div class="flex flex-wrap gap-2 mb-3">
                    {#each event.labels as label}
                      <span class="px-2 py-1 text-xs rounded-full bg-gray-100 dark:bg-gray-700 th-text-secondary">
                        {label}
                      </span>
                    {/each}
                  </div>
                {/if}

                <!-- Analysis Text -->
                <div class="prose dark:prose-invert max-w-none">
                  <p class="th-text-primary whitespace-pre-wrap">{event.analysis}</p>
                </div>

                {#if evidence.length}
                  <section aria-label="判断依据" class="mt-3 rounded-lg border th-border th-bg-secondary px-4 py-3">
                    <h3 class="text-sm font-semibold th-text-primary">判断依据</h3>
                    <ul class="mt-1 list-disc space-y-1 pl-5 text-sm th-text-secondary">
                      {#each evidence as item}
                        <li class="break-words">{item}</li>
                      {/each}
                    </ul>
                  </section>
                {/if}

                {#if event.trigger_detections && event.trigger_detections.length > 0}
                  <div class="mt-3 flex flex-wrap gap-2">
                    {#each event.trigger_detections as det}
                      <span class="px-2 py-1 text-xs rounded-full bg-blue-100 text-blue-800 dark:bg-blue-900 dark:text-blue-200">
                        {det.label} ({formatConfidence(det.confidence)}){#if det.track_id != null}{' #' + det.track_id}{/if}
                      </span>
                    {/each}
                  </div>
                {/if}

                <!-- Metadata -->
                {#if event.metadata?.provider || event.metadata?.model || event.metadata?.latency}
                  <div class="mt-3 pt-3 border-t th-border">
                    <div class="flex flex-wrap gap-4 text-xs th-text-tertiary">
                      {#if event.metadata?.provider}
                        <span>提供商: {event.metadata.provider}</span>
                      {/if}
                      {#if event.metadata?.model}
                        <span>模型: {event.metadata.model}</span>
                      {/if}
                      {#if event.metadata?.latency}
                        <span>耗时: {event.metadata.latency}</span>
                      {/if}
                    </div>
                  </div>
                {/if}
              </div>
            </article>
          {/each}
        </div>
      {/if}
    </div>
  {/if}

  <details class="service-details rounded-xl border th-border th-bg-elevated">
    <summary class="flex cursor-pointer items-center justify-between gap-3 px-4 py-3 text-sm font-medium th-text-primary">
      <span class="flex items-center gap-2"><Cpu size={16} class="th-text-secondary" aria-hidden="true" /> 服务与摄像头</span>
      <ChevronDown size={16} class="details-chevron th-text-secondary" aria-hidden="true" />
    </summary>
    <div class="space-y-4 border-t th-border px-4 py-4">
      <div class="text-sm th-text-secondary">
        <p>多模态分析 <strong class="th-text-primary">{multimodalAvailable ? activeProvider : '不可用'}</strong></p>
      </div>
      <div>
        <h2 class="mb-2 text-sm font-semibold th-text-primary">摄像头 AI 检测</h2>
        {#if cameras.length}
          <ul class="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
            {#each cameras as camera (camera.id)}
              <li class="flex min-w-0 items-center justify-between gap-2 rounded-lg border th-border px-3 py-2">
                <span class="min-w-0">
                  <span class="block break-all text-sm font-medium th-text-primary">{cameraDisplayName(gbNames, camera)}</span>
                  <span class="block break-all text-xs th-text-secondary">{camera.id}</span>
                </span>
                <span class="shrink-0 text-xs th-text-secondary">{camera.enabled ? '已启用' : '已停用'}</span>
              </li>
            {/each}
          </ul>
        {:else}
          <p class="text-sm th-text-secondary">暂无摄像头</p>
        {/if}
      </div>
    </div>
  </details>
</main>

<dialog
  bind:this={detailDialog}
  class="detection-dialog rounded-xl border th-border th-bg-elevated th-text-primary"
  aria-labelledby="detection-dialog-heading"
  onclose={() => { if (!detailDialog.open) detailEvent = null; }}
>
  <div class="flex items-start justify-between gap-3 px-4 py-4 sm:px-5">
    <div class="min-w-0">
      <h2 id="detection-dialog-heading" class="text-lg font-semibold">检测详情</h2>
      {#if detailEvent}
        <p class="mt-1 break-words text-sm th-text-secondary">
          {cameraName(detailEvent.camera_id)} · {@render detectionTime(detailEvent.timestamp)}
        </p>
      {/if}
    </div>
    <button type="button" class="btn btn-ghost btn-sm" aria-label="关闭检测详情" onclick={() => detailDialog.close()}>
      <X size={18} aria-hidden="true" />
    </button>
  </div>
  {#if detailEvent}
    {#if detailEvent.image_url}
      <img class="detail-image border-t th-border" src={detailEvent.image_url} alt="检测画面" />
    {:else}
      <p class="border-y th-border px-4 py-3 text-sm th-text-secondary">该检测未附带画面</p>
    {/if}
    {#if detailEvent.detections?.length}
      <table class="w-full text-left text-sm">
        <thead class="th-bg-secondary th-text-secondary">
          <tr>
            <th scope="col" class="px-4 py-2 font-medium">类别</th>
            <th scope="col" class="px-4 py-2 font-medium">置信度</th>
            <th scope="col" class="px-4 py-2 font-medium">跟踪 ID</th>
          </tr>
        </thead>
        <tbody>
          {#each detailEvent.detections as detection}
            <tr class="border-t th-border tabular-nums">
              <td class="break-words px-4 py-2">{detection.label || '未知类别'}</td>
              <td class="px-4 py-2">{formatConfidence(detection.confidence)}</td>
              <td class="px-4 py-2">{detection.track_id != null ? '#' + detection.track_id : '—'}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {:else}
      <p class="px-4 py-3 text-sm th-text-secondary">该检测帧没有目标。</p>
    {/if}
  {/if}
</dialog>

<style>
  .availability {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    color: var(--text-secondary);
    font-size: 0.8125rem;
  }

  .availability > span {
    width: 0.4rem;
    height: 0.4rem;
    border-radius: 50%;
    background: var(--color-success);
  }

  .latest-layout {
    display: grid;
    gap: 0.875rem;
  }

  @media (min-width: 1024px) {
    .latest-layout {
      grid-template-columns: minmax(0, 1fr) minmax(15rem, 24%);
    }
  }

  .latest-image,
  .latest-empty {
    width: 100%;
    aspect-ratio: 16 / 9;
    background: var(--bg-tertiary);
  }

  .latest-image {
    position: relative;
    display: block;
    border-top: 1px solid var(--border);
  }

  .latest-image:focus-visible {
    outline: 2px solid var(--color-primary);
    outline-offset: -3px;
  }

  .latest-image > img,
  .history-thumb > img {
    width: 100%;
    height: 100%;
    object-fit: contain;
  }

  .latest-image-action {
    position: absolute;
    right: 0.75rem;
    bottom: 0.75rem;
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.375rem 0.625rem;
    border: 1px solid rgb(255 255 255 / 20%);
    border-radius: 0.5rem;
    background: rgb(0 0 0 / 70%);
    color: white;
    font-size: 0.75rem;
  }

  .latest-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 0.75rem;
    padding: 1rem;
    color: var(--text-secondary);
  }

  .frame-metric {
    min-width: 0;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: 0.625rem;
    background: var(--bg-secondary);
  }

  .frame-metrics {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.5rem;
  }

  .frame-metric-primary {
    border-color: color-mix(in srgb, var(--color-primary) 35%, var(--border));
    background: color-mix(in srgb, var(--color-primary) 10%, var(--bg-secondary));
  }

  .category-list > li {
    display: flex;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.5rem 0;
    border-top: 1px solid var(--border);
    color: var(--text-secondary);
    font-size: 0.875rem;
  }

  .history-list > li + li {
    border-top: 1px solid var(--border);
  }

  .history-row {
    display: grid;
    grid-template-columns: 4.75rem minmax(7rem, 1.35fr) minmax(0, 2fr) auto;
    align-items: center;
    width: 100%;
    gap: 0.875rem;
    padding: 0.625rem 1rem;
    text-align: left;
  }

  .history-row:hover {
    background: var(--bg-hover);
  }

  .history-row:focus-visible {
    outline: 2px solid var(--color-primary);
    outline-offset: -2px;
  }

  .history-thumb {
    display: grid;
    place-items: center;
    aspect-ratio: 16 / 9;
    overflow: hidden;
    border: 1px solid var(--border);
    border-radius: 0.375rem;
    background: var(--bg-tertiary);
    color: var(--text-secondary);
  }

  .history-counts {
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem;
    min-width: 0;
  }

  .category-chip {
    padding: 0.125rem 0.45rem;
    border: 1px solid var(--border);
    border-radius: 0.375rem;
    color: var(--text-secondary);
    overflow-wrap: anywhere;
    font-size: 0.75rem;
  }

  .history-action {
    font-size: 0.8125rem;
  }

  @media (max-width: 639px) {
    .history-row {
      grid-template-columns: 3.75rem minmax(0, 1fr) auto;
      gap: 0.25rem 0.625rem;
    }

    .history-thumb,
    .history-action {
      grid-row: 1 / span 2;
    }

    .history-counts {
      grid-column: 2;
      grid-row: 2;
    }
  }

  .service-details > summary::-webkit-details-marker {
    display: none;
  }

  .service-details[open] > summary :global(.details-chevron) {
    transform: rotate(180deg);
  }

  .detection-dialog {
    width: min(58rem, calc(100% - 2rem));
    max-height: calc(100dvh - 2rem);
    margin: auto;
    padding: 0;
    overflow: auto;
  }

  .detection-dialog::backdrop {
    background: rgb(0 0 0 / 65%);
  }

  .detail-image {
    display: block;
    width: 100%;
    max-height: 52dvh;
    background: var(--bg-tertiary);
    object-fit: contain;
  }
</style>
