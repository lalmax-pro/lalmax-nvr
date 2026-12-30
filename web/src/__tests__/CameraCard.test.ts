import { render, cleanup } from '@testing-library/svelte';
import { tick } from 'svelte';
import { describe, it, expect, vi, afterEach } from 'vitest';
import CameraCard from '$lib/components/CameraCard.svelte';
import CameraFlowTree from '$lib/components/CameraFlowTree.svelte';
import { buildProtocolsMap, DEFAULT_PROTOCOLS, getCameraFlow, getStreamFlow } from '$lib/api';
import type { Camera } from '$lib/api';

// Mock API calls that CameraCard invokes
vi.mock('$lib/api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('$lib/api')>();
  return {
    ...actual,
    enableCamera: vi.fn().mockResolvedValue({ id: 'test', enabled: true }),
    disableCamera: vi.fn().mockResolvedValue({ id: 'test', enabled: false }),
    getCameraFlow: vi.fn(),
    getStreamFlow: vi.fn(),
  };
});

// Mock lucide-svelte icons
vi.mock('lucide-svelte', () => {
  const icons = ['Pencil', 'Play', 'Pause', 'Square', 'RotateCw', 'Eye', 'MoreVertical', 'Archive', 'Trash2', 'Image', 'Bell', 'Move', 'Mic', 'MicOff', 'Camera', 'ZoomIn', 'Home', 'CalendarClock', 'CircleOff', 'KeyRound', 'Search', 'Copy', 'GitBranch', 'ChevronRight', 'GitFork', 'HardDrive', 'MonitorPlay', 'Radio', 'RefreshCw', 'Route'];
  const mock: Record<string, () => HTMLElement> = {};
  for (const name of icons) {
    mock[name] = () => document.createElement('span');
  }
  return mock;
});

const protocolsMap = buildProtocolsMap(DEFAULT_PROTOCOLS);

function makeCamera(overrides: Partial<Camera> = {}): Camera {
  return {
    id: 'test',
    name: 'Test Camera',
    protocol: 'rtsp',
    url: 'rtsp://192.168.1.100/stream',
    enabled: true,
    ...overrides,
  };
}

const noop = vi.fn();

function defaultProps(camera: Camera) {
  return {
    camera,
    protocolsMap,
    onedit: noop,
    ondelete: noop,
    onpermadelete: noop,
    onstart: noop,
    onstop: noop,
    onrestart: noop,
    ontoggle: noop,
    onsaveName: noop,
  };
}

describe('CameraCard', () => {
  afterEach(() => cleanup());

  it('shows the health API latest status and message', () => {
    const { getByTitle, getByText } = render(CameraCard, {
      props: { ...defaultProps(makeCamera()), health: { camera_id: 'test', latest_status: 'warning', latest_message: 'Low FPS' } },
    });
    expect(getByTitle('Low FPS').querySelector('.bg-amber-400')).toBeTruthy();
    expect(getByText('warning')).toBeTruthy();
  });

  it('shows camera name', () => {
    const { getByText } = render(CameraCard, { props: defaultProps(makeCamera()) });
    expect(getByText('Test Camera')).toBeTruthy();
  });

  it('uses the current channel display name without changing the camera identity or saved name', () => {
    const camera = makeCamera({ id: 'device1:channel1', protocol: 'gb28181', name: 'Stored Camera Name' });
    const { getByText, queryByText } = render(CameraCard, {
      props: { ...defaultProps(camera), displayName: 'Current Channel Name' },
    });
    expect(getByText('Current Channel Name')).toBeTruthy();
    expect(queryByText('Stored Camera Name')).toBeNull();
    expect(camera.id).toBe('device1:channel1');
    expect(camera.name).toBe('Stored Camera Name');
  });

  it('shows recording badge for active camera with recording status', () => {
    const camera = makeCamera({ status: 'recording' });
    const { getByText } = render(CameraCard, { props: defaultProps(camera) });
    expect(getByText('Live')).toBeTruthy();
  });

  it('shows disabled badge for disabled camera', () => {
    const camera = makeCamera({ enabled: false });
    const { getByText } = render(CameraCard, { props: defaultProps(camera) });
    expect(getByText('Disabled')).toBeTruthy();
  });

  it('expands the path into live playback and paused recording states', async () => {
    vi.mocked(getCameraFlow).mockResolvedValue({
      camera_id: 'test', name: 'Test Camera', stream_id: 'live/test', status: 'paused',
      protocol: 'rtsp', encoding: 'h264', path: 'media', media_status: 'active',
      source: { active: true, status: 'active' }, engine: { active: true, fps: 25 },
      recording: { status: 'paused', paused: true, merge_pending: 0 },
      substream: { active: false, stream_id: 'live/test_sub', status: 'idle' },
      viewers_by_protocol: { webrtc: 2 },
    });

    const { getByText, queryByText } = render(CameraCard, { props: defaultProps(makeCamera()) });
    const trigger = getByText('Stream path').closest('button')!;
    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    trigger.click();
    await tick();
    await tick();

    const media = getByText('Media group');
    expect(media.getAttribute('href')).toBe('#/streams/live%2Ftest?tab=metrics');
    expect(getByText('View full path').getAttribute('href')).toBe('#/streams/live%2Ftest?tab=flow');
    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(getByText('Paused')).toBeTruthy();
    expect(getByText('WebRTC')).toBeTruthy();
    expect(getByText('Frame time unavailable')).toBeTruthy();
    expect(getByText('Substream').closest('a')).toBeNull();

    trigger.click();
    await tick();
    expect(queryByText('Media group')).toBeNull();
  }, 15000);
});

describe('Stream distribution path', () => {
  afterEach(() => cleanup());

  it('loads a standalone stream and shows accurate empty states and a metrics link', async () => {
    vi.mocked(getStreamFlow).mockResolvedValue({
      camera_id: '', stream_id: 'live/standalone', name: 'Standalone', status: 'idle',
      protocol: '', encoding: '', path: 'media', media_status: 'idle',
      source: { active: false, status: 'waiting' },
      recording: { status: 'idle', paused: false, merge_pending: 0 },
      substream: { active: false }, viewers_by_protocol: {},
    });

    const screen = render(CameraFlowTree, { id: 'stream-path', streamId: 'live/standalone' });
    expect(screen.getByText('Stream path', { selector: 'h2' }).id).toBe('stream-path-heading');
    expect(await screen.findByText('Waiting for media')).toBeTruthy();
    expect(getStreamFlow).toHaveBeenCalledWith('live/standalone', expect.any(AbortSignal));
    expect(screen.getByText('Unknown protocol')).toBeTruthy();
    expect(screen.getByText('No playback sessions')).toBeTruthy();
    expect(screen.getByText('Not recording')).toBeTruthy();
    expect(screen.getByText('Media group').getAttribute('href')).toBe('#/streams/live%2Fstandalone?tab=metrics');
    expect(screen.queryByText('View full path')).toBeNull();
  }, 15000);
});
