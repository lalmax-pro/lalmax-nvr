import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import VodPlayer from '$lib/components/VodPlayer.svelte';

const events = vi.hoisted(() => new Map<string, (name: string, data: unknown) => void>());
vi.mock('hls.js', () => ({
  default: class {
    static isSupported() { return true; }
    static Events = { LEVEL_LOADED: 'level', MANIFEST_PARSED: 'parsed', ERROR: 'error' };
    on(name: string, handler: (name: string, data: unknown) => void) { events.set(name, handler); }
    loadSource() {}
    attachMedia() {}
    destroy() { events.clear(); }
  },
}));

afterEach(() => { cleanup(); vi.restoreAllMocks(); });

it('waits for the actual HLS fragments to seek and reports the matching wall clock', async () => {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  const midnight = Date.parse('2026-09-03T00:00:00Z');
  const onWallTime = vi.fn();
  const props = {
    cameraId: 'cam', start: new Date(midnight).toISOString(),
    end: new Date(midnight + 3600000).toISOString(), seekWallMs: midnight + 1500, onWallTime,
  };
  const view = render(VodPlayer, { props });
  const video = view.container.querySelector('video')!;
  Object.defineProperty(video, 'readyState', { value: 1 });
  await waitFor(() => expect(events.has('level')).toBe(true));
  events.get('parsed')!('parsed', {});
  events.get('level')!('level', { details: { fragments: [
    { start: 0, duration: 2, programDateTime: midnight - 1000 },
    { start: 2, duration: 2, programDateTime: midnight + 1000 },
  ] } });
  expect(video.currentTime).toBe(2.5);
  await fireEvent.timeUpdate(video);
  expect(onWallTime).toHaveBeenCalledWith(midnight + 1500);
  await view.rerender({ ...props, seekWallMs: midnight + 250 });
  expect(video.currentTime).toBe(1.25);
});
