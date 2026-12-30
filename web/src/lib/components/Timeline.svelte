<script lang="ts">
  import type { Recording, NvrEvent, TimelineEntry } from '$lib/api';
  import { formatDuration, formatFileSize } from '$lib/format';
  import { t } from '$lib/i18n';
  import { dayStartFromISO, localHourLabel, wallMsToHour } from '$lib/playback';

  type TimelineItem = Recording | TimelineEntry;

  interface Props {
    recordings: TimelineItem[];
    windowStart?: string;
    windowEnd?: string;
    selectedRecording?: TimelineItem;
    selectedHour?: number;
    playheadHour?: number;
    events?: NvrEvent[];
    onSelect: (recording: TimelineItem) => void;
    onHourSelect?: (hour: number) => void;
    onSeek?: (recording: TimelineItem, offsetSec: number) => void;
    onEventSelect?: (event: NvrEvent) => void;
    markInHour?: number;
    markOutHour?: number;
    onMark?: (hour: number, kind: 'in' | 'out') => void;
  }

  let {
    recordings,
    windowStart,
    windowEnd,
    selectedRecording,
    selectedHour = -1,
    playheadHour = -1,
    events = [],
    onSelect,
    onHourSelect,
    onSeek,
    onEventSelect,
    markInHour = -1,
    markOutHour = -1,
    onMark,
  }: Props = $props();

  const origin = $derived(windowStart ? Date.parse(windowStart) :
    recordings.length ? dayStartFromISO(recordings[0].started_at).getTime() : 0);
  const nextMidnight = $derived.by(() => {
    const d = new Date(origin);
    return d.setDate(d.getDate() + 1);
  });
  const limit = $derived(windowEnd ? Date.parse(windowEnd) : nextMidnight);
  const hourMs = 3600000;
  // API windows usually end at 23:59:59.999 (inclusive).
  const dayHours = $derived((limit - origin + ((limit + 1) % 1000 === 0 ? 1 : 0)) / hourMs);
  
  // Zoom state: startHour and endHour define visible range
  let viewStart = $state(0);
  let viewEnd = $state(1);
  let zoomLevel = $state(1); // 1 = full day, 2 = 12h, 4 = 6h, etc.
  
  // Update view when selectedHour changes
  $effect(() => {
    if (selectedHour >= 0 && selectedHour < dayHours) {
      viewStart = selectedHour;
      viewEnd = Math.min(dayHours, selectedHour + 1);
      zoomLevel = dayHours;
    } else {
      viewStart = 0;
      viewEnd = dayHours;
      zoomLevel = 1;
    }
  });

  let rulerWidth = $state(0);

  function measureRuler(node: HTMLElement) {
    const measure = () => { rulerWidth = node.clientWidth; };
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(node);
    return { destroy: () => observer.disconnect() };
  }

  function getHourLabels(): string[] {
    const labels: string[] = [];
    const range = viewEnd - viewStart;
    let step: number;
    
    if (range <= 1) step = 5 / 60; // 5 min intervals
    else if (range <= 2) step = 10 / 60; // 10 min intervals  
    else if (range <= 6) step = 0.5; // 30 min intervals
    else if (range <= 12) step = 1; // 1 hour intervals
    else step = 2; // 2 hour intervals
    
    // Keep both endpoints, reducing tick density before labels can widen the page.
    let intervals = Math.max(1, Math.ceil(range / step));
    while (rulerWidth && intervals > 1 && (intervals + 1) * 48 > rulerWidth) {
      intervals = Math.floor(intervals / 2);
    }
    for (let i = 0; i <= intervals; i++) {
      labels.push(localHourLabel(origin, viewStart + range * i / intervals));
    }
    return labels;
  }

  function visibleRange(rec: TimelineItem) {
    const start = Math.max(Date.parse(rec.started_at), origin + viewStart * hourMs);
    const end = Math.min(Date.parse(rec.ended_at), limit, origin + viewEnd * hourMs);
    return { start, end };
  }

  function getBlockStyle(recording: TimelineItem): string {
    const { start, end } = visibleRange(recording);
    const range = (viewEnd - viewStart) * hourMs;
    const left = (start - origin - viewStart * hourMs) / range * 100;
    const width = (end - start) / range * 100;
    return `left: ${left}%; width: ${Math.min(100-left, Math.max(width, 0.5))}%;`;
  }

  function getBlockColor(recording: TimelineItem): string {
    if ('source' in recording && (recording as { source?: string }).source === 'gb') {
      return 'bg-teal-500 hover:bg-teal-400';
    }
    if ('source' in recording && (recording as { source?: string }).source === 'onvif') {
      return 'bg-orange-500 hover:bg-orange-400';
    }
    if ('gap_reason' in recording && recording.gap_reason) {
      return 'bg-amber-700 hover:bg-amber-600';
    }
    switch (recording.format) {
      case 'h264':
      case 'h265':
        return 'bg-blue-500 hover:bg-blue-400';
      case 'mjpeg':
        return 'bg-green-500 hover:bg-green-400';
      case 'timelapse':
        return 'bg-purple-500 hover:bg-purple-400';
      default:
        return 'bg-gray-500 hover:bg-gray-400';
    }
  }

  function formatTime(dateStr: string): string {
    const d = new Date(dateStr);
    return d.toLocaleTimeString('en-US', { hour: '2-digit', minute: '2-digit', hour12: false });
  }

  let hoveredRecording = $state<TimelineItem | null>(null);
  let tooltipX = $state(0);
  let tooltipY = $state(0);

  function handleMouseMove(e: MouseEvent, recording: TimelineItem) {
    hoveredRecording = recording;
    tooltipX = e.clientX;
    tooltipY = e.clientY - 60;
  }

  function handleMouseLeave() {
    hoveredRecording = null;
  }

  let timelineEl: HTMLDivElement | undefined = $state();
  let isDragging = $state(false);
  let dragStartX = $state(0);
  let dragMoved = $state(false);

  function handleWheel(e: WheelEvent) {
    e.preventDefault();
    
    if (e.ctrlKey || e.metaKey) {
      // Ctrl+wheel = zoom
      const rect = timelineEl?.getBoundingClientRect();
      if (!rect) return;
      
      // Mouse position as percentage of timeline width
      const mouseXPercent = (e.clientX - rect.left) / rect.width;
      const mouseHour = viewStart + mouseXPercent * (viewEnd - viewStart);
      
      // Zoom factor
      const zoomFactor = e.deltaY > 0 ? 0.8 : 1.25;
      const newRange = Math.max(0.5, Math.min(dayHours, (viewEnd - viewStart) * zoomFactor));
      
      // Keep mouse position stable
      viewStart = Math.max(0, Math.min(dayHours - newRange, mouseHour - mouseXPercent * newRange));
      viewEnd = viewStart + newRange;
      zoomLevel = dayHours / newRange;
      
      // Notify parent of hour selection change
      if (onHourSelect && newRange <= 1.5) {
        onHourSelect(Math.floor(viewStart));
      } else if (onHourSelect && newRange >= dayHours) {
        onHourSelect(-1);
      }
    } else {
      // Plain wheel = horizontal scroll (pan)
      const range = viewEnd - viewStart;
      const panAmount = (e.deltaY > 0 ? 1 : -1) * range * 0.1;
      
      const newStart = Math.max(0, Math.min(dayHours - range, viewStart + panAmount));
      viewStart = newStart;
      viewEnd = newStart + range;
    }
  }

  // Dragging the timeline scrubs playback. Shift+drag pans the zoomed view.
  let dragStartClientX = 0;
  let panWithShift = false;
  function handleMouseDown(e: MouseEvent) {
    if (e.button !== 0 || !timelineEl) return;
    isDragging = true;
    dragMoved = false;
    dragStartX = e.clientX;
    dragStartClientX = e.clientX;
    panWithShift = e.shiftKey;
  }

  function handleMouseMoveGlobal(e: MouseEvent) {
    if (!isDragging || !timelineEl) return;
    if (Math.abs(e.clientX - dragStartClientX) > 4) dragMoved = true;
    if (!panWithShift) return;
    const rect = timelineEl.getBoundingClientRect();
    if (rect.width <= 0) return;
    const range = viewEnd - viewStart;
    const newStart = Math.max(0, Math.min(dayHours - range,
      viewStart - (e.clientX - dragStartX) * range / rect.width));
    viewStart = newStart;
    viewEnd = newStart + range;
    dragStartX = e.clientX;
  }

  function handleMouseUp(e: MouseEvent) {
    if (!isDragging) return;
    const seekAfterDrag = dragMoved && !panWithShift;
    isDragging = false;
    // A drag doesn't emit a click consistently (especially across children).
    // Seek once when released; don't accidentally treat shift-pan as a seek.
    if (seekAfterDrag) snapSeekAtHour(hourFromClientX(e.clientX));
    // A completed drag must not suppress the next legitimate click.
    window.setTimeout(() => { dragMoved = false; }, 0);
  }

  function hourFromClientX(clientX: number): number {
    const rect = timelineEl?.getBoundingClientRect();
    if (!rect || rect.width <= 0) return viewStart;
    const pct = Math.min(1, Math.max(0, (clientX - rect.left) / rect.width));
    return viewStart + pct * (viewEnd - viewStart);
  }

  function snapSeekAtHour(hour: number) {
    if (!onSeek || recordings.length === 0) return;
    const target = origin + hour * hourMs;
    let best: TimelineItem | undefined;
    let distance = Infinity;
    let offsetSec = 0;
    for (const rec of recordings) {
      const start = Math.max(origin, Date.parse(rec.started_at));
      const end = Math.min(limit, Date.parse(rec.ended_at));
      if (end <= start) continue;
      const at = Math.min(end - 1, Math.max(start, target));
      const diff = Math.abs(target - at);
      if (diff < distance) {
        best = rec;
        distance = diff;
        offsetSec = (at - Date.parse(rec.started_at)) / 1000;
      }
    }
    if (best) onSeek(best, offsetSec);
  }

  function handleTimelineClick(e: MouseEvent) {
    if (dragMoved) return;
    const hour = hourFromClientX(e.clientX);
    if (e.altKey && onMark) {
      e.preventDefault();
      onMark(hour, e.shiftKey ? 'out' : 'in');
      return;
    }
    if ((e.target as HTMLElement).closest('button')) return;
    snapSeekAtHour(hour);
  }

  function resetZoom() {
    viewStart = 0;
    viewEnd = dayHours;
    zoomLevel = 1;
    if (onHourSelect) onHourSelect(-1);
  }

  function zoomToHour(hour: number) {
    viewStart = hour;
    viewEnd = hour + 1;
    zoomLevel = dayHours;
    if (onHourSelect) onHourSelect(hour);
  }

  const visibleRecordings = $derived(recordings.filter(rec => {
    const { start, end } = visibleRange(rec);
    return end > start;
  }));

  function eventHour(event: NvrEvent): number {
    return wallMsToHour(Date.parse(event.started_at), new Date(origin));
  }

  function eventLeft(event: NvrEvent): string {
    const hour = eventHour(event);
    const viewRange = viewEnd - viewStart;
    return `${((hour - viewStart) / viewRange) * 100}%`;
  }

  function playheadLeft(): string {
    if (playheadHour < 0) return '0%';
    const viewRange = viewEnd - viewStart;
    return `${((playheadHour - viewStart) / viewRange) * 100}%`;
  }

  const visibleEvents = $derived(
    events.filter(ev => {
      const hour = eventHour(ev);
      return hour >= viewStart && hour <= viewEnd;
    })
  );
