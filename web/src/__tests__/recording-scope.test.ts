import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import { t } from '$lib/i18n';
import Recordings from '../routes/Recordings.svelte';
import { apiRequest } from '$lib/api/client';
import { listRecordings, getRecordingsTimeline, getVodPlaylistUrl, getVodExportUrl } from '$lib/api/recordings';

const loadSource = vi.hoisted(() => vi.fn());
const events = vi.hoisted(() => new Map<string, (name: string, data: unknown) => void>());
vi.mock('hls.js', () => ({
  default: class {
    static isSupported() { return true; }
    static Events = { LEVEL_LOADED: 'level', MANIFEST_PARSED: 'parsed', ERROR: 'error' };
    static ErrorDetails = { FRAG_LOAD_ERROR: 'frag' };
    loadSource = loadSource;
    attachMedia() {}
    on(name: string, handler: (name: string, data: unknown) => void) { events.set(name, handler); }
    destroy() { events.clear(); }
  },
}));

vi.mock('$lib/api/client', async original => ({
  ...await original<typeof import('$lib/api/client')>(),
  apiRequest: vi.fn(async () => ({ entries: [], recordings: [] })),
  getCredentials: () => null,
}));
vi.mock('$lib/api', async original => ({
  ...await original<typeof import('$lib/api')>(),
  listCameras: async () => [{ id: 'cam', name: 'old', archived: true, protocol: 'rtsp' }],
  listRecordingSources: async () => [{ id: 'cam', kind: 'camera', stream_id: 'latest', archived: true }],
  getDeviceGroupTree: async () => [],
  listEvents: async () => ({ events: [] }),
}));
vi.mock('$lib/gb-channel-names', () => ({
  loadGBChannelNames: async () => new Map(),
  cameraDisplayName: () => 'old',
}));

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.clearAllMocks(); });

it('keeps archived camera history across bindings on the actual recordings page', async () => {
  const view = render(Recordings);
  await waitFor(() => {
    const urls = vi.mocked(apiRequest).mock.calls.map(([path]) => new URL(path, 'http://localhost'));
    for (const path of ['/recordings', '/recordings/timeline']) {
      const requests = urls.filter(u => u.pathname === path);
      expect(requests).toHaveLength(1);
      expect(requests[0].searchParams.get('archived')).toBe('true');
      expect(requests[0].searchParams.has('stream_id')).toBe(false);
    }
  });
  const slider = view.getByRole('slider', { name: 'Timeline' });
  vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 240, 48));
  await fireEvent.click(slider, { altKey: true, clientX: 10 });
  await fireEvent.click(slider, { altKey: true, shiftKey: true, clientX: 20 });
  const open = vi.spyOn(window, 'open').mockReturnValue(null);
  await fireEvent.click(view.getByText(t('recordings.page.export')));
  expect(open).toHaveBeenCalledWith(expect.stringMatching(/export\.m3u8.*archived=true/), '_blank');
  await fireEvent.click(view.getByText(t('recordings.continuousPlay')));
  await waitFor(() => expect(loadSource).toHaveBeenCalledWith(expect.stringMatching(/playlist\.m3u8.*archived=true/)));
});

it('applies the same explicit stream scope to list, timeline, playback and export', async () => {
  const scope = { archived: true, stream_id: 'a&b' };
  await listRecordings({ camera_id: 'cam', ...scope });
  await getRecordingsTimeline('cam', 'a', 'b', undefined, scope);
  const paths = vi.mocked(apiRequest).mock.calls.map(([path]) => path);
  paths.push(getVodPlaylistUrl('cam', 'a', 'b', scope), getVodExportUrl('cam', 'a', 'b', scope));
  expect(paths).toHaveLength(4);
  for (const path of paths) {
    const q = new URL(path, 'http://localhost').searchParams;
    expect(q.get('archived')).toBe('true');
    expect(q.get('stream_id')).toBe('a&b');
  }
});

