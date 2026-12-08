import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import Dashboard from '../routes/Dashboard.svelte';
import WebRTCPlayer from '../components/WebRTCPlayer.svelte';
import { apiRequest, listStreams } from '$lib/api';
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
  expect(within(cell).getByText(/^(在线|Online)$/)).toBeTruthy();
  expect(within(cell).queryByText(playerLabel)).toBeNull();
});

it.each([
  ['waiting', /^(待接入|Waiting for input)$/, /^(等待流接入|Waiting for stream input)$/],
  ['offline', /^(离线|Offline)$/, /^(流已离线|Stream is offline)$/],
] as const)('shows the %s status without mounting a player in a saved slot', async (status, badge, message) => {
  vi.mocked(getStreamingSettings).mockResolvedValue({ default_protocol: 'webrtc' } as Awaited<ReturnType<typeof getStreamingSettings>>);
  vi.mocked(listStreams).mockResolvedValue({
    streams: [{ engine: 'lalmax', stream_id: 'stream101', source_type: 'rtmp', managed: false, active: false, status }],
    total: 1, limit: 100, offset: 0,
  });

  const view = render(Dashboard);
  const cell = await view.findByRole('button', { name: 'stream101' });
  expect(within(cell).getByText(badge)).toBeTruthy();
  expect(within(cell).getByText(message)).toBeTruthy();
  expect(cell.querySelector('video')).toBeNull();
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

it('keeps hidden assignments in account preferences and restores them after reloading', async () => {
  const slots = ['stream101', 'stream102', 'stream103', 'stream104'];
  const endpoint = '/users/me/preferences/dashboard';
  let saved = { layout: 4, slots };
  vi.mocked(listStreams).mockResolvedValue({
    streams: slots.map(stream_id => ({ engine: 'lalmax', stream_id, source_type: 'rtmp', managed: false, active: false })),
    total: 4, limit: 100, offset: 0,
  });
  const request = vi.mocked(apiRequest);
  const original = request.getMockImplementation()!;
  request.mockImplementation(async (path, init) => {
    if (path !== endpoint) return original(path, init);
    if (init?.method === 'PUT') saved = JSON.parse(String(init.body));
    return saved as never;
  });
  try {
    const first = render(Dashboard);
    await first.findByRole('button', { name: 'stream104' });
    await fireEvent.click(first.getByRole('button', { name: '1' }));
    expect(first.queryByRole('button', { name: 'stream104' })).toBeNull();
    const fill = first.getByRole('button', { name: /^(填满画面|Fill frame)$/ });
    expect(fill.getAttribute('aria-pressed')).toBe('false');
    await fireEvent.click(fill);
    expect(first.container.querySelector('.monitor-grid.fill-picture')).toBeTruthy();
    await waitFor(() => expect(saved).toEqual({ layout: 1, slots, fit: 'cover' }));

    first.unmount();
    const reloaded = render(Dashboard);
    await reloaded.findByRole('button', { name: 'stream101' });
    expect(reloaded.queryByRole('button', { name: 'stream104' })).toBeNull();
    expect(reloaded.container.querySelector('.monitor-grid.fill-picture')).toBeTruthy();
    await fireEvent.click(reloaded.getByRole('button', { name: '4' }));
    for (const name of slots) expect(reloaded.getByRole('button', { name })).toBeTruthy();
    await waitFor(() => expect(saved.layout).toBe(4));
  } finally {
    request.mockImplementation(original);
  }
});
