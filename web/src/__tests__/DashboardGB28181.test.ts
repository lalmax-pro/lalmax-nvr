import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { tick } from 'svelte';
import { afterEach, expect, it, vi } from 'vitest';
import Dashboard from '../routes/Dashboard.svelte';

const camera = { id: 'device:channel', name: 'GB testing camera', protocol: 'gb28181', enabled: true };

vi.mock('$lib/api', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/api')>(),
  getDashboardCameras: vi.fn(async () => [{ id: 'device:channel', name: 'GB testing camera', protocol: 'gb28181', enabled: true }]),
  listProtocols: vi.fn(async () => []),
  listStreams: vi.fn(async () => ({ total: 0, streams: [] })),
  subscribeNvrEvents: vi.fn(() => () => {}),
  apiRequest: vi.fn(async (path: string) => path === '/users/me/preferences/dashboard'
    ? { layout: 1, slots: ['device:channel'] }
    : {}),
}));
vi.mock('$lib/api/settings', () => ({
  getStreamingSettings: vi.fn(async () => ({ default_protocol: 'webrtc' })),
}));
vi.mock('$lib/gb-channel-names', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/gb-channel-names')>(),
  loadGBChannelNames: vi.fn(async () => new Map()),
}));
vi.mock('../components/WebRTCPlayer.svelte', () => ({ default: () => {} }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it.each([
  [409, 'gb28181_play_provisioning', false],
  [500, 'gb28181_camera_failure', true],
] as const)('handles a real Ensure HTTP %s without mistaking provisioning for failure', async (status, error, showError) => {
  const jsonBody = vi.fn(async () => ({ error }));
  const request = vi.fn(async () => ({ ok: false, status, json: jsonBody }));
  vi.stubGlobal('fetch', request);
  const view = render(Dashboard);
  const cell = await view.findByRole('button', { name: new RegExp(camera.name) });
  await waitFor(() => expect(jsonBody).toHaveBeenCalledTimes(1));
  expect(request).toHaveBeenCalledWith('/api/gb28181/play', expect.objectContaining({
    method: 'POST',
    body: expect.stringContaining('"ensure":true'),
  }));
  await tick();
  if (showError) {
    expect(await view.findByText('GB28181 点播请求失败')).toBeTruthy();
  } else {
    expect(view.queryByText('GB28181 点播请求失败')).toBeNull();
    await fireEvent(cell, new CustomEvent('statechange', { bubbles: true, detail: { cameraId: camera.id, state: 'playing' } }));
    expect(view.queryByText('GB28181 点播请求失败')).toBeNull();
  }
});
