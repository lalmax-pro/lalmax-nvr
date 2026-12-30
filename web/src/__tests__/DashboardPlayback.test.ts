import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import Dashboard from '../routes/Dashboard.svelte';

const createPlayer = vi.hoisted(() => vi.fn(() => ({
  attachMediaElement() {}, load() {}, play: async () => {}, on() {},
  pause() {}, unload() {}, detachMediaElement() {}, destroy() {},
})));
const loadSource = vi.hoisted(() => vi.fn());
const settings = vi.hoisted(() => ({ default_protocol: 'flv' }));
vi.mock('mpegts.js', () => ({
  default: { isSupported: () => true, createPlayer, Events: {} },
}));
vi.mock('hls.js', () => ({
  default: class {
    static isSupported() { return true; }
    static Events = {};
    on() {}
    loadSource = loadSource;
    attachMedia() {}
    destroy() {}
  },
}));
vi.mock('$lib/api', async importOriginal => ({
  ...await importOriginal<typeof import('$lib/api')>(),
  getDashboardCameras: async () => [{ id: 'cam', name: 'Lobby', stream_id: 'main:01', protocol: 'rtsp', enabled: true }],
  listProtocols: async () => [],
  listStreams: async () => ({ total: 0, streams: [] }),
  subscribeNvrEvents: () => () => {},
  getAuthHeader: () => 'Basic demo',
  apiRequest: async (path: string) => path === '/users/me/preferences/dashboard'
    ? { layout: 1, slots: ['cam'] }
    : { protocols: [
      { Protocol: 'flv', Available: true, PlayURL: 'http://media.example/live/cam.flv' },
      { Protocol: 'ws-flv', Available: true, PlayURL: 'ws://media.example/live/cam.flv' },
    ] },
}));
vi.mock('$lib/api/settings', () => ({ getStreamingSettings: async () => settings }));
vi.mock('$lib/gb-channel-names', async importOriginal => ({
  ...await importOriginal<typeof import('$lib/gb-channel-names')>(),
  loadGBChannelNames: async () => new Map(),
}));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it.each([
  ['flv', '/api/streams/main%3A01/stream.flv?quality=sub'],
  ['ws-flv', `ws://${location.host}/api/streams/main%3A01/stream.flv?quality=sub&token=demo`],
])('uses the correct %s route and lets FLV headers determine track presence', async (protocol, url) => {
  settings.default_protocol = protocol;
  render(Dashboard);
  await waitFor(() => expect(createPlayer).toHaveBeenCalled());
  expect(createPlayer).toHaveBeenCalledWith(
    { type: 'flv', isLive: true, url, cors: false },
    expect.objectContaining({ headers: protocol === 'flv' ? { Authorization: 'Basic demo' } : undefined }),
  );
});

it('opens the last 30 seconds via the VOD loader without credentials in the URL', async () => {
  settings.default_protocol = 'flv';
  const view = render(Dashboard);
  const replay = await view.findByRole('button', { name: /即时回放|Instant replay/ });
  const dialog = view.container.querySelector('dialog')!;
  dialog.showModal = () => dialog.setAttribute('open', '');
  await fireEvent.click(replay);
  await waitFor(() => expect(loadSource).toHaveBeenCalledTimes(1));
  const url = new URL(loadSource.mock.calls[0][0], location.href);
  expect(url.pathname).toBe('/api/cameras/cam/playback/playlist.m3u8');
  expect([...url.searchParams.keys()]).toEqual(['start', 'end']);
  expect(Date.parse(url.searchParams.get('end')!) - Date.parse(url.searchParams.get('start')!)).toBe(30_000);
  expect(dialog.querySelector('video')?.hasAttribute('playsinline')).toBe(true);
  await fireEvent(dialog, new Event('close'));
  expect(dialog.querySelector('video')).toBeNull();
});
