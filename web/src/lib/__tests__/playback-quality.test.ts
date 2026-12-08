import { afterEach, expect, it, vi } from 'vitest';
import {
  PlaybackQualitySession,
  WebRTCQualitySampler,
  type PlaybackQualityMetrics,
  type PlaybackQualityTrendSample,
} from '$lib/playback-quality';

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

function sessionFixture() {
  let now = 0;
  const session = new PlaybackQualitySession(() => now);
  let sample!: PlaybackQualityMetrics;
  session.subscribe(metrics => { sample = metrics; });
  return { session, sample: () => sample, at: (time: number) => { now = time; } };
}

it('includes failed attempts in initial startup and measures later recovery separately', () => {
  const { session, sample, at } = sessionFixture();
  session.startAttempt();
  at(250);
  session.markFailure();
  session.markFailure();
  at(1000);
  session.startAttempt();
  at(1250);
  session.markFrame();
  expect(sample()).toMatchObject({ firstFrameMs: 1250, failures: 1, recoveryMs: 1000 });

  at(1500);
  session.setMetrics({ rttMs: 13, packetLossPercent: 3 });
  session.markFailure();
  expect(sample()).toMatchObject({ rttMs: null, packetLossPercent: null, failures: 2 });
  at(2000);
  session.startAttempt();
  at(2300);
  session.markFrame();
  expect(sample()).toMatchObject({ firstFrameMs: 1250, failures: 2, recoveryMs: 800 });
});

it('counts foreground playback stalls only after a rendered frame and cleans up observers', () => {
  const { session, sample, at } = sessionFixture();
  const video = document.createElement('video');
  const visibility = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false);
  const paused = vi.spyOn(video, 'paused', 'get').mockReturnValue(false);
  let frame!: () => void;
  const cancel = vi.fn();
  Object.defineProperties(video, {
    requestVideoFrameCallback: { value: (callback: () => void) => { frame = callback; return 7; } },
    cancelVideoFrameCallback: { value: cancel },
  });

  session.startAttempt();
  const dispose = session.observeVideo(video);
  video.dispatchEvent(new Event('waiting'));
  video.dispatchEvent(new Event('playing'));
  expect(sample()).toMatchObject({ firstFrameMs: null, stallCount: 0 });
  at(100);
  frame();
  at(200);
  video.dispatchEvent(new Event('waiting'));
  video.dispatchEvent(new Event('waiting'));
  at(460);
  video.dispatchEvent(new Event('playing'));
  expect(sample()).toMatchObject({ firstFrameMs: 100, stallCount: 1, stallMs: 260, isStalled: false });

  paused.mockReturnValue(true);
  video.dispatchEvent(new Event('waiting'));
  paused.mockReturnValue(false);
  visibility.mockReturnValue(true);
  video.dispatchEvent(new Event('waiting'));
  dispose();
  visibility.mockReturnValue(false);
  video.dispatchEvent(new Event('waiting'));
  expect(cancel).toHaveBeenCalledWith(7);
  expect(sample()).toMatchObject({ stallCount: 1, stallMs: 260, isStalled: false });
});

it('samples the buffer containing the playhead and keeps failed attempts from restoring stale measurements', () => {
  vi.useFakeTimers();
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(false);
  const { session, sample } = sessionFixture();
  const video = document.createElement('video');
  video.currentTime = 2;
  Object.defineProperties(video, {
    buffered: { value: { length: 2, start: (i: number) => [0, 8][i], end: (i: number) => [3, 12][i] } },
    getVideoPlaybackQuality: { value: () => ({ droppedVideoFrames: 5 }) },
  });
  const readMetrics = vi.fn(() => ({ liveEdgeMs: 500 }));
  session.startAttempt();
  const dispose = session.observeVideo(video, { buffer: true, droppedFrames: true, readMetrics });
  vi.advanceTimersByTime(1000);
  expect(readMetrics).not.toHaveBeenCalled();

  session.markFrame();
  vi.advanceTimersByTime(1000);
  expect(sample()).toMatchObject({ bufferMs: 1000, droppedFrames: 5, liveEdgeMs: 500 });
  session.markFailure();
  vi.advanceTimersByTime(1000);
  expect(sample()).toMatchObject({ bufferMs: null, liveEdgeMs: null });
  dispose();
});

