import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import UpgradeSettings from '$lib/components/UpgradeSettings.svelte';
import { ApiRequestError } from '$lib/api/client';
import {
  cancelUpgrade, cancelUpgradeInstallation, checkUpgrade, downloadUpgrade, getUpgradeInstallation, getUpgradeStatus,
  installUpgrade, preflightUpgrade,
} from '$lib/api/upgrade';
import type { UpgradeInstallIdentity, UpgradeInstallTask, UpgradeStatus } from '$lib/api/upgrade';

vi.mock('$lib/api/upgrade', () => ({
  cancelUpgrade: vi.fn(),
  cancelUpgradeInstallation: vi.fn(),
  checkUpgrade: vi.fn(),
  downloadUpgrade: vi.fn(),
  getUpgradeInstallation: vi.fn(),
  getUpgradeStatus: vi.fn(),
  installUpgrade: vi.fn(),
  preflightUpgrade: vi.fn(),
  uploadUpgrade: vi.fn(),
}));

const ref = { tag: 'v1.2.10', digest: 'a'.repeat(64) };
const source: UpgradeInstallIdentity = { version: 'v1.2.9', commit: '', sha256: '', schema: 35 };
const target: UpgradeInstallIdentity = { ...source, version: ref.tag, sha256: ref.digest };
const job: UpgradeInstallTask = {
  ...ref, id: 'job-1', state: 'queued', channel: 'stable', source, target, cancelable: true, created_at: '', updated_at: '',
};
const ready: UpgradeStatus = {
  version: source.version, commit: '', os: 'linux', arch: 'arm64', deployment: 'systemd',
  database: 'sqlite', media: 'embedded', check_available: true, prepare_available: true,
  install_available: true, installer_ready: true,
  prepared: {
    ...ref, commit: '', channel: 'stable', notes: 'New release', minimum_source: source.version,
    source_schema: 35, target_schema: 35, bundle_size: 5000, compatible: true,
  },
};

