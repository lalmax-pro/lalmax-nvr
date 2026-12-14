<script lang="ts">
  import { onDestroy } from 'svelte';
  import { getVodPlaylistUrl } from '$lib/api';
  import { createHlsConfig } from '$lib/hls-config';
  import { t } from '$lib/i18n';
  import { playlistClips, wallMsToMediaOffset, mediaOffsetToWallMs, type TimelineClip } from '$lib/playback';
  import type Hls from 'hls.js';

  import type { RecordingScope } from '$lib/api/recordings';

  interface Props {
    scope?: RecordingScope;
    cameraId: string;
    start: string;
    end: string;
    seekWallMs?: number;
    embedded?: boolean;
    playbackRate?: number;
    onWallTime?: (wallMs: number) => void;
  }

  let { cameraId, start, end, scope, seekWallMs, embedded = false, playbackRate = 1, onWallTime }: Props = $props();

  let videoEl: HTMLVideoElement | undefined = $state();
  let hls: Hls | null = null;
  let error = $state('');
  let clips: TimelineClip[] = [];
  let lastWall: number | undefined;
  let generation = 0;
  function seekWallClock(wallMs?: number) {
    if (!clips.length) return;
    pendingSeekMs = wallMs == null ? 0 : wallMsToMediaOffset(clips, wallMs)?.mediaMs ?? 0;
    applySeek();
  }
  let pendingSeekMs: number | null = null;
  let sourceReady = false;
  function applySeek() {
    if (!videoEl || !sourceReady || pendingSeekMs === null || videoEl.readyState < 1) return;
    const seconds = Math.max(0, pendingSeekMs / 1000);
    try {
      videoEl.currentTime = Number.isFinite(videoEl.duration) ? Math.min(seconds, videoEl.duration) : seconds;
      pendingSeekMs = null;
    } catch (err) { console.warn('VOD seek postponed until media becomes seekable', err); }
  }

  const playlistUrl = $derived(getVodPlaylistUrl(cameraId, start, end, scope));

  async function load(url: string, restore?: number) {
    const current = ++generation;
    destroyHls();
    sourceReady = false;
    pendingSeekMs = null;
    clips = [];
    lastWall = undefined;
    error = '';
    const HlsMod = await import('hls.js');
    if (generation !== current) return;
    const HlsCtor = HlsMod.default;
    if (!HlsCtor.isSupported() || !videoEl) {
      error = t('recordings.continuousUnsupported');
      return;
    }
    hls = new HlsCtor({
      ...createHlsConfig('hls'),
      liveDurationInfinity: false,
      lowLatencyMode: false,
    });
    hls.on(HlsCtor.Events.LEVEL_LOADED, (_ev, data) => {
      if (current !== generation) return;
      clips = playlistClips(data.details.fragments);
      seekWallClock(restore ?? seekWallMs);
    });
    hls.on(HlsCtor.Events.MANIFEST_PARSED, () => {
      sourceReady = true;
      applySeek();
      void videoEl?.play().catch(() => {});
    });
    hls.on(HlsCtor.Events.ERROR, (_ev, data) => {
      if (!data.fatal) return;
      if (data.details === HlsCtor.ErrorDetails.FRAG_LOAD_ERROR || data.details === HlsCtor.ErrorDetails.FRAG_LOAD_TIMEOUT) {
        void load(url, lastWall);
        return;
      }
      error = t('recordings.continuousFailed');
    });
    hls.loadSource(url);
    hls.attachMedia(videoEl);
  }

  function destroyHls() {
    if (hls) {
      hls.destroy();
      hls = null;
    }
  }

  $effect(() => {
    if (!videoEl) return;
    void load(playlistUrl);
  });

  $effect(() => {
    seekWallClock(seekWallMs);
  });

  $effect(() => {
    if (videoEl) videoEl.playbackRate = playbackRate;
  });

  onDestroy(() => {
    generation++;
    destroyHls();
  });
</script>

<div class="overflow-hidden {embedded ? 'player-fill' : 'card border th-border'}">
  <div class="px-4 py-2 th-bg-secondary {embedded ? '' : 'border-b th-border'} text-sm th-text-secondary">
    {t('recordings.continuousPlaying')}
  </div>
  {#if error}
    <div class="p-8 text-center th-color-danger">{error}</div>
  {:else}
    <div class={embedded ? 'player-stage bg-black' : ''}>
      <video
        bind:this={videoEl}
        class={embedded ? 'w-full h-full object-contain bg-black' : 'w-full max-h-[60vh] bg-black'}
        controls
        onloadedmetadata={applySeek}
        oncanplay={applySeek}
        ontimeupdate={() => {
          if (!clips.length || !sourceReady) return;
          lastWall = mediaOffsetToWallMs(clips, (videoEl?.currentTime || 0) * 1000);
          onWallTime?.(lastWall);
        }}
      >
        <track kind="captions" />
      </video>
    </div>
  {/if}
</div>

<style>
  .player-fill {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 0;
    background: var(--bg-elevated);
  }
  .player-stage {
    flex: 1;
    min-height: 0;
    display: flex;
    align-items: center;
    justify-content: center;
  }
</style>