function trendFixture() {
  vi.useFakeTimers();
  const visibility = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false);
  const { session, sample, at } = sessionFixture();
  let now = 0;
  const listener = vi.fn<(samples: readonly PlaybackQualityTrendSample[]) => void>();
  const dispose = session.subscribeTrend(listener);
  return {
    session, sample, listener, dispose, visibility,
    history: () => listener.mock.lastCall![0],
    point: () => listener.mock.lastCall![0].at(-1)!,
    advance: (interval: number) => {
      now += interval;
      at(now);
      vi.advanceTimersByTime(interval);
    },
  };
}

it('starts the trend clock at the first playback attempt even when the panel was subscribed earlier', () => {
  const { session, advance, listener, point, dispose } = trendFixture();
  advance(2500);
  expect(listener).toHaveBeenCalledExactlyOnceWith([]);

  session.startAttempt();
  advance(1999);
  expect(listener).toHaveBeenCalledTimes(1);
  advance(1);
  expect(point().elapsedMs).toBe(2000);
  dispose();
});

it('samples the injected clock and cumulative stall duration after the first frame', () => {
  const { session, sample, advance, history, point, dispose } = trendFixture();
  expect(history()).toEqual([]);
  session.startAttempt();
  advance(2000);
  expect(point()).toMatchObject({ elapsedMs: 2000, values: { stallMs: null } });

  advance(1000);
  session.markFrame();
  session.markWaiting();
  advance(1000);
  expect(point()).toMatchObject({ elapsedMs: 4000, values: { stallMs: 1000 } });
  expect(sample().stallMs).toBe(0);
  advance(500);
  session.markResumed();
  advance(1500);
  expect(point()).toMatchObject({ elapsedMs: 6000, values: { stallMs: 1500 } });
  dispose();
});

it('expires unrefreshed stats while treating repeated zero readings as fresh', () => {
  const { session, advance, point, dispose } = trendFixture();
  session.startAttempt();
  session.markFrame();
  session.setMetrics({ rttMs: 25, packetLossPercent: 0, fragmentDownloadMs: 50 });
  advance(2000);
  expect(point().values).toMatchObject({ rttMs: 25, packetLossPercent: 0, fragmentDownloadMs: 50 });
  advance(2000);
  session.setMetrics({ packetLossPercent: 0 });
  advance(2000);
  advance(2000);
  expect(point().values).toMatchObject({ rttMs: null, packetLossPercent: 0, fragmentDownloadMs: 50 });
  advance(2000);
  advance(2000);
  expect(point().values).toMatchObject({ packetLossPercent: null, fragmentDownloadMs: 50 });
  advance(2000);
  advance(2000);
  expect(point().values.fragmentDownloadMs).toBeNull();
  dispose();
});

it('keeps visibility gaps and resets per-attempt trend data without losing previous points', () => {
  const { session, sample, advance, point, history, visibility, dispose } = trendFixture();
  session.startAttempt();
  session.markFrame();
  session.setMetrics({ rttMs: 15, fragmentDownloadMs: 60 });
  advance(2000);
  advance(500);
  visibility.mockReturnValue(true);
  document.dispatchEvent(new Event('visibilitychange'));
  expect(point().elapsedMs).toBe(2500);
  expect(Object.values(point().values)).toEqual(Array(9).fill(null));

  session.setMetrics({ rttMs: 20 });
  advance(500);
  visibility.mockReturnValue(false);
  document.dispatchEvent(new Event('visibilitychange'));
  advance(1000);
  expect(point().values).toMatchObject({ stallMs: 0, rttMs: null, fragmentDownloadMs: null });

  session.setMetrics({ rttMs: 10, fragmentDownloadMs: 45 });
  advance(2000);
  const beforeRetry = point();
  expect(beforeRetry.values).toMatchObject({ rttMs: 10, fragmentDownloadMs: 45 });
  session.startAttempt();
  advance(2000);
  expect(point().values).toMatchObject({ stallMs: 0, rttMs: null, fragmentDownloadMs: null });
  expect(history()).toContain(beforeRetry);
  expect(sample().fragmentDownloadMs).toBe(45);
  dispose();
});

