import { cleanup, fireEvent, render } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import Setup from '../routes/Setup.svelte';

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it.each([['', 100], ['250', 250], ['0', null], ['-1', null], ['1.5', null]])(
  'starts blank and submits recording limit "%s" in GB',
  async (value, expected) => {
    const request = vi.fn(async (_path: string, _init: RequestInit) =>
      new Response(JSON.stringify({ error: 'test complete' }), { status: 400 }));
    vi.stubGlobal('fetch', request);
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
    const { container } = render(Setup);
    const input = (id: string) => container.querySelector<HTMLInputElement>('#setup-' + id)!;
    expect(input('recording-limit').value).toBe('');
    expect(container.querySelector('#setup-limit-hint')?.textContent).toContain('100 GB');
    await fireEvent.input(input('data-dir'), { target: { value: '/tmp/nvr-test' } });
    for (const id of ['password', 'confirm']) {
      await fireEvent.input(input(id), { target: { value: 'unit-test-only' } });
    }
    await fireEvent.input(input('recording-limit'), { target: { value } });
    await fireEvent.submit(container.querySelector('form')!);
    if (expected === null) {
      expect(request).not.toHaveBeenCalled();
      return;
    }
    expect(request).toHaveBeenCalledTimes(1);
    const [path, init] = request.mock.calls[0];
    expect(path).toBe('/api/setup');
    expect(JSON.parse(String(init.body)).max_recording_gb).toBe(expected);
  },
);
