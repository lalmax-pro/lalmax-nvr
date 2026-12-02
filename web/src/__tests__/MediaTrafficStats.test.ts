import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import { apiRequest } from '$lib/api';
import MediaTrafficStats from '$lib/components/MediaTrafficStats.svelte';

vi.mock('$lib/api', () => ({ apiRequest: vi.fn() }));
vi.mock('lucide-svelte', () => ({
  ArrowDownLeft: () => {},
  ArrowUpDown: () => {},
  ArrowUpRight: () => {},
  ChevronDown: () => {},
  ChevronLeft: () => {},
  ChevronRight: () => {},
  RefreshCw: () => {},
}));

const request = vi.mocked(apiRequest);
const testTimeout = 60_000;

afterEach(() => {
  cleanup();
  request.mockReset();
});

it('distinguishes a missing sample, an unreported rate and a measured zero across refreshes', async () => {
  const totals = { in_kbps: 0, out_kbps: 0, publishers: 1, subscribers: 1, unknown_in: 1, unknown_out: 0 };
  const sample = { ...totals, ts: Math.floor(Date.now() / 1000) };
  let current: () => unknown = () => ({ sample: null, streams: [], protocols: [] });
  request.mockImplementation(async endpoint => endpoint.endsWith('/current') ? current() : []);

  const screen = render(MediaTrafficStats, { streamNames: new Map() });
  expect(await screen.findByText('Waiting for the first media sample.')).toBeTruthy();
  expect(screen.queryByText('0 kbps')).toBeNull();

  current = () => ({ sample, streams: [], protocols: [] });
  await fireEvent.click(screen.getByText('Refresh', { selector: 'button' }));
  expect(await screen.findByText('Unreported')).toBeTruthy();
  expect(screen.getByText('0 kbps')).toBeTruthy();
  expect(screen.getByText('0/1 reporting bitrate')).toBeTruthy();

  current = () => { throw new Error('Media sampler is unavailable'); };
  await fireEvent.click(screen.getByText('Refresh', { selector: 'button' }));
  expect((await screen.findByText('Showing the last available sample.')).getAttribute('role')).toBe('alert');
  expect(screen.getByText('0 kbps')).toBeTruthy();
}, testTimeout);

it('sorts media streams, links to their metrics and requests the selected history period', async () => {
  const counts = { publishers: 1, subscribers: 1, unknown_in: 0, unknown_out: 0 };
  request.mockImplementation(async endpoint => endpoint.endsWith('/current') ? {
    sample: { ...counts, in_kbps: 4400, out_kbps: 4500, ts: Math.floor(Date.now() / 1000) },
    streams: [
      { ...counts, stream_id: 'live/north', in_kbps: 2000, out_kbps: 500 },
      { ...counts, stream_id: 'live/south', in_kbps: 2400, out_kbps: 4000 },
    ],
    protocols: [{ ...counts, protocol: 'webrtc', in_kbps: 2000, out_kbps: 500 }],
  } : []);

  const screen = render(MediaTrafficStats);
  const table = (await screen.findByText('Stream name / ID')).closest('table')!;
  const rowLinks = within(table);
  expect(table.querySelector('a')?.textContent).toBe('live/south');
  expect(rowLinks.getByText('live/north', { selector: 'a' }).getAttribute('href')).toBe('#/streams/live%2Fnorth?tab=metrics');
  await fireEvent.click(rowLinks.getByText('Egress bitrate'));
  expect(table.querySelector('a')?.textContent).toBe('live/north');

  await fireEvent.click(screen.getByText('Traffic by protocol'));
  expect(screen.getByText('WEBRTC').closest('details')?.open).toBe(true);
  await fireEvent.click(screen.getByText('15m', { selector: 'button' }));
  await waitFor(() => expect(request).toHaveBeenCalledWith('/metrics/traffic/history?period=15m', expect.anything()));
}, testTimeout);
