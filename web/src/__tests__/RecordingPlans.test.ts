import { cleanup, fireEvent, render } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import RecordingPlans from '../routes/RecordingPlans.svelte';

vi.mock('$lib/api', () => ({
  listRecordingPlans: vi.fn(async () => []),
  listStreams: vi.fn(async () => ({ streams: [{ stream_id: 'existing-stream' }] })),
  listCameras: vi.fn(async () => []),
  createRecordingPlan: vi.fn(),
  updateRecordingPlan: vi.fn(),
  deleteRecordingPlan: vi.fn(),
}));
vi.mock('$lib/gb-channel-names', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/gb-channel-names')>(),
  loadGBChannelNames: vi.fn(async () => new Map()),
}));

afterEach(cleanup);

it('opens a blank form on click and still offers existing streams', async () => {
  const view = render(RecordingPlans);
  await fireEvent.click(view.getByRole('button', { name: /^(新建计划|New plan)$/i }));
  const stream = await view.findByLabelText(/^(流 ID|Stream ID)$/i) as HTMLInputElement;
  const name = view.container.querySelector<HTMLInputElement>('#plan-name')!;
  expect(stream.value).toBe('');
  expect(name.value).toBe('');
  expect(stream.hasAttribute('placeholder')).toBe(false);
  expect(name.hasAttribute('placeholder')).toBe(false);
  expect(view.container.querySelector('datalist option')?.getAttribute('value')).toBe('existing-stream');
});

it('keeps the stream ID when opened from a specific stream', async () => {
  const view = render(RecordingPlans, { initialStreamId: 'linked-stream' });
  const stream = await view.findByLabelText(/^(流 ID|Stream ID)$/i) as HTMLInputElement;
  expect(stream.value).toBe('linked-stream');
});
