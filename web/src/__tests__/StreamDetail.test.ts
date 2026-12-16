import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { tick } from 'svelte';
import { afterEach, expect, it, vi } from 'vitest';
import StreamDetail from '../routes/StreamDetail.svelte';
import { getStream, subscribeNvrEvents, type StreamInfo } from '$lib/api';

vi.mock('$lib/api', () => ({
  getStream: vi.fn(),
  listStreamHistory: vi.fn(async () => ({ history: [] })),
  getStreamingSettings: vi.fn(async () => ({ default_protocol: 'flv' })),
  subscribeNvrEvents: vi.fn(() => () => {}),
  streamMediaURL: () => '/test-stream.flv',
}));
vi.mock('$lib/api/transcoding', () => ({
  listStreamTranscodeVariants: async () => ({ variants: [] }),
  listTranscodeJobs: async () => ({ jobs: [] }),
}));
vi.mock('$lib/gb-channel-names', () => ({
  loadGBChannelNames: async () => new Map(),
  gbDisplayName: (_catalog: unknown, _ids: unknown, name: string) => name,
}));
vi.mock('$lib/components/CameraFlowTree.svelte', () => ({ default: () => {} }));
vi.mock('$lib/components/CopyableStreamURL.svelte', () => ({ default: () => {} }));
vi.mock('../components/FlvPlayer.svelte', () => ({ default: () => {} }));

const streamResponse = (status: NonNullable<StreamInfo['status']>): StreamInfo => ({
  engine: 'lalmax',
  stream_id: 'live/test-stream',
  camera_id: 'camera-test',
  managed: true,
  source_type: 'camera',
  active: status === 'online',
  status,
  play_urls: [{ protocol: 'flv', url: '/test-stream.flv', backend: 'lalmax' }],
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it('unmounts the preview offline and ignores a stale response after reconnecting', async () => {
  const readStream = vi.mocked(getStream);
  readStream.mockResolvedValueOnce(streamResponse('waiting'));
  const screen = render(StreamDetail, { streamId: 'live/test-stream' });
  expect(await screen.findByText('Waiting for stream input')).toBeTruthy();
  expect(subscribeNvrEvents).toHaveBeenCalledWith({ camera_id: 'camera-test' }, expect.any(Function), expect.anything());
  expect(screen.container.querySelector('.player-container')).toBeNull();

  const refresh = screen.getByRole('button', { name: 'Refresh' });
  readStream.mockResolvedValueOnce(streamResponse('online'));
  await fireEvent.click(refresh);
  expect(await screen.findByText('Online')).toBeTruthy();
  expect(screen.container.querySelector('.player-container')).toBeTruthy();

  readStream.mockResolvedValueOnce({ ...streamResponse('waiting'), active: true, gb28181_playing: true });
  await fireEvent.click(refresh);
  expect(await screen.findByText('Waiting for input')).toBeTruthy();
  expect(screen.container.querySelector('.player-container')).toBeTruthy();

  readStream.mockResolvedValueOnce(streamResponse('offline'));
  await fireEvent.click(refresh);
  expect(await screen.findByText('Stream is offline')).toBeTruthy();
  expect(screen.container.querySelector('.player-container')).toBeNull();

  let resolveOlder!: (stream: StreamInfo) => void;
  readStream.mockReturnValueOnce(new Promise(resolve => { resolveOlder = resolve; }));
  await fireEvent.click(refresh);
  const olderSignal = readStream.mock.lastCall?.[1];
  readStream.mockResolvedValueOnce(streamResponse('online'));
  await fireEvent.click(refresh);
  expect(olderSignal?.aborted).toBe(true);
  expect(await screen.findByText('Online')).toBeTruthy();
  resolveOlder(streamResponse('offline'));
  await tick();
  await waitFor(() => expect(screen.container.querySelector('.status-badge')?.textContent?.trim()).toBe('Online'));
  expect(screen.container.querySelector('.player-container')).toBeTruthy();
});

it('shows shared audio stats and clears them when the publisher changes', async () => {
  const readStream = vi.mocked(getStream);
  readStream.mockResolvedValueOnce({
    ...streamResponse('online'),
    audio_transcode: {
      input_codec: 'PCMA', output_codec: 'AAC', encoders: 1, readers: 103,
      starts: 1, errors: 0, padded_frames: 2, trimmed_frames: 0, dropped_frames: 3,
      source_av_offset_ms: -37,
    },
  });
  const screen = render(StreamDetail, { streamId: 'live/test-stream' });
  expect(await screen.findByText('PCMA → AAC')).toBeTruthy();
  expect(screen.getByText('103')).toBeTruthy();
  expect(screen.getByText('-37 ms')).toBeTruthy();
  readStream.mockResolvedValueOnce(streamResponse('online'));
  await fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
  await waitFor(() => expect(screen.queryByText('PCMA → AAC')).toBeNull());
});