describe('software update installation', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    sessionStorage.clear();
    vi.mocked(getUpgradeStatus).mockResolvedValue(ready);
    vi.mocked(preflightUpgrade).mockResolvedValue({
      source, target, required_bytes: 10 * 2 ** 20,
      state_free_bytes: 128 * 2 ** 20, binary_free_bytes: 128 * 2 ** 20, data_free_bytes: 2 ** 30,
    });
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    sessionStorage.clear();
  });

  it('checks the selected binary and explicitly confirms an installation before submission', async () => {
    const screen = render(UpgradeSettings);
    await fireEvent.click(await screen.findByRole('button', { name: 'Run installation checks' }));
    expect(preflightUpgrade).toHaveBeenCalledWith(ref);
    expect(await screen.findByText('10.0 MiB')).toBeTruthy();
    expect(screen.getByText('The NVR restarts during installation. Recording pauses while the service is offline.')).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Install update' }));
    expect(await screen.findByRole('dialog')).toBeTruthy();
    expect(installUpgrade).not.toHaveBeenCalled();

    vi.mocked(installUpgrade).mockImplementation(async () => {
      vi.mocked(getUpgradeStatus).mockRejectedValueOnce(new TypeError('connection closed'));
      return job;
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Install and restart' }));
    expect(installUpgrade).toHaveBeenCalledWith(ref);
    expect(await screen.findByText(/Installation queued/)).toBeTruthy();
    expect(await screen.findByText('Connection interrupted. Retrying…')).toBeTruthy();
    expect(sessionStorage.getItem('nvr-upgrade-install-task')).toBe(job.id);

    cleanup();
    vi.mocked(getUpgradeInstallation).mockResolvedValue({ ...job, state: 'rolled_back', cancelable: false });
    const reloaded = render(UpgradeSettings);
    expect(await reloaded.findByText(/Previous version restored/)).toBeTruthy();
    expect(getUpgradeInstallation).toHaveBeenCalledWith(job.id, expect.any(AbortSignal));
    expect(reloaded.queryByRole('button', { name: 'Cancel installation' })).toBeNull();
  });

  it.each([
    ['a network error', new TypeError('connection closed')],
    ['a gateway error', new ApiRequestError('Bad gateway', undefined, undefined, 502)],
  ])('reconnects after %s on first load without a saved installation ID', async (_description, failure) => {
    vi.useFakeTimers();
    vi.mocked(getUpgradeStatus)
      .mockRejectedValueOnce(failure)
      .mockResolvedValue({ ...ready, installation: { ...job, state: 'rolled_back', cancelable: false } });

    const screen = render(UpgradeSettings);
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.getByText('Connection interrupted. Retrying…')).toBeTruthy();

    await vi.advanceTimersByTimeAsync(2000);
    expect(screen.getByText(/Previous version restored/)).toBeTruthy();
    expect(screen.getByText(new RegExp(job.id))).toBeTruthy();
    expect(screen.queryByText('Connection interrupted. Retrying…')).toBeNull();
    expect(getUpgradeInstallation).not.toHaveBeenCalled();
  });

  it('shows an authentication failure without polling on first load', async () => {
    vi.useFakeTimers();
    vi.mocked(getUpgradeStatus).mockRejectedValueOnce(new ApiRequestError('Authentication required', undefined, undefined, 401));

    const screen = render(UpgradeSettings);
    await vi.advanceTimersByTimeAsync(2000);
    expect(screen.getByRole('alert').textContent).toContain('Authentication required');
    expect(screen.queryByText('Connection interrupted. Retrying…')).toBeNull();
    expect(getUpgradeStatus).toHaveBeenCalledTimes(1);
  });

  it('stops a first-load reconnect when the service returns an authentication failure', async () => {
    vi.useFakeTimers();
    vi.mocked(getUpgradeStatus)
      .mockRejectedValueOnce(new TypeError('connection closed'))
      .mockRejectedValue(new ApiRequestError('Authentication required', undefined, undefined, 401));

    const screen = render(UpgradeSettings);
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.getByText('Connection interrupted. Retrying…')).toBeTruthy();

    await vi.advanceTimersByTimeAsync(4000);
    expect(screen.getByRole('alert').textContent).toContain('Authentication required');
    expect(screen.queryByText('Connection interrupted. Retrying…')).toBeNull();
    expect(getUpgradeStatus).toHaveBeenCalledTimes(2);
  });

  it.each([
    { status: 401, message: 'Authentication required. Please sign in.' },
    { status: 403, message: 'Super administrator permission is required to manage software updates.' },
  ])('shows HTTP $status after a job has loaded and pauses polling without losing the task ID', async ({ status, message }) => {
    vi.useFakeTimers();
    vi.mocked(getUpgradeStatus)
      .mockResolvedValueOnce({ ...ready, installation: job })
      .mockRejectedValue(new ApiRequestError('Unknown error', undefined, undefined, status));

    const screen = render(UpgradeSettings);
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.getByText(/Installation queued/)).toBeTruthy();

    await vi.advanceTimersByTimeAsync(6000);
    expect(screen.getByRole('alert').textContent).toContain(message);
    expect(screen.queryByText('Connection interrupted. Retrying…')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Cancel installation' })).toBeNull();
    expect(getUpgradeStatus).toHaveBeenCalledTimes(2);
    expect(sessionStorage.getItem('nvr-upgrade-install-task')).toBe(job.id);

    cleanup();
    vi.mocked(getUpgradeStatus).mockResolvedValue(ready);
    vi.mocked(getUpgradeInstallation).mockResolvedValue({ ...job, state: 'rolled_back', cancelable: false });
    const reopened = render(UpgradeSettings);
    await vi.advanceTimersByTimeAsync(0);
    expect(getUpgradeInstallation).toHaveBeenCalledWith(job.id, expect.any(AbortSignal));
    expect(reopened.getByText(/Previous version restored/)).toBeTruthy();
  });

  it('uses the persisted job ID when an administrator cancels a queued installation', async () => {
    vi.mocked(getUpgradeStatus).mockResolvedValue({ ...ready, installation: job });
    vi.mocked(cancelUpgradeInstallation).mockImplementation(async () => {
      const canceled: UpgradeInstallTask = { ...job, state: 'canceled', cancelable: false };
      vi.mocked(getUpgradeStatus).mockResolvedValue({ ...ready, installation: canceled });
      return canceled;
    });
    const screen = render(UpgradeSettings);
    await fireEvent.click(await screen.findByRole('button', { name: 'Cancel installation' }));
    expect(cancelUpgradeInstallation).toHaveBeenCalledWith(job.id);
    expect(await screen.findByText(/Installation canceled/)).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Cancel installation' })).toBeNull());
  });

  it('refreshes the staged package after installation checks reject an outdated selection', async () => {
    const replacement = { ...ready.prepared!, tag: 'v1.2.11', digest: 'b'.repeat(64) };
    vi.mocked(preflightUpgrade).mockImplementationOnce(async () => {
      vi.mocked(getUpgradeStatus).mockResolvedValue({ ...ready, prepared: replacement });
      throw new ApiRequestError('the prepared upgrade package changed');
    });

    const screen = render(UpgradeSettings);
    await fireEvent.click(await screen.findByRole('button', { name: 'Run installation checks' }));
    expect(await screen.findByText('the prepared upgrade package changed')).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'Prepared package v1.2.11' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Install update' })).toBeNull();

    vi.mocked(preflightUpgrade).mockResolvedValueOnce({
      source, target: { ...target, version: replacement.tag, sha256: replacement.digest }, required_bytes: 10 * 2 ** 20,
      state_free_bytes: 128 * 2 ** 20, binary_free_bytes: 128 * 2 ** 20, data_free_bytes: 2 ** 30,
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Run installation checks' }));
    expect(preflightUpgrade).toHaveBeenLastCalledWith({ tag: replacement.tag, digest: replacement.digest });
    expect(await screen.findByRole('button', { name: 'Install update' })).toBeTruthy();
  });

  it('checks an exact online version and cancels preparation while preserving the cached release', async () => {
    const release = { ...ready.prepared!, tag: 'v1.2.11-rc.1', digest: 'b'.repeat(64), channel: 'prerelease' as const, notes: 'Preview release notes' };
    const download = { id: 'download-1', state: 'downloading' as const, tag: release.tag };
    vi.mocked(checkUpgrade).mockResolvedValue(release);
    vi.mocked(downloadUpgrade).mockResolvedValue(download);
    vi.mocked(cancelUpgrade).mockImplementation(async () => {
      vi.mocked(getUpgradeStatus).mockResolvedValue({ ...ready, task: { ...download, state: 'canceled' } });
    });

    const screen = render(UpgradeSettings);
    await fireEvent.change(await screen.findByLabelText('Release channel'), { target: { value: release.channel } });
    await fireEvent.input(screen.getByLabelText('Specific version (optional)'), { target: { value: release.tag } });
    await fireEvent.click(screen.getByRole('button', { name: 'Check for updates' }));
    expect(checkUpgrade).toHaveBeenCalledWith(release.channel, release.tag);
    expect(await screen.findByText(release.notes)).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Prepare download' }));
    expect(downloadUpgrade).toHaveBeenCalledWith(release.tag, release.channel);
    expect(await screen.findByText(/Downloading and verifying/)).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Cancel preparation' }));
    expect(cancelUpgrade).toHaveBeenCalledWith(download.id);
    expect(await screen.findByText(/Preparation canceled/)).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'Prepared package v1.2.10' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Cancel preparation' })).toBeNull();
    expect(installUpgrade).not.toHaveBeenCalled();
  });
});
