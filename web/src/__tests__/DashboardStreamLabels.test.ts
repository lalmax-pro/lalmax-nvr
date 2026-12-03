import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import Dashboard from '../routes/Dashboard.svelte';
import WebRTCPlayer from '../components/WebRTCPlayer.svelte';
import { listStreams } from '$lib/api';
import { getStreamingSettings } from '$lib/api/settings';

vi.mock('$lib/api', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/api')>(),
  getDashboardCameras: vi.fn(async () => []),
  listProtocols: vi.fn(async () => []),
  listStreams: vi.fn(),
  subscribeNvrEvents: vi.fn(() => () => {}),
  apiRequest: vi.fn(async (path: string) => path === '/users/me/preferences/dashboard'
    ? { layout: 1, slots: ['stream101'] }
    : {}),
}));
vi.mock('$lib/api/settings', () => ({
  getStreamingSettings: vi.fn(),
}));
vi.mock('$lib/gb-channel-names', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/gb-channel-names')>(),
  loadGBChannelNames: vi.fn(async () => new Map()),
}));

afterEach(cleanup);

it.each([
  ['rtsp', 'webrtc', 'WebRTC'],
  ['rtmp', 'flv', 'HTTP-FLV'],
] as const)('shows one title for a %s push played via %s', async (source_type, protocol, playerLabel) => {
  vi.mocked(getStreamingSettings).mockResolvedValue({ default_protocol: protocol } as Awaited<ReturnType<typeof getStreamingSettings>>);
  vi.mocked(listStreams).mockResolvedValue({
    streams: [{ engine: 'lalmax', stream_id: 'stream101', source_type, managed: false, active: true }],
    total: 1, limit: 100, offset: 0,
  });

  const view = render(Dashboard);
  const cell = await view.findByRole('button', { name: 'stream101' });
  await waitFor(() => expect(cell.querySelector('video')).not.toBeNull());
  expect(within(cell).getAllByText('stream101')).toHaveLength(1);
  expect(within(cell).getByText(/^(实时|Live)$/)).toBeTruthy();
  expect(within(cell).queryByText(playerLabel)).toBeNull();
});

it('keeps the WebRTC title bar by default for direct player use', () => {
  const view = render(WebRTCPlayer, { cameraId: 'camera-1', cameraName: 'Camera one' });
  expect(view.getByText('Camera one')).toBeTruthy();
  expect(view.getByText('WebRTC')).toBeTruthy();
});

it('expands a stream to one column without leaving empty grid slots, and restores the layout', async () => {
  vi.mocked(getStreamingSettings).mockResolvedValue({ default_protocol: 'webrtc' } as Awaited<ReturnType<typeof getStreamingSettings>>);
  vi.mocked(listStreams).mockResolvedValue({
    streams: [{ engine: 'lalmax', stream_id: 'stream101', source_type: 'rtmp', managed: false, active: false }],
    total: 1, limit: 100, offset: 0,
  });
  const view = render(Dashboard);
  const cell = await view.findByRole('button', { name: 'stream101' });
  for (const size of [4, 6, 9, 16, 1]) {
    await fireEvent.click(view.getByRole('button', { name: String(size) }));
    const grid = cell.parentElement!;
    expect(grid.children).toHaveLength(size);
    await fireEvent.click(cell);
    expect(grid.classList.contains('grid-cols-1')).toBe(true);
    expect(grid.children).toHaveLength(1);
    expect(cell.classList.contains('cell-expanded')).toBe(true);
    await fireEvent.click(cell);
    expect(grid.children).toHaveLength(size);
    expect(cell.classList.contains('cell-expanded')).toBe(false);
  }
});
