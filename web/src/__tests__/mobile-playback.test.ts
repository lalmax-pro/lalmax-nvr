import { expect, it, vi } from 'vitest';
import { createHlsConfig } from '$lib/hls-config';
import { isAppMediaURL } from '$lib/media-origin';

vi.mock('$lib/api', () => ({ getCredentials: () => ({ username: 'test', password: 'demo' }) }));

it('recognizes the app origin including its matching websocket transport', () => {
  expect(isAppMediaURL('/api/streams/demo/stream.flv')).toBe(true);
  expect(isAppMediaURL(location.origin.replace(/^http/, 'ws') + '/live/demo.flv')).toBe(true);
  expect(isAppMediaURL('//media.example/live/demo.flv')).toBe(false);
  expect(isAppMediaURL('ws://media.example/live/demo.flv')).toBe(false);
  expect(isAppMediaURL('http://[invalid')).toBe(false);
});

it.each(['playlist.m3u8', 'init.mp4', 'segment.m4s'])('authenticates only local replay requests for %s', file => {
  const config = createHlsConfig();
  for (const origin of [location.origin, 'https://media.example']) {
    const url = origin + '/api/cameras/cam/playback/' + file;
    const xhr = { readyState: 1, setRequestHeader: vi.fn() };
    config.xhrSetup!(xhr as unknown as XMLHttpRequest, url);
    const req = config.fetchSetup!({ url } as Parameters<NonNullable<typeof config.fetchSetup>>[0], {});
    expect(xhr.setRequestHeader.mock.calls.some(([key]) => key === 'Authorization')).toBe(origin === location.origin);
    expect(req.headers.has('Authorization')).toBe(origin === location.origin);
  }
});
