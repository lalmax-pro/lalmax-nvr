import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { get } from 'svelte/store';
import { toasts } from '$lib/toast';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import Devices from '../routes/Devices.svelte';
import {
  deleteGB28181Device, listCameras, listGB28181Devices, playGB28181Stream, startCamera, stopCamera, stopGB28181Stream,
  type Camera, type GB28181Channel,
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/api')>(),
  listCameras: vi.fn(),
  listGB28181Devices: vi.fn(),
  deleteGB28181Device: vi.fn().mockResolvedValue(undefined),
  playGB28181Stream: vi.fn(),
  stopGB28181Stream: vi.fn(),
  startCamera: vi.fn().mockResolvedValue(undefined),
  stopCamera: vi.fn().mockResolvedValue(undefined),
  getHealthStatus: vi.fn().mockResolvedValue({}),
  listArchives: vi.fn().mockResolvedValue({ archives: [] }),
  listProtocols: vi.fn().mockResolvedValue([]),
  xiaomiDevices: vi.fn().mockResolvedValue({ devices: [] }),
  subscribeNvrEvents: vi.fn(() => () => {}),
}));

let playing: boolean;
let online: boolean;
let mediaActive: boolean | undefined;
let mediaStopped: boolean | undefined;
let playRequested: boolean;
let stopState: GB28181Channel['stop_state'];
let cleanupRetryable: boolean;
const camera = { id: 'device:channel', name: 'Channel camera', protocol: 'gb28181', enabled: true };

