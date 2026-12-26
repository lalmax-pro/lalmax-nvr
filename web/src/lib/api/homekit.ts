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

export interface HomeKitController {
  id: string;
  admin: boolean;
}

export interface HomeKitEvent {
  time: string;
  event: string;
  controller?: string;
  stream_id?: string;
}

export interface HomeKitSetup {
  qr: string;
  pin: string;
  expires_at: string;
}

export interface HomeKitSettings {
  supported: boolean;
  bridge: {
    enabled: boolean;
    paired: boolean;
    running: boolean;
    port: number;
    pairing_until?: string;
    locked_until?: string;
    error?: string;
  };
  accessories: HomeKitAccessory[];
  controllers: HomeKitController[];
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

export function getHomeKitSetup(method: 'POST' | 'GET', signal: AbortSignal) {
  return apiRequest<HomeKitSetup>(`${path}/setup`, { method, signal, cache: 'no-store' });
}

export function closeHomeKitPairing(signal: AbortSignal) {
  return apiRequest<HomeKitSettings>(`${path}/setup`, { method: 'DELETE', signal });
}

export function revokeHomeKitController(id: string, reset: boolean, signal: AbortSignal) {
  return apiRequest<HomeKitSettings>(`${path}/controllers/${encodeURIComponent(id)}${reset ? '?reset=true' : ''}`, {
    method: 'DELETE', signal,
  });
}

export function getHomeKitAudit(signal: AbortSignal) {
  return apiRequest<{ events: HomeKitEvent[] }>(`${path}/audit`, { signal, cache: 'no-store' });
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
