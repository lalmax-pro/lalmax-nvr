import { act, cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import AIDetection from '../routes/AIDetection.svelte';
import {
  getAiStatus, getMultimodalStatus, listAiAnalyses, listAiDetections, listCameras,
  subscribeAiEvents, subscribeMultimodalEvents,
} from '$lib/api';
import type { AiDetection, AiDetectionEvent, AiDetectionHistoryResponse, AiStatusResponse, MultimodalStatus } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/api')>(),
  getAiStatus: vi.fn(),
  getMultimodalStatus: vi.fn(),
  listAiAnalyses: vi.fn(),
  listAiDetections: vi.fn(),
  listCameras: vi.fn(),
  subscribeAiEvents: vi.fn(),
  subscribeMultimodalEvents: vi.fn(),
}));

vi.mock('$lib/gb-channel-names', () => ({
  loadGBChannelNames: vi.fn(async () => new Map()),
  cameraDisplayName: (_: Map<string, string>, camera: { name: string }) => camera.name,
}));

const detectionStatus: AiStatusResponse = { available: true, backend: 'webhook', reason: '' };
const multimodalEnabled: MultimodalStatus = { active_provider: 'openai', providers: { openai: true } };
// The API returns this smaller response when no multimodal manager is configured.
const multimodalDisabled = { enabled: false, provider: '', reason: '多模态分析未配置' } as unknown as MultimodalStatus;
const closeDetection = vi.fn();
const closeMultimodal = vi.fn();
const frameTime = Date.parse('2026-12-01T10:00:00Z');

function object(label = 'person', confidence = 0.98, track_id?: number): AiDetection {
  return { label, confidence, track_id, box: [0, 0, 1, 1] };
}

function frame(camera_id = 'door', timestamp: number | undefined = frameTime, detections = [object()], pts = 1, image_url?: string): AiDetectionEvent {
  return { camera_id, timestamp, detections, pts, image_url };
}

function history(detections: AiDetectionEvent[]): AiDetectionHistoryResponse {
  return { detections, total: detections.length };
}

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(getAiStatus).mockResolvedValue(detectionStatus);
  vi.mocked(getMultimodalStatus).mockResolvedValue(multimodalDisabled);
  vi.mocked(listCameras).mockResolvedValue([
    { id: 'door', name: 'Entrance', protocol: 'rtsp', url: '', enabled: true },
    { id: 'yard', name: 'Yard', protocol: 'rtsp', url: '', enabled: true },
  ]);
  vi.mocked(listAiAnalyses).mockResolvedValue({ analyses: [], total: 0 });
  vi.mocked(listAiDetections).mockResolvedValue(history([frame()]));
  vi.mocked(subscribeAiEvents).mockReturnValue(closeDetection);
  vi.mocked(subscribeMultimodalEvents).mockReturnValue(closeMultimodal);
});

afterEach(cleanup);

