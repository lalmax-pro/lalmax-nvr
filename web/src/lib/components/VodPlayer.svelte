<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import { getVodPlaylistUrl } from '$lib/api';
  import { createHlsConfig } from '$lib/hls-config';
  import { t } from '$lib/i18n';
  import { playlistClips, windowClips, wallMsToMediaOffset, type TimelineClip } from '$lib/playback';
  import type Hls from 'hls.js';

  import type { RecordingScope } from '$lib/api/recordings';

  interface Props {
    scope?: RecordingScope;
    cameraId: string;
    start: string;
    end: string;
    seekWallMs?: number;
    seekRecordingId?: string;
    seekSequence?: number;
    embedded?: boolean;
    instant?: boolean;
    playbackRate?: number;
    onWallTime?: (wallMs: number) => void;
  }

  let { cameraId, start, end, scope, seekWallMs, seekRecordingId, seekSequence, embedded = false, instant = false, playbackRate = 1, onWallTime }: Props = $props();

  let videoEl: HTMLVideoElement | undefined = $state();
  let hls: Hls | null = null;
  let error = $state('');
  let unavailable = $state(false);
  let clips: TimelineClip[] = [];
  type Target = { wallMs: number; id?: string };
  let checkpoint: Target | undefined;
  let requested: Target | undefined;
  let generation = 0;
  function seekWallClock(target?: Target) {
    if (!clips.length) return;
    const wall = Math.max(Date.parse(start), Math.min(target?.wallMs ?? Date.parse(start), Date.parse(end)));
    let hit = wallMsToMediaOffset(clips, wall, target?.id);
    // A merge can retire the checkpoint ID. Never substitute for a pending
    // user selection, or infer stream identity from an unfiltered playlist.
    if (!hit && !requested && target?.id) {
      const covering = clips.filter(c =>
        (scope?.stream_id?.trim() || c.resumeFrom === target.id) &&
        Date.parse(c.started_at) <= wall && wall < Date.parse(c.ended_at));
      if (covering.length === 1) {
        hit = wallMsToMediaOffset(covering, wall);
        if (hit) checkpoint = { wallMs: wall, id: hit.clip.id };
      }
    }
    unavailable = !hit;
    if (!hit) {
      requested = undefined;
      pendingSeekMs = null;
      if (checkpoint) onWallTime?.(checkpoint.wallMs);
      return;
    }
    pendingSeekMs = hit.mediaMs;
    applySeek();
  }
  let pendingSeekMs: number | null = null;
  let sourceReady = false;
  let startPlayback = false;
  function applySeek() {
    if (!videoEl || !sourceReady || pendingSeekMs === null || videoEl.readyState < 1) return;
    const seconds = Math.max(0, pendingSeekMs / 1000);
    try {
      videoEl.currentTime = Number.isFinite(videoEl.duration) ? Math.min(seconds, videoEl.duration) : seconds;
      pendingSeekMs = null;
      if (requested) checkpoint = requested;
      requested = undefined;
      if (startPlayback) {
        startPlayback = false;
        void videoEl.play().catch(() => {});
      }
    } catch (err) { console.warn('VOD seek postponed until media becomes seekable', err); }
  }

  const playlistUrl = $derived(getVodPlaylistUrl(cameraId, start, end, scope));

  async function load(url: string) {
    const current = ++generation;
    destroyHls();
    sourceReady = false;
    startPlayback = true;
    pendingSeekMs = null;
    clips = [];
    unavailable = false;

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
      clips = windowClips(playlistClips(data.details.fragments), Date.parse(start), Date.parse(end));
      if (!clips.length) {
        unavailable = true;
        videoEl?.pause();
        return;
      }
      seekWallClock(requested ?? checkpoint);
    });
    hls.on(HlsCtor.Events.MANIFEST_PARSED, () => {
      if (current !== generation) return;
      sourceReady = true;
      applySeek();
    });
    hls.on(HlsCtor.Events.ERROR, (_ev, data) => {
      if (current !== generation || !data.fatal) return;
      if (data.details === HlsCtor.ErrorDetails.FRAG_LOAD_ERROR || data.details === HlsCtor.ErrorDetails.FRAG_LOAD_TIMEOUT) {
        void load(url);
        return;
      }
      error = t('recordings.continuousFailed');
    });
    // Keep the base URL clean across retries and never send a click as a checkpoint.
    const retry = !requested && checkpoint?.id && !scope?.stream_id?.trim()
      ? new URLSearchParams({ resume_from: checkpoint.id, resume_ms: String(Math.floor(checkpoint.wallMs)) })
      : null;
    hls.loadSource(retry ? url + '&' + retry : url);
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
    checkpoint = undefined;
    requested = undefined;
    void load(playlistUrl);
  });

  $effect(() => {
    // Keep a click until it reaches the video, even across repeated retries.
    void seekSequence;
    requested = seekWallMs == null ? undefined : { wallMs: seekWallMs, id: seekRecordingId };
    untrack(() => seekWallClock(requested));
  });

  $effect(() => {
    if (videoEl) videoEl.playbackRate = playbackRate;
  });

  onDestroy(() => {
    generation++;
    destroyHls();
  });
</script>

<div class="overflow-hidden {instant ? 'bg-black' : embedded ? 'player-fill' : 'card border th-border'}">
  {#if !instant}
    <div class="px-4 py-2 th-bg-secondary {embedded ? '' : 'border-b th-border'} text-sm th-text-secondary">
      {t('recordings.continuousPlaying')}
    </div>
  {/if}
  {#if unavailable}
    <div role="alert" class="px-4 py-2 th-color-danger">{t('recordings.fileUnavailable')}</div>
  {/if}
  {#if error}
    <div class="p-8 text-center th-color-danger">{error}</div>
  {:else}
    <div class={embedded ? 'player-stage bg-black' : ''}>
      <video
        bind:this={videoEl}
        class={embedded ? 'w-full h-full object-contain bg-black' : 'w-full max-h-[60vh] bg-black'}
        controls
        playsinline
        muted={instant}
        onloadedmetadata={applySeek}
        oncanplay={applySeek}
        ontimeupdate={() => {
          if (!videoEl || !clips.length || !sourceReady || pendingSeekMs !== null) return;
          const mediaMs = videoEl.currentTime * 1000;
          // Follow playlist order, not wall time. Another stream may still
          // have playable material after the previous one crossed midnight.
          const clip = clips.find(c => mediaMs < c.mediaStartMs! + c.duration * 1000);
          if (!clip) {
            videoEl.pause();
            onWallTime?.(Date.parse(clips[clips.length - 1].ended_at));
            return;
          }
          const offset = mediaMs - clip.mediaStartMs!;
          const wallMs = Date.parse(clip.started_at) + Math.max(0, offset);
          checkpoint = { wallMs, id: clip.id };
          if (offset < -0.001) {
            pendingSeekMs = clip.mediaStartMs!;
            applySeek();
          }
          onWallTime?.(wallMs);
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
