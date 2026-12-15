import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import VodPlayer from '$lib/components/VodPlayer.svelte';

const events = vi.hoisted(() => new Map<string, (name: string, data: unknown) => void>());
const loadSource = vi.hoisted(() => vi.fn());
vi.mock('hls.js', () => ({
  default: class {
    static isSupported() {
      return true;
    }
    static ErrorDetails = { FRAG_LOAD_ERROR: 'frag' };
    static Events = { LEVEL_LOADED: 'level', MANIFEST_PARSED: 'parsed', ERROR: 'error' };
    on(name: string, handler: (name: string, data: unknown) => void) {
      events.set(name, handler);
    }
    loadSource = loadSource;
    attachMedia() {}
    destroy() {
      events.clear();
    }
  },
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it('waits for the actual HLS fragments to seek and reports the matching wall clock', async () => {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  const midnight = Date.parse('2026-09-03T00:00:00Z');
  const onWallTime = vi.fn();
  const props = {
    cameraId: 'cam',
    start: new Date(midnight).toISOString(),
    end: new Date(midnight + 3600000).toISOString(),
    seekWallMs: midnight + 1500,
    onWallTime,
  };
  const view = render(VodPlayer, { props });
  const video = view.container.querySelector('video')!;
  Object.defineProperty(video, 'readyState', { value: 1 });
  await waitFor(() => expect(events.has('level')).toBe(true));
  events.get('parsed')!('parsed', {});
  events.get('level')!('level', {
    details: {
      fragments: [
        { start: 0, duration: 2, programDateTime: midnight - 1000 },
        { start: 2, duration: 2, programDateTime: midnight + 1000 },
      ],
    },
  });
  expect(video.currentTime).toBe(2.5);
  await fireEvent.timeUpdate(video);
  expect(onWallTime).toHaveBeenCalledWith(midnight + 1500);
  await view.rerender({ ...props, seekWallMs: midnight + 250 });
  expect(video.currentTime).toBe(1.25);
});

const midnight = Date.parse('2026-09-03T00:00:00Z');
const windowProps = {
  cameraId: 'cam',
  start: new Date(midnight).toISOString(),
  end: new Date(midnight + 3000).toISOString(),
};
async function openPlayer() {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  const view = render(VodPlayer, { props: windowProps });
  const video = view.container.querySelector('video')!;
  Object.defineProperty(video, 'readyState', { value: 1 });
  await waitFor(() => expect(events.has('level')).toBe(true));
  return { view, video };
}
function ready(second = 1000) {
  events.get('parsed')!('parsed', {});
  events.get('level')!('level', {
    details: {
      fragments: [
        {
          start: 0,
          duration: 2,
          programDateTime: midnight - 1000,
          relurl: '/api/cameras/cam/playback/A/f0-1.m4s',
        },
        {
          start: 2,
          duration: 3,
          programDateTime: midnight + second,
          relurl: '/api/cameras/cam/playback/B/f0-1.m4s?shift_ns=1',
        },
      ],
    },
  });
}
it('starts at the requested midnight and stops at the window end', async () => {
  const { video } = await openPlayer();
  const pause = vi.spyOn(video, 'pause').mockImplementation(() => {});
  ready();
  expect(video.currentTime).toBe(1);
  video.currentTime = 4.1;
  await fireEvent.timeUpdate(video);
  expect(pause).toHaveBeenCalled();
});
it('selects the clicked recording even when another stream overlaps', async () => {
  const { view, video } = await openPlayer();
  ready(0);
  await view.rerender({ ...windowProps, seekWallMs: midnight + 500, seekRecordingId: 'B' });
  expect(video.currentTime).toBe(2.5);
});
it.each([true, false])('respects a new seek during a fragment retry: %s', async (click) => {
  const { view, video } = await openPlayer();
  ready();
  video.currentTime = 1.3;
  await fireEvent.timeUpdate(video);
  events.get('error')!('error', { fatal: true, details: 'frag' });
  if (click) await view.rerender({ ...windowProps, seekWallMs: midnight + 1500 });
  await waitFor(() => expect(events.has('level')).toBe(true));
  ready();
  expect(video.currentTime).toBe(click ? 2.5 : 1.3);
});

it('clears a queued target on source change and ignores the previous manifest', async () => {
  const { view, video } = await openPlayer();
  const oldLevel = events.get('level')!;
  await view.rerender({ ...windowProps, seekWallMs: midnight + 1500 });
  await view.rerender({ ...windowProps, cameraId: 'other', seekWallMs: undefined });
  await waitFor(() => {
    expect(events.has('level')).toBe(true);
    expect(events.get('level')).not.toBe(oldLevel);
  });
  ready();
  expect(video.currentTime).toBe(1);
  oldLevel('level', { details: { fragments: [{ start: 3, duration: 4, programDateTime: midnight }] } });
  expect(video.currentTime).toBe(1);
});

it.each([true, false])('advances only forward through overlapping midnight clips: %s', async (begin) => {
  const { video } = await openPlayer();
  const pause = vi.spyOn(video, 'pause').mockImplementation(() => {});
  const boundary = begin ? midnight : midnight + 3000;
  events.get('parsed')!('parsed', {});
  events.get('level')!('level', {
    details: {
      fragments: [0, 1].map((i) => ({ start: i * 4, duration: 4, programDateTime: boundary - 2000 + i * 1000 })),
    },
  });
  expect(video.currentTime).toBe(begin ? 2 : 0);
  video.currentTime = begin ? 4.25 : 2.25;
  await fireEvent.timeUpdate(video);
  expect(video.currentTime).toBe(begin ? 5 : 4);
  expect(pause).not.toHaveBeenCalled();
  if (!begin) {
    video.currentTime = 5.25;
    await fireEvent.timeUpdate(video);
    expect(pause).toHaveBeenCalledOnce();
  }
});
it('keeps the position and warns when the selected file is absent', async () => {
  const { view, video } = await openPlayer();
  ready();
  video.currentTime = 1.2;
  await view.rerender({ ...windowProps, seekWallMs: midnight + 500, seekRecordingId: 'missing' });
  expect(video.currentTime).toBe(1.2);
  expect(view.getByRole('alert')).toBeTruthy();
  await view.rerender({ ...windowProps, seekWallMs: midnight + 500, seekRecordingId: 'A' });
  expect(video.currentTime).toBe(1.5);
  expect(view.queryByRole('alert')).toBeNull();
});

it.each(['unique', 'ambiguous', 'unscoped', 'gap', 'click'])('handles replacement on retry: %s', async (mode) => {
  const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  const props = { ...windowProps, scope: mode === 'unscoped' ? {} : { stream_id: 'cam' } };
  const view = render(VodPlayer, { props });
  const video = view.container.querySelector('video')!;
  Object.defineProperty(video, 'readyState', { value: 1 });
  await waitFor(() => expect(events.has('level')).toBe(true));
  ready();
  video.currentTime = 1.5;
  await fireEvent.timeUpdate(video);
  events.get('error')!('error', { fatal: true, details: 'frag' });
  video.currentTime = 0;
  if (mode === 'click') await view.rerender({ ...props, seekWallMs: midnight + 500, seekRecordingId: 'A' });
  await waitFor(() => expect(events.has('level')).toBe(true));
  events.get('parsed')!('parsed', {});
  const fragments = (mode === 'ambiguous' ? ['C', 'D'] : ['C']).map((id,i) => ({
    start: i * 3, duration: 3, programDateTime: midnight + (mode === 'gap' ? 1000 : 0),
    relurl: '/playback/' + id + '/f0-1.m4s',
  }));
  events.get('level')!('level', { details: { fragments } });
  if (mode === 'unique') {
    expect(video.currentTime).toBe(0.5);
    expect(play).toHaveBeenCalledTimes(2);
    expect(view.queryByRole('alert')).toBeNull();
  } else {
    expect(await view.findByRole('alert')).toBeTruthy();
    expect(play).toHaveBeenCalledTimes(1);
  }
});

it.each([2,4])('reports the clipped end of a %i-second playlist', async duration => {
  const onWallTime = vi.fn();
  const { video,view } = await openPlayer();
  await view.rerender({...windowProps,onWallTime});
  vi.spyOn(video,'pause').mockImplementation(() => {});
  events.get('parsed')!('parsed', {});
  events.get('level')!('level', {details:{fragments:[{start:0, duration, programDateTime:midnight}]}});
  video.currentTime = duration;
  await fireEvent.timeUpdate(video);
  expect(onWallTime).toHaveBeenLastCalledWith(midnight + Math.min(duration,3)*1000);
  expect(video.pause).toHaveBeenCalled();
});

it.each(['verified', 'wrong', 'ambiguous', 'click'])('default camera retry after merge: %s', async mode => {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  const props = { ...windowProps, end: new Date(midnight + 120000).toISOString() };
  const view = render(VodPlayer, { props });
  const video = view.container.querySelector('video')!;
  Object.defineProperty(video, 'readyState', { value: 1 });
  await waitFor(() => expect(events.has('level')).toBe(true));
  function manifest(ids: string[], merged: boolean) {
    events.get('parsed')!('parsed', {});
    const fragments = ids.map((id, i) => ({
      start: i * (merged ? 120 : 60), duration: merged ? 120 : 60,
      programDateTime: midnight + (merged ? 0 : i * 60000),
      relurl: '/playback/' + id + '/f0-59.m4s' +
        (merged && (i === 0 || mode === 'ambiguous') ? '?shift_ns=10&resume_from=' + (mode === 'wrong' ? 'B' : 'A') : ''),
    }));
    events.get('level')!('level', { details: { fragments } });
  }
  manifest(['A', 'B'], false);
  video.currentTime = 12.5;
  await fireEvent.timeUpdate(video);
  events.get('error')!('error', { fatal: true, details: 'frag', response: { code: 404 } });
  video.currentTime = 0;
  await waitFor(() => expect(events.has('level')).toBe(true));
  expect(loadSource).toHaveBeenLastCalledWith(expect.stringContaining('resume_from=A&resume_ms=' + (midnight + 12500)));
  if (mode === 'click') await view.rerender({ ...props, seekRecordingId: 'A', seekWallMs: midnight + 12500 });
  manifest(['merged', 'other-stream'], true);
  if (mode === 'verified') {
    expect(video.currentTime).toBe(12.5);
    expect(view.queryByRole('alert')).toBeNull();
  } else {
    expect(await view.findByRole('alert')).toBeTruthy();
    expect(video.currentTime).toBe(0);
  }
});
