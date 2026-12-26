import { apiRequest, apiRequestBlob } from './client';

export interface HomeKitCamera {
  id?: string;
  app_name: string;
  stream_id: string;
  name: string;
  enabled: boolean;
  audio: boolean;
}

export interface HomeKitAccessory extends HomeKitCamera {
  id: string;
  sessions: number;
}

export interface HomeKitSettings {
  supported: boolean;
  bridge: {
    enabled: boolean;
    paired: boolean;
    running: boolean;
    port: number;
    error?: string;
  };
  accessories: HomeKitAccessory[];
}

const path = '/settings/homekit';

export function getHomeKitSettings(signal: AbortSignal) {
  return apiRequest<HomeKitSettings>(path, { signal, cache: 'no-store' });
}

export function setHomeKitEnabled(enabled: boolean, signal: AbortSignal) {
  return apiRequest<HomeKitSettings>(`${path}/bridge`, {
    method: 'PUT', body: JSON.stringify({ enabled }), signal,
  });
}

export function saveHomeKitCamera(camera: HomeKitCamera, signal: AbortSignal) {
  const { id, app_name, stream_id, name, enabled, audio } = camera;
  return apiRequest<HomeKitSettings>(path, {
    method: 'PUT', body: JSON.stringify({ id, app_name, stream_id, name, enabled, audio }), signal,
  });
}

export function getHomeKitSetup(signal: AbortSignal) {
  return apiRequest<{ pin: string; qr: string }>(`${path}/setup`, { signal, cache: 'no-store' });
}

export function getHomeKitSnapshot(id: string, signal: AbortSignal) {
  return apiRequestBlob(`${path}/${encodeURIComponent(id)}/snapshot`, { signal, cache: 'no-store' });
}

export function resetHomeKitPairing(signal: AbortSignal) {
  return apiRequest<HomeKitSettings>(`${path}/reset`, { method: 'POST', signal });
}

export function deleteHomeKitCamera(id: string, signal: AbortSignal) {
  return apiRequest<HomeKitSettings>(`${path}/${encodeURIComponent(id)}`, { method: 'DELETE', signal });
}
