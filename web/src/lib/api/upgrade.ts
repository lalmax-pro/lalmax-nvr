import { apiRequest } from './client';

export type UpgradeChannel = 'stable' | 'prerelease';
export type UpgradeTaskState = 'downloading' | 'uploading' | 'committing' | 'prepared' | 'failed' | 'canceled';

export interface UpgradeOffer {
  tag: string;
  commit: string;
  channel: UpgradeChannel;
  notes: string;
  minimum_source: string;
  source_schema: number;
  target_schema: number;
  digest?: string;
  bundle_size: number;
  compatible: boolean;
  incompatibility?: string;
}

export interface UpgradeTask {
  id: string;
  tag?: string;
  state: UpgradeTaskState;
  error?: string;
}

export interface UpgradePackageRef {
  tag: string;
  digest: string;
}

export interface UpgradeInstallIdentity {
  version: string;
  commit: string;
  sha256: string;
  schema: number;
}

export interface UpgradeInstallPreflight {
  source: UpgradeInstallIdentity;
  target: UpgradeInstallIdentity;
  required_bytes: number;
  state_free_bytes: number;
  binary_free_bytes: number;
  data_free_bytes: number;
}

export type UpgradeInstallState = 'queued' | 'preflight' | 'stopping' | 'backing_up'
  | 'switching' | 'starting' | 'validating' | 'committing' | 'succeeded' | 'rolling_back'
  | 'rollback_starting' | 'rolled_back' | 'failed' | 'canceled' | 'recovery_required';

export interface UpgradeInstallTask extends UpgradePackageRef {
  id: string;
  actor?: string;
  channel: UpgradeChannel;
  state: UpgradeInstallState;
  error?: string;
  warning?: string;
  source?: UpgradeInstallIdentity;
  target?: UpgradeInstallIdentity;
  created_at: string;
  updated_at: string;
  finished_at?: string;
  elapsed_ms?: number;
  recovered_recordings?: number;
  cancelable: boolean;
}

export interface UpgradeStatus {
  version: string;
  commit: string;
  os: string;
  arch: string;
  deployment: string;
  database: string;
  media: string;
  check_available: boolean;
  prepare_available: boolean;
  install_available: boolean;
  installer_ready: boolean;
  prepare_reason?: string;
  prepared?: UpgradeOffer;
  task?: UpgradeTask;
  installation?: UpgradeInstallTask;
}

const upgradeHeaders = { 'X-NVR-Upgrade': '1' };

export function getUpgradeStatus(signal?: AbortSignal) {
  return apiRequest<UpgradeStatus>('/upgrade', { signal });
}

export async function checkUpgrade(channel: UpgradeChannel, version: string) {
  const query = new URLSearchParams({ channel });
  if (version.trim()) query.set('version', version.trim());
  const result = await apiRequest<{ release: UpgradeOffer | null }>(`/upgrade/check?${query}`);
  return result.release;
}

export function downloadUpgrade(tag: string, channel: UpgradeChannel) {
  return apiRequest<UpgradeTask>('/upgrade/download', {
    method: 'POST',
    headers: upgradeHeaders,
    body: JSON.stringify({ tag, channel }),
  });
}

export function uploadUpgrade(file: File, signal: AbortSignal) {
  return apiRequest<UpgradeTask>('/upgrade/upload', {
    method: 'POST',
    headers: { ...upgradeHeaders, 'Content-Type': 'application/octet-stream' },
    body: file,
    signal,
  });
}

export function cancelUpgrade(id: string) {
  return apiRequest<void>(`/upgrade/tasks/${encodeURIComponent(id)}/cancel`, {
    method: 'POST',
    headers: upgradeHeaders,
  });
}

export function preflightUpgrade(ref: UpgradePackageRef) {
  return apiRequest<UpgradeInstallPreflight>('/upgrade/preflight', {
    method: 'POST',
    headers: upgradeHeaders,
    body: JSON.stringify(ref),
  });
}

export function installUpgrade(ref: UpgradePackageRef) {
  return apiRequest<UpgradeInstallTask>('/upgrade/install', {
    method: 'POST',
    headers: upgradeHeaders,
    body: JSON.stringify({ ...ref, confirmed: true }),
  });
}

export function getUpgradeInstallation(id: string, signal?: AbortSignal) {
  return apiRequest<UpgradeInstallTask>(`/upgrade/install/tasks/${encodeURIComponent(id)}`, { signal });
}

export function cancelUpgradeInstallation(id: string) {
  return apiRequest<UpgradeInstallTask>(`/upgrade/install/tasks/${encodeURIComponent(id)}/cancel`, {
    method: 'POST',
    headers: upgradeHeaders,
  });
}
