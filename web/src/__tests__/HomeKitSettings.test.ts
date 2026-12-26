import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { t, i18nState } from '$lib/i18n';
import HomeKitSettings from '$lib/components/HomeKitSettings.svelte';

vi.mock('lucide-svelte', () => ({ AlertTriangle: () => {}, QrCode: () => {} }));

afterEach(() => { cleanup(); vi.useRealTimers(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

const camera = {
  id: 'camera-1', name: 'Front door', app_name: 'security', stream_id: 'front', audio: false,
  enabled: true, sessions: 0,
};
const bridge = { enabled: true, running: true, paired: false, port: 51826 };
const catalog = [
  { stream_id: 'side', video_codec: 'H265' },
  { app_name: 'security', stream_id: 'front', name: 'Front door', video_codec: 'H264', audio_codec: 'Opus' },
];

async function mount({ accessories = [camera], supported = true, status = bridge, streams = catalog } = {}) {
  i18nState.currentLang = 'en';
  vi.stubGlobal('sessionStorage', { getItem: () => null });
  const config = { supported, accessories, bridge: { ...status } };
  const json = (data: unknown) => ({ ok: true, json: async () => data });
  const fetch = vi.fn(async (url: string, options: RequestInit) => {
    if (url.endsWith('/snapshot')) return { ok: true, blob: async () => new Blob(['frame'], { type: 'image/jpeg' }) };
    if (url.includes('/streams?')) {
      if (!streams.length) return json({ streams: null, total: 0 });
      const offset = Number(new URL(url, 'http://localhost').searchParams.get('offset'));
      return json({ streams: streams.slice(offset, offset + 1), total: streams.length });
    }
    if (url.endsWith('/setup')) return json({ pin: '111-22-333', qr: 'data:image/png;base64,AA==' });
    if (url.endsWith('/bridge')) {
      const { enabled } = JSON.parse(String(options.body));
      config.bridge = { ...config.bridge, enabled, running: enabled };
    } else if (options.method === 'PUT') {
      const saved = { ...camera, ...JSON.parse(String(options.body)) };
      config.accessories = [...config.accessories.filter(c => c.id !== saved.id), saved];
    } else if (options.method === 'DELETE') {
      config.accessories = config.accessories.filter(c => !url.endsWith('/' + c.id));
    } else if (url.endsWith('/reset')) {
      config.bridge = { ...config.bridge, paired: false };
    }
    return json({ ...config });
  });
  vi.stubGlobal('fetch', fetch);
  const view = render(HomeKitSettings);
  const toggle = (name: string) => view.getByRole('switch', { name }) as HTMLButtonElement;
  await waitFor(() => {
    if (supported) expect(toggle('HomeKit').disabled).toBe(false);
    else expect(view.getByText(t('homekit.unsupported'))).toBeTruthy();
  });
  const click = (key: string) => fireEvent.click(view.getByText(t(key)));
  const payload = () => JSON.parse(String(fetch.mock.calls.find(([, o]) => o.method === 'PUT')?.[1].body));
  return { ...view, fetch, click, config, payload, toggle };
}

describe('HomeKit bridge settings', () => {
  it('enables one bridge without automatically publishing streams or fetching the code', async () => {
    const view = await mount({ accessories: [], status: { ...bridge, enabled: false, running: false } });
    expect(view.getAllByRole('switch')).toHaveLength(1);
    expect(view.queryByText(t('homekit.show'))).toBeNull();
    await fireEvent.click(view.toggle('HomeKit'));
    await view.findByText(t('homekit.show'));
    expect(view.fetch).toHaveBeenCalledWith('/api/settings/homekit/bridge', expect.objectContaining({ method: 'PUT', body: '{"enabled":true}' }));
    await waitFor(() => expect(view.toggle(camera.name).getAttribute('aria-checked')).toBe('false'));
    expect(view.fetch.mock.calls.filter(([, o]) => o.method === 'PUT')).toHaveLength(1);
    expect(view.fetch.mock.calls.some(([url]) => url.endsWith('/setup'))).toBe(false);
  });

  it('paginates streams and shares a compatible one directly without asking for a name or pairing again', async () => {
    const view = await mount({ accessories: [], status: { ...bridge, paired: true } });
    expect(view.toggle('side').disabled).toBe(true);
    expect(view.getByText(t('homekit.codec'))).toBeTruthy();
    expect(view.queryByLabelText(t('homekit.name'))).toBeNull();
    await fireEvent.click(view.toggle(camera.name));
    await view.findByText(t('homekit.more'));
    expect(view.payload()).toEqual({
      app_name: 'security', stream_id: 'front', name: camera.name, enabled: true, audio: false,
    });
    expect(view.getByText(t('homekit.paired'))).toBeTruthy();
    expect(view.queryByText(t('homekit.show'))).toBeNull();
  });

  it('fits default names to 48 UTF-8 bytes without splitting characters', async () => {
    const name = 'A' + '门'.repeat(17);
    const view = await mount({ accessories: [], streams: [{ ...catalog[1], name }] });
    await fireEvent.click(view.getAllByRole('switch')[1]);
    expect(view.payload().name).toBe('A' + '门'.repeat(15));
  });

  it('re-enables an existing stream with its saved identity and audio settings', async () => {
    const view = await mount({ accessories: [{ ...camera, enabled: false, audio: true }] });
    await fireEvent.click(view.toggle(camera.name));
    expect(view.payload()).toMatchObject({ id: camera.id, enabled: true, audio: true });
  });

  it('accepts a null stream list from an empty NVR', async () => {
    const view = await mount({ accessories: [], streams: [] });
    expect(view.getByText(t('homekit.noStreams'))).toBeTruthy();
    expect(view.queryByRole('alert')).toBeNull();
    expect(view.fetch.mock.calls.filter(([url]) => url.includes('/streams?'))).toHaveLength(1);
  });

  it('offers one code for multiple cameras, only on demand, and hides it when the bridge pairs', async () => {
    const view = await mount({ accessories: [camera, { ...camera, id: 'second', stream_id: 'second', name: 'Second' }] });
    expect(view.getAllByText(t('homekit.show'))).toHaveLength(1);
    expect(view.fetch.mock.calls.some(([url]) => url.endsWith('/setup'))).toBe(false);
    await view.click('homekit.show');
    await view.findByText('111-22-333');
    expect(view.fetch).toHaveBeenCalledWith('/api/settings/homekit/setup', expect.objectContaining({ cache: 'no-store' }));
    expect(view.getByAltText(t('homekit.qr')).getAttribute('src')).toMatch(/^data:image\/png/);
    await view.click('homekit.hide');
    expect(view.queryByText('111-22-333')).toBeNull();
    vi.useFakeTimers();
    await view.click('homekit.show');
    await vi.advanceTimersByTimeAsync(0);
    expect(view.getByText('111-22-333')).toBeTruthy();
    view.config.bridge = { ...bridge, paired: true };
    await vi.advanceTimersByTimeAsync(4000);
    expect(view.queryByText('111-22-333')).toBeNull();
    expect(view.queryByText(t('homekit.show'))).toBeNull();
    expect(view.getByText(t('homekit.paired'))).toBeTruthy();
  });

  it('clears pairing details on page exit and after two minutes without pairing', async () => {
    const view = await mount();
    await view.click('homekit.show');
    await view.findByText('111-22-333');
    await fireEvent(window, new Event('pagehide'));
    expect(view.queryByText('111-22-333')).toBeNull();
    vi.useFakeTimers();
    await fireEvent(window, new Event('pageshow'));
    await view.click('homekit.show');
    await vi.advanceTimersByTimeAsync(119999);
    expect(view.getByText('111-22-333')).toBeTruthy();
    await vi.advanceTimersByTimeAsync(1);
    expect(view.queryByText('111-22-333')).toBeNull();
    await vi.advanceTimersByTimeAsync(8000);
    expect(view.fetch.mock.calls.filter(([url]) => url.endsWith('/setup'))).toHaveLength(2);
  });

  it('does not reveal a late pairing code after leaving the page', async () => {
    const view = await mount();
    const pending = Promise.withResolvers<{ pin: string; qr: string }>();
    view.fetch.mockResolvedValueOnce({ ok: true, json: () => pending.promise });
    await view.click('homekit.show');
    const request = view.fetch.mock.calls.at(-1)?.[1];
    await fireEvent(window, new Event('pagehide'));
    expect(request?.signal?.aborted).toBe(true);
    pending.resolve({ pin: '111-22-333', qr: 'data:image/png;base64,AA==' });
    await waitFor(() => expect(view.toggle('HomeKit').disabled).toBe(false));
    expect(view.queryByText('111-22-333')).toBeNull();
  });

  it('refreshes the viewer count, stops on page exit and preserves edits', async () => {
    const view = await mount({ status: { ...bridge, paired: true } });
    await fireEvent(window, new Event('pagehide'));
    vi.useFakeTimers();
    const initial = view.fetch.mock.calls.length;
    await vi.advanceTimersByTimeAsync(8000);
    expect(view.fetch.mock.calls).toHaveLength(initial);
    await fireEvent(window, new Event('pageshow'));
    view.config.accessories = [{ ...camera, sessions: 1 }];
    await vi.advanceTimersByTimeAsync(4000);
    expect(view.container.textContent).toContain(t('homekit.sessions', { count: 1 }));
    expect(view.fetch.mock.calls.filter(([url]) => url.includes('/streams?'))).toHaveLength(2);
    await view.click('homekit.more');
    const name = view.getByLabelText(t('homekit.name')) as HTMLInputElement;
    await fireEvent.input(name, { target: { value: 'Entrance' } });
    await vi.advanceTimersByTimeAsync(8000);
    expect(name.value).toBe('Entrance');
  });

  it('prevents a slow status poll from overriding a manual disable', async () => {
    const view = await mount();
    await fireEvent(window, new Event('pagehide'));
    vi.useFakeTimers();
    await fireEvent(window, new Event('pageshow'));
    const pending = Promise.withResolvers<typeof view.config>();
    view.fetch.mockResolvedValueOnce({ ok: true, json: () => pending.promise });
    await vi.advanceTimersByTimeAsync(4000);
    const poll = view.fetch.mock.calls.at(-1)?.[1].signal;
    const requests = view.fetch.mock.calls.length;
    await vi.advanceTimersByTimeAsync(8000);
    expect(view.fetch.mock.calls).toHaveLength(requests);
    await fireEvent.click(view.toggle('HomeKit'));
    expect(poll?.aborted).toBe(true);
    pending.resolve({ supported: true, accessories: [camera], bridge });
    await vi.advanceTimersByTimeAsync(8000);
    expect(view.toggle('HomeKit').getAttribute('aria-checked')).toBe('false');
    expect(view.fetch.mock.calls).toHaveLength(requests + 1);
  });

  it('tests a snapshot on demand with authentication and releases the image on close or page exit', async () => {
    const view = await mount();
    expect(view.queryByText(t('homekit.snapshot'))).toBeNull();
    await view.click('homekit.more');
    const create = vi.fn(() => 'blob:front');
    const revoke = vi.fn();
    vi.stubGlobal('URL', { createObjectURL: create, revokeObjectURL: revoke });
    vi.stubGlobal('sessionStorage', { getItem: () => btoa('admin:test') });
    expect(view.fetch.mock.calls.some(([url]) => url.endsWith('/snapshot'))).toBe(false);
    await view.click('homekit.snapshot');
    const alt = t('homekit.snapshotAlt', { name: camera.name });
    const image = await view.findByAltText(alt);
    expect(image.getAttribute('src')).toBe('blob:front');
    expect(view.fetch).toHaveBeenCalledWith('/api/settings/homekit/camera-1/snapshot', expect.objectContaining({
      cache: 'no-store', headers: { Authorization: 'Basic ' + btoa('admin:test') },
    }));
    await view.click('homekit.closeSnapshot');
    expect(view.queryByAltText(alt)).toBeNull();
    expect(revoke).toHaveBeenCalledWith('blob:front');
    await view.click('homekit.snapshot');
    await view.findByAltText(alt);
    await fireEvent(window, new Event('pagehide'));
    expect(view.queryByAltText(alt)).toBeNull();
    expect(revoke).toHaveBeenCalledTimes(2);
  });

  it('aborts a pending snapshot and ignores its late result', async () => {
    const view = await mount();
    await view.click('homekit.more');
    const create = vi.fn();
    vi.stubGlobal('URL', { createObjectURL: create });
    const frame = Promise.withResolvers<Blob>();
    view.fetch.mockResolvedValueOnce({ ok: true, blob: () => frame.promise });
    await view.click('homekit.snapshot');
    const request = view.fetch.mock.calls.at(-1)?.[1];
    await view.click('common.cancel');
    expect(request?.signal?.aborted).toBe(true);
    frame.resolve(new Blob(['frame'], { type: 'image/jpeg' }));
    await Promise.resolve();
    expect(create).not.toHaveBeenCalled();
    expect(view.queryByRole('img')).toBeNull();
  });

  it('shows a localized failure when the snapshot source is unavailable', async () => {
    const view = await mount();
    await view.click('homekit.more');
    view.fetch.mockResolvedValueOnce({ ok: false, status: 503 });
    await view.click('homekit.snapshot');
    expect((await view.findByRole('alert')).textContent).toBe(t('homekit.snapshotFailed'));
  });

  it('keeps identity immutable on edit, validates name length and never sends runtime fields', async () => {
    const view = await mount();
    await view.click('homekit.more');
    const name = view.getByLabelText(t('homekit.name'));
    await fireEvent.input(name, { target: { value: '门'.repeat(17) } });
    expect((view.getByText(t('common.save')) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.input(name, { target: { value: 'Entrance' } });
    await view.click('homekit.audio');
    await view.click('common.save');
    await view.findByText('Entrance');
    expect(view.payload()).toEqual({
      id: camera.id, app_name: 'security', stream_id: 'front', name: 'Entrance', enabled: true, audio: true,
    });
  });

  it('allows disabling a saved camera missing from the catalog, and hides pairing on a stopped bridge', async () => {
    const view = await mount({ streams: [], status: { ...bridge, running: false } });
    expect(view.queryByText(t('homekit.show'))).toBeNull();
    await fireEvent.click(view.toggle(camera.name));
    expect(view.payload()).toMatchObject({ stream_id: camera.stream_id, id: camera.id, enabled: false });
    await waitFor(() => expect(view.toggle(camera.name).getAttribute('aria-checked')).toBe('false'));
    expect(view.toggle(camera.name).disabled).toBe(true);
  });

  it('confirms bridge-wide reset and only deletes the selected stream from HomeKit', async () => {
    const view = await mount({ status: { ...bridge, paired: true } });
    expect(view.queryByText(t('homekit.reset'))).toBeNull();
    await view.click('homekit.advanced');
    await view.click('homekit.reset');
    await view.click('common.cancel');
    expect(view.fetch.mock.calls.some(([, o]) => o.method === 'POST')).toBe(false);
    await view.click('homekit.reset');
    await view.click('common.confirm');
    await view.findByText(t('homekit.unpaired'));
    expect(view.fetch).toHaveBeenCalledWith('/api/settings/homekit/reset', expect.objectContaining({ method: 'POST' }));
    await view.click('homekit.more');
    await view.click('common.delete');
    expect(view.fetch.mock.calls.some(([, o]) => o.method === 'DELETE')).toBe(false);
    await view.click('common.confirm');
    await waitFor(() => expect(view.toggle(camera.name).getAttribute('aria-checked')).toBe('false'));
    expect(view.fetch).toHaveBeenCalledWith('/api/settings/homekit/camera-1', expect.objectContaining({ method: 'DELETE' }));
  });

  it('does not offer to publish on unsupported engines', async () => {
    const view = await mount({ supported: false });
    expect(view.fetch).toHaveBeenCalledTimes(1);
    expect(view.queryByRole('switch')).toBeNull();
  });
});