it('clears export marks on date changes and limits elapsed time on a fall-back day', async () => {
  const view = render(Recordings);
  await waitFor(() => expect(apiRequest).toHaveBeenCalled());
  const date = view.container.querySelector('#date-select')!;
  await fireEvent.input(date, { target: { value: '2026-11-01' } });
  const slider = view.getByRole('slider', { name: 'Timeline' });
  const hours = (+new Date(2026,10,2) - +new Date(2026,10,1)) / 3600000;
  vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, hours*100, 48));
  const open = vi.spyOn(window, 'open').mockReturnValue(null);
  const submit = () => fireEvent.click(view.getByText(t('recordings.page.export')));
  const mark = async (a:number,b:number) => {
    await fireEvent.click(slider, { altKey:true, clientX:a*100 });
    await fireEvent.click(slider, { altKey:true, shiftKey:true, clientX:b*100 });
  };
  if (hours === 25) {
    await mark(0,24.5);
    await submit();
    expect(open).not.toHaveBeenCalled();
    await mark(0,24);
    await submit();
    expect(open).toHaveBeenCalledOnce();
    open.mockClear();
    await fireEvent.input(date, { target: { value: '2026-10-31' } });
    await fireEvent.input(date, { target: { value: '2026-11-01' } });
  }
  await mark(hours-0.75,hours-0.25);
  await submit();
  expect(open).toHaveBeenCalledOnce();
  await fireEvent.input(date, { target: { value: '2026-11-02' } });
  await submit();
  expect(open).toHaveBeenCalledOnce();
});

it.each(['plan', 'stream'])('does not use the logical %s ID as a physical stream filter', async kind => {
  const api = await import('$lib/api');
  vi.spyOn(api, 'listRecordingSources').mockResolvedValue([{ id: 'feed', name: 'feed', kind: kind as 'plan' | 'stream', stream_id: 'feed', enabled: true }]);
  const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  const view = render(Recordings);
  await fireEvent.click(await view.findByText('feed'));
  await waitFor(() => {
    const urls = vi.mocked(apiRequest).mock.calls.map(([path]) => new URL(path, 'http://localhost'));
    for (const path of ['/recordings', '/recordings/timeline']) {
      const q = urls.filter(u => u.pathname === path).at(-1)?.searchParams;
      expect(q?.get('camera_id')).toBe('feed');
      expect(q?.has('stream_id')).toBe(false);
    }
  });
  const slider = view.getByRole('slider', { name: 'Timeline' });
  vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 240, 48));
  await fireEvent.click(slider, { altKey: true, clientX: 10 });
  await fireEvent.click(slider, { altKey: true, shiftKey: true, clientX: 20 });
  const open = vi.spyOn(window, 'open').mockReturnValue(null);
  await fireEvent.click(view.getByText(t('recordings.page.export')));
  await fireEvent.click(view.getByText(t('recordings.continuousPlay')));
  await waitFor(() => expect(loadSource).toHaveBeenCalled());
  for (const url of [open.mock.calls[0][0], loadSource.mock.calls[0][0]]) {
    expect(String(url)).toContain('feed');
    expect(String(url)).not.toContain('stream_id=');
  }

  const video = view.container.querySelector('video')!;
  Object.defineProperty(video, 'readyState', { value: 1 });
  const start = new URL(loadSource.mock.calls[0][0], 'http://localhost').searchParams.get('start')!;
  const at = Date.parse(start);
  function manifest(merged: boolean) {
    events.get('parsed')!('parsed', {});
    const fragments = [0, 1].map(i => ({
      start: i * 60, duration: 60, programDateTime: at + i * 60000,
      relurl: '/api/cameras/feed/playback/' + (merged ? 'new' : ['A', 'B'][i]) +
        '/f' + (merged && i ? '60-119' : '0-59') + '.m4s' + (merged ? '?resume_from=A' : ''),
    }));
    events.get('level')!('level', { details: { fragments } });
  }
  manifest(false);
  video.currentTime = 12.5;
  await fireEvent.timeUpdate(video);
  play.mockClear();
  events.get('error')!('error', { fatal: true, details: 'frag', response: { code: 404 } });
  video.currentTime = 0;
  await fireEvent.emptied(video);
  await waitFor(() => expect(loadSource).toHaveBeenCalledTimes(2));
  const retry = new URL(loadSource.mock.calls[1][0], 'http://localhost');
  expect(retry.searchParams.has('stream_id')).toBe(false);
  expect(retry.searchParams.get('resume_from')).toBe('A');
  expect(retry.searchParams.get('resume_ms')).toBe(String(at + 12500));
  manifest(true);
  expect(video.currentTime).toBe(12.5);
  expect(play).toHaveBeenCalledOnce();
});