describe('AI Analysis live subscriptions', () => {
  it('subscribes to detections and renders history while multimodal analysis is disabled', async () => {
    const view = render(AIDetection);
    await view.findByText('Webhook 推送');
    const summary = within(await view.findByRole('region', { name: '帧内统计' }));
    expect(summary.getByText('帧内人数').nextElementSibling?.textContent).toBe('1');
    expect(getMultimodalStatus).toHaveBeenCalledTimes(1);
    expect(subscribeAiEvents).toHaveBeenCalledTimes(1);
    expect(subscribeMultimodalEvents).not.toHaveBeenCalled();
  });

  it('reconciles independently on refresh and cleans up each active stream', async () => {
    const view = render(AIDetection);
    await view.findByText('Webhook 推送');
    const refresh = view.getByRole('button', { name: '刷新 AI 状态' });

    vi.mocked(getMultimodalStatus).mockResolvedValue(multimodalEnabled);
    await fireEvent.click(refresh);
    expect(await view.findByText('openai')).toBeTruthy();
    expect(subscribeMultimodalEvents).toHaveBeenCalledTimes(1);
    expect(subscribeAiEvents).toHaveBeenCalledTimes(2);
    expect(closeDetection).toHaveBeenCalledTimes(1);
    expect(closeDetection.mock.invocationCallOrder[0]).toBeLessThan(subscribeAiEvents.mock.invocationCallOrder[1]);

    vi.mocked(getAiStatus).mockResolvedValue({ available: false, backend: 'browser', reason: '模型未安装' });
    await fireEvent.click(refresh);
    expect(await view.findByText('模型未安装')).toBeTruthy();
    await waitFor(() => expect(closeDetection).toHaveBeenCalledTimes(2));
    expect(subscribeAiEvents).toHaveBeenCalledTimes(2);
    expect(subscribeMultimodalEvents).toHaveBeenCalledTimes(2);
    expect(closeMultimodal.mock.invocationCallOrder[0]).toBeLessThan(subscribeMultimodalEvents.mock.invocationCallOrder[1]);

    view.unmount();
    expect(closeMultimodal).toHaveBeenCalledTimes(2);
  });

  it('does not start streams after unmounting while statuses are loading', async () => {
    let resolveDetection!: (status: AiStatusResponse) => void;
    const pendingDetection = new Promise<AiStatusResponse>((resolve) => { resolveDetection = resolve; });
    vi.mocked(getAiStatus).mockReturnValue(pendingDetection);
    vi.mocked(getMultimodalStatus).mockResolvedValue(multimodalEnabled);
    const view = render(AIDetection);
    await waitFor(() => expect(getAiStatus).toHaveBeenCalledTimes(1));
    view.unmount();
    resolveDetection(detectionStatus);
    await pendingDetection;
    await Promise.resolve();

    expect(subscribeAiEvents).not.toHaveBeenCalled();
    expect(subscribeMultimodalEvents).not.toHaveBeenCalled();
  });
});