beforeEach(() => {
  playing = true;
  online = true;
  mediaActive = undefined;
  mediaStopped = undefined;
  playRequested = false;
  stopState = undefined;
  cleanupRetryable = false;
  vi.clearAllMocks();
  toasts.set([]);
  vi.mocked(listCameras).mockResolvedValue([]);
  vi.mocked(listGB28181Devices).mockImplementation(async () => ({
    devices: [{
      device_id: 'device', is_online: online, address: 'local',
      channels: [{ channel_id: 'channel', is_playing: playing, media_active: mediaActive ?? playing, media_stopped: mediaStopped, play_requested: playRequested, stop_state: stopState, cleanup_pending: cleanupRetryable }],
    }],
  }));
  vi.mocked(stopGB28181Stream).mockImplementation(async () => {
    playing = false;
    playRequested = false;
    return { status: 'stopped' };
  });
  vi.mocked(playGB28181Stream).mockImplementation(async () => {
    playing = true;
    return { ssrc: 'new-session', stream_id: 'device:channel' };
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  cleanup();
});

it('displays an active dialog with no recorder and permits stop and play without a camera', async () => {
  const view = render(Devices, { initialTab: 'gb28181' });
  expect(await view.findByText('播放中')).toBeTruthy();
  expect(view.getByText('媒体有数据')).toBeTruthy();
  expect(view.getByText('未录像')).toBeTruthy();
  await fireEvent.click(view.getByTitle('停止推流'));
  expect(await view.findByText('未点播')).toBeTruthy();
  expect(stopGB28181Stream).toHaveBeenCalledWith('device', 'channel');
  await fireEvent.click(view.getByTitle('开始推流'));
  expect(await view.findByText('播放中')).toBeTruthy();
  expect(playGB28181Stream).toHaveBeenCalledWith({ device_id: 'device', channel_id: 'channel' });
});

it('reports a SIP dialog without media as waiting for video, not playing', async () => {
  mediaActive = false;
  const view = render(Devices, { initialTab: 'gb28181' });
  expect(await view.findByText('等待视频')).toBeTruthy();
  expect(view.queryByText('播放中')).toBeNull();
});

it('allows the operator to cancel automatic recovery while the device is offline', async () => {
  online = false;
  playing = false;
  playRequested = true;
  const view = render(Devices, { initialTab: 'gb28181' });
  expect(await view.findByText('等待设备上线')).toBeTruthy();
  const stop = view.getByTitle('停止推流') as HTMLButtonElement;
  expect(stop.disabled).toBe(false);
  await fireEvent.click(stop);
  expect(await view.findByText('未点播')).toBeTruthy();
  expect(stopGB28181Stream).toHaveBeenCalledWith('device', 'channel');
  expect(playGB28181Stream).not.toHaveBeenCalled();
});

it('restarts the SIP session once and never uses Camera start/stop', async () => {
  const view = render(Devices, { initialTab: 'gb28181' });
  const restart = await view.findByTitle('重启推流');
  await Promise.all([fireEvent.click(restart), fireEvent.click(restart)]);
  await waitFor(() => expect(playGB28181Stream).toHaveBeenCalledTimes(1));
  expect(stopGB28181Stream).toHaveBeenCalledTimes(1);
  expect(vi.mocked(stopGB28181Stream).mock.invocationCallOrder[0])
    .toBeLessThan(vi.mocked(playGB28181Stream).mock.invocationCallOrder[0]);
  expect(startCamera).not.toHaveBeenCalled();
  expect(stopCamera).not.toHaveBeenCalled();
});

it('refreshes server state after a failed stop and does not play again', async () => {
  const view = render(Devices, { initialTab: 'gb28181' });
  vi.mocked(stopGB28181Stream).mockRejectedValueOnce(new Error('BYE rejected'));
  const restart = await view.findByTitle('重启推流') as HTMLButtonElement;
  const previousQueries = vi.mocked(listGB28181Devices).mock.calls.length;
  await fireEvent.click(restart);
  await waitFor(() => expect(listGB28181Devices).toHaveBeenCalledTimes(previousQueries + 2));
  await waitFor(() => expect(restart.disabled).toBe(false));
  expect(view.getByText('播放中')).toBeTruthy();
  expect(playGB28181Stream).not.toHaveBeenCalled();
});

it.each([
  ['stopped', '未录像'],
  ['paused', '录像暂停'],
  ['recording', '录像中'],
] as const)('shows %s recording status without manual recording controls', async (status, label) => {
  playing = false;
  vi.mocked(listCameras).mockResolvedValue([{ ...camera, status } as Camera]);
  const view = render(Devices, { initialTab: 'gb28181' });
  expect(await view.findByText(label)).toBeTruthy();
  for (const title of ['开始录制', '停止录制', '暂停录制', '恢复录制', '重启录像']) {
    expect(view.queryByTitle(title)).toBeNull();
  }
  expect(view.getByTitle('开始推流')).toBeTruthy();
  expect(view.getByTitle('重启推流')).toBeTruthy();
});

it('shows pending SIP cleanup after Stop and blocks play without changing recording status', async () => {
  vi.mocked(stopGB28181Stream).mockImplementationOnce(async () => {
    playing = false;
    stopState = 'cleanup_pending';
    throw new Error('gb28181_cleanup_pending');
  });
  vi.mocked(listCameras).mockResolvedValue([{ ...camera, status: 'recording' } as Camera]);
  const view = render(Devices, { initialTab: 'gb28181' });
  await fireEvent.click(await view.findByTitle('停止推流'));
  expect(await view.findByText('会话清理待完成')).toBeTruthy();
  expect(view.getByText('未检测到媒体')).toBeTruthy();
  expect(view.getByText('录像中')).toBeTruthy();
  expect((view.getByTitle('开始推流') as HTMLButtonElement).disabled).toBe(true);
  expect((view.getByTitle('重启推流') as HTMLButtonElement).disabled).toBe(true);
  expect(playGB28181Stream).not.toHaveBeenCalled();
});

it.each([false, true])('reports offline receiver state separately from pending BYE (stopped=%s)', async (stopped) => {
  online = false;
  playing = false;
  mediaStopped = stopped;
  stopState = 'stop_pending';
  cleanupRetryable = true;
  vi.stubGlobal('confirm', vi.fn(() => true));
  const view = render(Devices, { initialTab: 'gb28181' });
  expect(await view.findByText(stopped ? '本地已停流' : '停止中')).toBeTruthy();
  expect((view.getByTitle('开始推流') as HTMLButtonElement).disabled).toBe(true);
  if (stopped) {
    await fireEvent.click(view.getByRole('button', { name: '移除离线设备' }));
    await waitFor(() => expect(deleteGB28181Device).toHaveBeenCalledWith('device'));
  }
});

it('sends an explicit Stop even when the device directory cannot be fetched', async () => {
  const view = render(Devices, { initialTab: 'gb28181' });
  const stop = await view.findByTitle('停止推流');
  vi.mocked(listGB28181Devices).mockRejectedValueOnce(new Error('directory unavailable'));
  await fireEvent.click(stop);
  await waitFor(() => expect(stopGB28181Stream).toHaveBeenCalledWith('device', 'channel'));
  expect(playGB28181Stream).not.toHaveBeenCalled();
});

it('offers a Stop retry for a failed receiver and re-enables play after cleanup', async () => {
  playing = false;
  stopState = 'cleanup_failed';
  cleanupRetryable = true;
  vi.mocked(stopGB28181Stream).mockImplementationOnce(async () => {
    stopState = 'stopped';
    cleanupRetryable = false;
    return { status: 'stopped' };
  });
  const view = render(Devices, { initialTab: 'gb28181' });
  const retry = await view.findByRole('button', { name: '重试清理' });
  expect((view.getByTitle('开始推流') as HTMLButtonElement).disabled).toBe(true);
  await fireEvent.click(retry);
  await waitFor(() => expect(view.queryByRole('button', { name: '重试清理' })).toBeNull());
  expect(stopGB28181Stream).toHaveBeenCalledWith('device', 'channel');
  await waitFor(() => expect((view.getByTitle('开始推流') as HTMLButtonElement).disabled).toBe(false));
});

it.each([false, true])('reports local stop without guessing whether play is unblocked (expired=%s)', async (expired) => {
  playing = false;
  stopState = 'cleanup_failed';
  cleanupRetryable = true;
  const api = await vi.importActual<typeof import('$lib/api/gb28181')>('$lib/api/gb28181');
  vi.mocked(stopGB28181Stream).mockImplementationOnce(api.stopGB28181Stream);
  const send = vi.fn(async () => {
    // The same Stop response can be sent while the record is still present.
    stopState = expired ? 'stopped' : 'cleanup_failed';
    cleanupRetryable = false;
    return new Response(JSON.stringify({
      error: 'gb28181_cleanup_failed', state: 'cleanup_failed',
      media_stopped: true, dialog_closed: false, retryable: false,
    }), { status: 500, headers: { 'Content-Type': 'application/json' } });
  });
  vi.stubGlobal('fetch', send);
  const view = render(Devices, { initialTab: 'gb28181' });
  await fireEvent.click(await view.findByRole('button', { name: '重试清理' }));
  await waitFor(() => expect(get(toasts)).toEqual([
    expect.objectContaining({ type: 'warning', message: '本地推流已停止，但设备未确认结束会话' }),
  ]));
  expect(send).toHaveBeenCalledWith(expect.stringMatching(/\/gb28181\/stop$/), expect.objectContaining({ method: 'POST' }));
  await waitFor(() => expect(view.queryByRole('button', { name: '重试清理' })).toBeNull());
  await waitFor(() => expect((view.getByTitle('开始推流') as HTMLButtonElement).disabled).toBe(!expired));
});