it('keeps a rolling five-minute window and stops the shared timer after the last unsubscribe', () => {
  const { session, listener, dispose, advance, history, visibility } = trendFixture();
  expect(vi.getTimerCount()).toBe(0);
  session.startAttempt();
  expect(vi.getTimerCount()).toBe(1);
  advance(2000);

  const otherListener = vi.fn();
  const stopOther = session.subscribeTrend(otherListener);
  expect(otherListener).toHaveBeenLastCalledWith(history());
  expect(vi.getTimerCount()).toBe(1);
  stopOther();
  expect(vi.getTimerCount()).toBe(1);

  for (let second = 4; second <= 308; second += 2) advance(2000);
  expect(history()[0].elapsedMs).toBe(8000);
  expect(history().at(-1)?.elapsedMs).toBe(308000);
  const notifications = listener.mock.calls.length;
  dispose();
  expect(vi.getTimerCount()).toBe(0);
  advance(2000);
  visibility.mockReturnValue(true);
  document.dispatchEvent(new Event('visibilitychange'));
  expect(listener).toHaveBeenCalledTimes(notifications);

  const revivedListener = vi.fn<(samples: readonly PlaybackQualityTrendSample[]) => void>();
  const stopRevived = session.subscribeTrend(revivedListener);
  expect(revivedListener.mock.lastCall![0].at(-1)?.elapsedMs).toBe(308000);
  stopRevived();
});

function rtcReport(entries: { id: string; type: string; [key: string]: unknown }[]): RTCStatsReport {
  return new Map(entries.map(item => [item.id, item])) as unknown as RTCStatsReport;
}

it('uses receiving video deltas and the selected candidate pair, preserving missing values across resets', () => {
  const sampler = new WebRTCQualitySampler();
  const inbound = (received: number, lost: number, delay: number, emitted: number) => ({
    id: 'video', type: 'inbound-rtp', kind: 'video', packetsReceived: received, packetsLost: lost,
    jitterBufferDelay: delay, jitterBufferEmittedCount: emitted,
  });
  const transport = { id: 'transport', type: 'transport', selectedCandidatePairId: 'active' };
  const pair = { id: 'active', type: 'candidate-pair', currentRoundTripTime: 0.025 };
  expect(sampler.sample(rtcReport([transport, pair, inbound(100, 1, 0.5, 20)]))).toEqual({
    rttMs: 25, packetLossPercent: null, jitterBufferMs: null,
  });
  const audio = { ...inbound(100, 25, 1, 20), id: 'audio', kind: 'audio' };
  sampler.sample(rtcReport([transport, pair, inbound(100, 1, 0.5, 20), audio]));
  expect(sampler.sample(rtcReport([transport, pair, inbound(190, 11, 1, 30), { ...audio, packetsLost: 100 }]))).toEqual({
    rttMs: 25, packetLossPercent: 10, jitterBufferMs: 50,
  });
  expect(sampler.sample(rtcReport([inbound(210, 10, 1, 30)]))).toEqual({
    rttMs: null, packetLossPercent: 0, jitterBufferMs: null,
  });
  expect(sampler.sample(rtcReport([inbound(2, 0, 0.05, 1)]))).toEqual({
    rttMs: null, packetLossPercent: null, jitterBufferMs: null,
  });
});