</script>

<div class="timeline-container">
  <!-- Hour markers -->
  <div class="flex justify-between px-1 mb-1 select-none overflow-hidden" use:measureRuler>
    {#each getHourLabels() as label}
      <span class="text-xs th-text-tertiary font-mono">{label}</span>
    {/each}
  </div>

  <!-- Timeline bar -->
  <!-- svelte-ignore a11y_click_events_have_key_events a11y_no_noninteractive_tabindex -->
  <div 
    bind:this={timelineEl}
    class="relative h-12 th-bg-tertiary rounded-lg cursor-grab select-none"
    class:cursor-grabbing={isDragging}
    style="overflow: hidden;"
    onwheel={handleWheel}
    onmousedown={handleMouseDown}
    onclick={handleTimelineClick}
    tabindex="0"
    role="slider"
    aria-label="Timeline"
    aria-valuemin={0}
    aria-valuemax={100}
    aria-valuenow={0}
  >
    {#each visibleRecordings as recording (recording.id)}
      <button
        class="absolute top-0 h-full rounded-sm transition-opacity {getBlockColor(recording)}"
        class:ring-2={selectedRecording?.id === recording.id}
        class:ring-white={selectedRecording?.id === recording.id}
        class:ring-offset-1={selectedRecording?.id === recording.id}
        class:opacity-70={selectedRecording?.id !== recording.id}
        style={getBlockStyle(recording)}
        onclick={(e) => {
          e.stopPropagation();
          if (e.altKey && onMark) {
            e.preventDefault();
            onMark(hourFromClientX(e.clientX), e.shiftKey ? 'out' : 'in');
            return;
          }
          if (onSeek) {
            if (dragMoved) return;
            const { start, end } = visibleRange(recording);
            const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
            const ratio = rect.width ? Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width)) : 0;
            const target = Math.min(end - 1, start + ratio * (end - start));
            onSeek(recording, (target - Date.parse(recording.started_at)) / 1000);
          } else {
            onSelect(recording);
          }
        }}
        onmousemove={(e) => handleMouseMove(e, recording)}
        onmouseleave={handleMouseLeave}
        aria-label="Recording {formatTime(recording.started_at)} - {formatTime(recording.ended_at)}"
      ></button>
    {/each}

    {#each visibleEvents as event (event.id)}
      <button
        class="absolute top-0 h-full w-0.5 bg-red-500 z-[5]"
        class:bg-amber-400={event.severity === 'warning'}
        class:bg-red-500={event.severity === 'critical'}
        class:bg-sky-400={event.severity === 'info'}
        style="left: {eventLeft(event)};"
        title="{event.type}: {event.message}"
        onclick={(e) => { e.stopPropagation(); onEventSelect?.(event); }}
      ></button>
    {/each}

    {#if markInHour >= 0 && markOutHour > markInHour}
      <div
        class="absolute top-0 bottom-0 bg-emerald-400/25 z-[4] pointer-events-none"
        style="left: {((markInHour - viewStart) / (viewEnd - viewStart)) * 100}%; width: {((markOutHour - markInHour) / (viewEnd - viewStart)) * 100}%;"
      ></div>
    {/if}
    {#if playheadHour >= viewStart && playheadHour <= viewEnd}
      <div class="absolute top-0 bottom-0 w-0.5 bg-white z-[6] pointer-events-none" style="left: {playheadLeft()}; box-shadow: 0 0 4px rgba(255,255,255,0.8);"></div>
    {/if}

    <!-- Empty state -->
    {#if visibleRecordings.length === 0}
      <div class="absolute inset-0 flex items-center justify-center">
        <span class="text-sm th-text-muted">
          {recordings.length === 0 ? t('recordings.timeline.emptyDay') : t('recordings.timeline.emptyRange')}
        </span>
      </div>
    {/if}

    <!-- Zoom controls -->
    <div class="absolute top-1 right-1 flex gap-1 z-10">
      {#if zoomLevel > 1}
        <button 
          onclick={(e) => { e.stopPropagation(); resetZoom(); }}
          class="btn btn-ghost btn-xs th-bg-primary/80 hover:th-bg-primary"
          title={t('recordings.timeline.reset')}
        >
          {t('recordings.timeline.reset')}
        </button>
      {/if}
      <button 
        onclick={(e) => { e.stopPropagation(); zoomLevel = Math.min(dayHours * 2, zoomLevel * 2); viewEnd = Math.min(dayHours, viewStart + dayHours / zoomLevel); }}
        class="btn btn-ghost btn-xs th-bg-primary/80 hover:th-bg-primary"
        title="Zoom in (Ctrl+Scroll)"
      >
        +
      </button>
      <button 
        onclick={(e) => { e.stopPropagation(); zoomLevel = Math.max(1, zoomLevel / 2); viewStart = Math.min(viewStart, dayHours - dayHours/zoomLevel); viewEnd = viewStart + dayHours/zoomLevel; }}
        class="btn btn-ghost btn-xs th-bg-primary/80 hover:th-bg-primary"
        title="Zoom out (Ctrl+Scroll)"
      >
        -
      </button>
    </div>
  </div>
  
  <!-- Zoom hint -->
  {#if zoomLevel === 1}
    <div class="text-xs th-text-tertiary mt-1 text-center">
      {t('recordings.page.zoomHint')}
    </div>
  {/if}
</div>

<svelte:window onmousemove={handleMouseMoveGlobal} onmouseup={handleMouseUp} />

<!-- Tooltip -->
{#if hoveredRecording}
  <div
    class="fixed z-50 px-3 py-2 rounded-lg shadow-lg th-bg-primary border th-border text-sm pointer-events-none"
    style="left: {tooltipX}px; top: {tooltipY}px; transform: translateX(-50%);"
  >
    <div class="font-medium th-text-primary">
      {formatTime(hoveredRecording.started_at)} - {formatTime(hoveredRecording.ended_at)}
    </div>
    <div class="th-text-secondary text-xs">
      {formatDuration(hoveredRecording.duration)}{#if 'file_size' in hoveredRecording && hoveredRecording.file_size} · {formatFileSize(hoveredRecording.file_size)}{/if} · {hoveredRecording.format.toUpperCase()}
      {#if 'gap_reason' in hoveredRecording && hoveredRecording.gap_reason}
        · {hoveredRecording.gap_reason}
      {/if}
    </div>
  </div>
{/if}
