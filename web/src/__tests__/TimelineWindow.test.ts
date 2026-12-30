import { cleanup, fireEvent, render } from '@testing-library/svelte';
import { afterAll, afterEach, expect, it, vi } from 'vitest';
import Timeline from '$lib/components/Timeline.svelte';

// jsdom has no layout engine. Drive the same resize callback used by Svelte.
let notifyResize: () => void;
vi.stubGlobal('ResizeObserver', class {
  constructor(callback: typeof notifyResize) { notifyResize = callback; }
  observe() {}
  disconnect() {}
});
afterAll(() => vi.unstubAllGlobals());
afterEach(cleanup);

it('reduces hour labels on a phone and restores them after resizing', async () => {
  const view = render(Timeline, {
    recordings: [], windowStart: '2026-09-03T00:00:00Z',
    windowEnd: '2026-09-04T00:00:00Z', onSelect: vi.fn(),
  });
  const ruler = view.getByRole('slider').previousElementSibling!;
  const labels = () => Array.from(ruler.children, el => el.textContent);
  const wide = labels();
  expect(wide).toHaveLength(13);
  const width = vi.spyOn(ruler, 'clientWidth', 'get').mockReturnValue(343);
  notifyResize();
  await vi.waitFor(() => expect(labels()).toEqual(wide.filter((_, i) => i % 2 === 0)));
  width.mockReturnValue(900);
  notifyResize();
  await vi.waitFor(() => expect(labels()).toEqual(wide));
  width.mockRestore();
});

it('clips a previous-day recording and seeks relative to the selected midnight', async () => {
  const midnight = new Date(2026, 8, 3).getTime();
  const iso = (sec: number) => new Date(midnight + sec * 1000).toISOString();
  const recordings = [-60, 60].map((sec) => ({
    id: String(sec),
    started_at: iso(sec),
    ended_at: iso(sec + 120),
    format: 'h264' as const,
    camera_id: 'cam',
    duration: 120,
    merged: false,
    locked: false,
  }));
  const onSeek = vi.fn();
  const view = render(Timeline, {
    props: {
      recordings,
      selectedHour: 0,
      windowStart: iso(0),
      windowEnd: iso(86400),
      onSelect: vi.fn(),
      onSeek,
    },
  });
  const bar = view.getByRole('slider');
  const blocks = bar.querySelectorAll('button[aria-label^="Recording "]');
  expect(blocks.length).toBe(2);
  vi.spyOn(bar, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 3600, 40));
  await fireEvent.mouseDown(bar, { clientX: 10, button: 0 });
  await fireEvent.mouseMove(window, { clientX: 90 });
  await fireEvent.mouseUp(window, { clientX: 90 });
  expect(onSeek).toHaveBeenCalledWith(recordings[1], 30);
  vi.spyOn(blocks[0], 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 60, 40));
  await fireEvent.mouseDown(blocks[0], { clientX: 30, button: 0 });
  await fireEvent.mouseUp(window, { clientX: 30 });
  await fireEvent.click(blocks[0], { clientX: 30 });
  expect(onSeek).toHaveBeenLastCalledWith(recordings[0], 90);
});

it.each([23, 24, 25])('maps the final half hour of a %i-hour day', async (hours) => {
  const start = new Date(2026, hours === 23 ? 2 : 10, hours === 23 ? 8 : hours === 25 ? 1 : 2).getTime();
  const iso = (h: number) => new Date(start + h * 3600000).toISOString();
  const rec = {
    id: 'late',
    camera_id: 'cam',
    started_at: iso(hours - 0.5),
    ended_at: iso(hours - 0.25),
    duration: 900,
    format: 'h264' as const,
    merged: false,
    locked: false,
  };
  const onMark = vi.fn();
  const view = render(Timeline, {
    props: {
      recordings: [rec],
      windowStart: iso(0),
      windowEnd: new Date(start + hours * 3600000 - 1).toISOString(),
      onSelect: vi.fn(),
      onMark,
    },
  });
  const bar = view.getByRole('slider');
  const block = bar.querySelector('button[aria-label^="Recording "]') as HTMLElement;
  expect(block).toBeTruthy();
  vi.spyOn(bar, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, hours * 100, 40));
  await fireEvent.click(bar, { clientX: hours * 100 - 50, altKey: true });
  expect(onMark).toHaveBeenCalledWith(hours - 0.5, 'in');
  expect(parseFloat(block.style.left)).toBeCloseTo(((hours - 0.5) * 100) / hours);
});
