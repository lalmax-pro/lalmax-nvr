import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { buildProtocolsMap, createCamera, DEFAULT_PROTOCOLS, updateCamera, type Camera } from '$lib/api';
import CameraForm from '$lib/components/CameraForm.svelte';

vi.mock('$lib/api', async (importOriginal) => ({
  ...await importOriginal<typeof import('$lib/api')>(),
  createCamera: vi.fn(),
  updateCamera: vi.fn(),
  getMergeConfig: vi.fn().mockResolvedValue(null),
  getTimelapseConfig: vi.fn().mockResolvedValue(null),
}));
vi.mock('lucide-svelte', () => ({
  Eye: vi.fn(), EyeOff: vi.fn(), PlugZap: vi.fn(), RefreshCw: vi.fn(),
}));
vi.mock('$lib/toast', () => ({ showToast: vi.fn() }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

const camera = { id: 'door', name: 'Door', protocol: 'rtsp', url: 'rtsp://cam.local/main', enabled: true };

function form(editingCamera: Camera | null = null) {
  render(CameraForm, { props: {
    editingCamera, protocols: DEFAULT_PROTOCOLS, protocolsMap: buildProtocolsMap(DEFAULT_PROTOCOLS),
    initialValues: camera, onsave: vi.fn(), oncancel: vi.fn(),
  } });
  return screen.getByLabelText('Snapshot source') as HTMLSelectElement;
}

const save = () => fireEvent.click(screen.getByText('Save', { selector: 'button' }));

it('saves a same-host HTTP snapshot URL without embedded credentials', async () => {
  const select = form();
  expect(select.value).toBe('auto');
  await fireEvent.change(select, { target: { value: 'url' } });
  const url = screen.getByLabelText('Snapshot URL');
  for (const value of ['', 'https://other.local/image', 'http://user:password@cam.local/image', 'ftp://cam.local/image']) {
    await fireEvent.input(url, { target: { value } });
    await save();
    expect(createCamera).not.toHaveBeenCalled();
  }
  const value = 'https://cam.local:8443/image.jpg';
  await fireEvent.input(url, { target: { value } });
  await save();
  expect(createCamera).toHaveBeenCalledWith(expect.objectContaining({ snapshot_source: 'url', snapshot_url: value }));
});

it('keeps the saved source and URL on an unrelated edit', async () => {
  const select = form({ ...camera, snapshot_source: 'url', snapshot_url_configured: true });
  expect(select.value).toBe('url');
  expect((screen.getByLabelText('Snapshot URL') as HTMLInputElement).value).toBe('');
  await save();
  const data = vi.mocked(updateCamera).mock.calls[0][1];
  expect(data).not.toHaveProperty('snapshot_source');
  expect(data).not.toHaveProperty('snapshot_url');
});

it('clears the saved URL explicitly and restores automatic selection', async () => {
  const select = form({ ...camera, snapshot_source: 'url', snapshot_url_configured: true });
  await fireEvent.change(select, { target: { value: 'auto' } });
  await fireEvent.click(screen.getByLabelText('Remove saved URL'));
  await save();
  expect(updateCamera).toHaveBeenCalledWith('door', expect.objectContaining({ snapshot_source: 'auto', snapshot_url: '' }));
});

it('allows an HTTP JPEG camera to use its native URL', async () => {
  const select = form({ ...camera, protocol: 'http_jpeg', url: 'http://cam.local/image.jpg' });
  await fireEvent.change(select, { target: { value: 'url' } });
  await save();
  expect(updateCamera).toHaveBeenCalledWith('door', expect.objectContaining({ snapshot_source: 'url' }));
});

it('requires a configured sub-stream and does not submit a hidden URL', async () => {
  const select = form();
  await fireEvent.input(screen.getByLabelText('Snapshot URL'), { target: { value: 'https://cam.local/image.jpg' } });
  await fireEvent.change(select, { target: { value: 'substream' } });
  await save();
  expect(createCamera).not.toHaveBeenCalled();
  const url = 'rtsp://cam.local/sub';
  await fireEvent.input(screen.getByLabelText('Sub-stream URL'), { target: { value: url } });
  await save();
  const data = vi.mocked(createCamera).mock.calls[0][0];
  expect(data).toMatchObject({ snapshot_source: 'substream', sub_stream_url: url });
  expect(data).not.toHaveProperty('snapshot_url');
});