describe('AI Detection frame presentation', () => {
  it('summarizes the newest captured frame with case-insensitive person counts', async () => {
    const newest = frame('door', frameTime, [object('PERSON'), object('person'), object('dog')], 7, 'data:image/jpeg;base64,YQ==');
    vi.mocked(listAiDetections).mockResolvedValue(history([frame('yard', frameTime / 1000 - 1), newest]));
    const view = render(AIDetection);
    const latest = await view.findByRole('region', { name: '最新检测' });
    const summary = within(await view.findByRole('region', { name: '帧内统计' }));
    expect(await within(latest).findByText('Entrance')).toBeTruthy();
    expect(latest.querySelector('time')?.dateTime).toBe('2026-12-01T10:00:00.000Z');
    expect(within(latest).getByRole('img', { name: '最新检测画面' }).getAttribute('src')).toBe(newest.image_url);
    expect(summary.getByText('帧内人数').nextElementSibling?.textContent).toBe('2');
    expect(summary.getByText('目标总数').nextElementSibling?.textContent).toBe('3');
    expect(summary.getByText('person').nextElementSibling?.textContent).toBe('2');
    expect(summary.getByText('dog').nextElementSibling?.textContent).toBe('1');
  });

  it('keeps the selected camera across live updates and ignores stale history', async () => {
    let resolveEntrance!: (value: AiDetectionHistoryResponse) => void;
    let resolveYard!: (value: AiDetectionHistoryResponse) => void;
    const pendingEntrance = new Promise<AiDetectionHistoryResponse>((resolve) => { resolveEntrance = resolve; });
    const pendingYard = new Promise<AiDetectionHistoryResponse>((resolve) => { resolveYard = resolve; });
    vi.mocked(listAiDetections).mockImplementation(async ({ camera_id } = {}) => {
      if (camera_id === 'door') return pendingEntrance;
      if (camera_id === 'yard') return pendingYard;
      return history([frame()]);
    });

    const view = render(AIDetection);
    await view.findByRole('option', { name: 'Yard' });
    await waitFor(() => expect(subscribeAiEvents).toHaveBeenCalledTimes(1));
    const select = view.getByRole('combobox', { name: '筛选摄像头' });
    await fireEvent.change(select, { target: { value: 'door' } });
    await fireEvent.change(select, { target: { value: 'yard' } });

    const incoming = vi.mocked(subscribeAiEvents).mock.calls[0][0];
    const newestYard = frame('yard', frameTime + 2000, [object('person'), object('dog')]);
    await act(() => {
      incoming(newestYard);
      incoming(frame('door', frameTime + 3000));
    });
    await act(async () => {
      resolveYard(history([newestYard, frame('yard', frameTime + 1000)]));
      resolveEntrance(history([frame('door', frameTime + 4000)]));
      await Promise.all([pendingYard, pendingEntrance]);
    });

    expect(listAiDetections).toHaveBeenLastCalledWith(expect.objectContaining({ camera_id: 'yard' }));
    const latest = view.getByRole('region', { name: '最新检测' });
    expect(within(latest).getByText('Yard')).toBeTruthy();
    expect(within(latest).queryByText('Entrance')).toBeNull();
    expect(latest.querySelector('time')?.dateTime).toBe('2026-12-01T10:00:02.000Z');
    const recent = within(view.getByRole('region', { name: '最近检测记录' }));
    expect(recent.getAllByRole('listitem')).toHaveLength(1);
    expect(subscribeAiEvents).toHaveBeenCalledTimes(1);
  });

  it('filters labels consistently while counting all the objects in a matching frame', async () => {
    vi.mocked(listAiDetections).mockResolvedValue(history([frame('door', frameTime, [object('PERSON'), object('dog')])]));
    const view = render(AIDetection);
    await view.findByRole('region', { name: '帧内统计' });
    const category = view.getByRole('searchbox', { name: '按类别检索' });
    await fireEvent.change(category, { target: { value: ' Person ' } });
    await waitFor(() => expect(listAiDetections).toHaveBeenLastCalledWith(expect.objectContaining({ label: 'person' })));
    const incoming = vi.mocked(subscribeAiEvents).mock.calls[0][0];
    await act(() => incoming(frame('door', frameTime + 1000, [object('dog')])));
    const summary = within(view.getByRole('region', { name: '帧内统计' }));
    expect(summary.getByText('目标总数').nextElementSibling?.textContent).toBe('2');
    expect(summary.getByText('dog')).toBeTruthy();
  });

  it('loads more history and shows per-object details without an image', async () => {
    vi.mocked(listAiDetections).mockResolvedValue(history(Array.from({ length: 100 }, (_, index) =>
      frame('door', frameTime - index * 1000, [object('person', 0.87, 0)], index),
    )));
    const dialog = HTMLDialogElement.prototype;
    const originalShow = Object.getOwnPropertyDescriptor(dialog, 'showModal');
    const originalClose = Object.getOwnPropertyDescriptor(dialog, 'close');
    Object.defineProperty(dialog, 'showModal', { configurable: true, value(this: HTMLDialogElement) { this.setAttribute('open', ''); } });
    Object.defineProperty(dialog, 'close', { configurable: true, value(this: HTMLDialogElement) {
      this.removeAttribute('open');
      this.dispatchEvent(new Event('close'));
    } });

    try {
      const view = render(AIDetection);
      const recent = within(await view.findByRole('region', { name: '最近检测记录' }));
      expect(recent.getAllByRole('listitem')).toHaveLength(10);
      await fireEvent.click(recent.getByRole('button', { name: '显示更多记录' }));
      expect(recent.getAllByRole('listitem')).toHaveLength(20);
      await fireEvent.click(recent.getAllByRole('button', { name: '查看检测详情' })[19]);

      const details = within(view.getByRole('dialog', { name: '检测详情' }));
      expect(details.getByText('该检测未附带画面')).toBeTruthy();
      expect(details.getByText('87%')).toBeTruthy();
      expect(details.getByText('#0')).toBeTruthy();
      await fireEvent.click(details.getByRole('button', { name: '关闭检测详情' }));
      expect(view.queryByRole('dialog')).toBeNull();
    } finally {
      if (originalShow) Object.defineProperty(dialog, 'showModal', originalShow);
      else Reflect.deleteProperty(dialog, 'showModal');
      if (originalClose) Object.defineProperty(dialog, 'close', originalClose);
      else Reflect.deleteProperty(dialog, 'close');
    }
  });
});
