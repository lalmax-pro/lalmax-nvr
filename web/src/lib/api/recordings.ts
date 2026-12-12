/**
 * Recording API — list, download, frames, stats, archives
 */
import { apiRequest, apiRequestBlob, getAuthHeader, getCredentials } from './client';

// --- Types ---

export interface Recording {
  id: string;
  camera_id: string;
  stream_id?: string;
  file_path: string;
  format: 'h264' | 'mjpeg' | 'h265' | 'timelapse' | 'aac' | 'g711' | 'opus';
  started_at: string;
  ended_at: string;
  duration: number;
  file_size: number;
  frame_count: number;
  merged: boolean;
  merge_status?: string;
  archived?: boolean;
  reconnected_at?: string;
  gap_reason?: string;
  locked?: boolean;
}

export interface FrameInfo {
  filename: string;
  index: number;
}

export interface FramesResponse {
  frames: FrameInfo[];
}

export interface RecordingListResponse {
  recordings: Recording[];
  total?: number;
}

export type RecordingSourceKind = 'camera' | 'plan' | 'stream';

export interface RecordingSource {
  id: string;
  name: string;
  kind: RecordingSourceKind;
  stream_id?: string;
  archived?: boolean;
  enabled: boolean;
  status?: string;
  protocol?: string;
}

export interface RecordingSourcesResponse {
  sources: RecordingSource[];
}

export interface StorageStats {
  total_bytes: number;
  used_bytes: number;
  recording_count: number;
  camera_count: number;
}

export interface DailyStats {
  date: string;
  recordings: number;
  total_size: number;
  cameras?: Record<string, number>;
}

export interface ArchiveGroup {
  id: string;
  name: string;
  recording_count: number;
  total_size: number;
  archived_at: string;
  archive_retention_days: number;
}

export interface ArchiveListResponse {
  archives: ArchiveGroup[];
}

// --- Recordings ---

export type RecordingScope = { archived?: boolean; stream_id?: string };

function applyScope(q: URLSearchParams, scope: RecordingScope) {
  if (scope.archived !== undefined) q.set('archived', String(scope.archived));
  if (scope.stream_id) q.set('stream_id', scope.stream_id);
}

export async function listRecordings(params: RecordingScope & {
  camera_id?: string;
  format?: string;
  merged?: boolean;
  offset?: number;
  limit?: number;
  start?: string;
  end?: string;
  sort_by?: string;
  order?: string;
  search?: string;
  signal?: AbortSignal;
} = {}): Promise<RecordingListResponse> {
  const queryParams = new URLSearchParams();

  if (params.camera_id) queryParams.set('camera_id', params.camera_id);
  if (params.format) queryParams.set('format', params.format);
  if (params.merged !== undefined) queryParams.set('merged', String(params.merged));
  if (params.offset !== undefined) queryParams.set('offset', String(params.offset));
  if (params.limit !== undefined) queryParams.set('limit', String(params.limit));
  if (params.start) queryParams.set('start', params.start);
  if (params.end) queryParams.set('end', params.end);
  if (params.sort_by) queryParams.set('sort_by', params.sort_by);
  if (params.order) queryParams.set('order', params.order);
  if (params.search) queryParams.set('search', params.search);
  applyScope(queryParams, params);

  const query = queryParams.toString();
  const endpoint = query ? `/recordings?${query}` : '/recordings';

  const { signal } = params;
  return apiRequest<RecordingListResponse>(endpoint, { signal });
}

export async function listRecordingSources(
  includeArchived = true,
  signal?: AbortSignal
): Promise<RecordingSource[]> {
  const query = includeArchived ? '?include_archived=true' : '';
  const res = await apiRequest<RecordingSourcesResponse>(`/recordings/sources${query}`, { signal });
  return res.sources || [];
}

export async function getRecording(id: string, signal?: AbortSignal): Promise<Recording> {
  return apiRequest<Recording>(`/recordings/${id}`, { signal });
}

export async function deleteRecording(
  id: string,
  signal?: AbortSignal
): Promise<{ status: string }> {
  return apiRequest<{ status: string }>(`/recordings/${id}`, {
    method: 'DELETE',
    signal,
  });
}

export async function batchDeleteRecordings(
  ids: string[],
  signal?: AbortSignal
): Promise<void> {
  await apiRequest<void>('/recordings/batch-delete', {
    method: 'POST',
    body: JSON.stringify({ ids }),
    signal,
  });
}

export function getRecordingDownloadUrl(id: string): string {
  return `/api/recordings/${encodeURIComponent(id)}/download`;
}

/** Direct playback URL with ?token= auth — enables browser Range requests (no full-file blob). */
export function getRecordingPlaybackUrl(id: string): string {
  let url = getRecordingDownloadUrl(id);
  const creds = getCredentials();
  if (creds) {
    const token = btoa(`${creds.username}:${creds.password}`);
    url += `?token=${encodeURIComponent(token)}`;
  }
  return url;
}

export interface TimelineEntry {
  id: string;
  camera_id: string;
  started_at: string;
  ended_at: string;
  duration: number;
  format: Recording['format'];
  merged: boolean;
  gap_reason?: string;
  locked?: boolean;
}

export async function getRecordingsTimeline(
  cameraId: string,
  start: string,
  end: string,
  signal?: AbortSignal,
  scope: RecordingScope = {}
): Promise<TimelineEntry[]> {
  const q = new URLSearchParams({ camera_id: cameraId, start, end });
  applyScope(q, scope);
  const res = await apiRequest<{ entries: TimelineEntry[] }>(`/recordings/timeline?${q}`, { signal });
  return res.entries || [];
}

export function getVodPlaylistUrl(cameraId: string, start: string, end: string, scope: RecordingScope = {}): string {
  const q = new URLSearchParams({ start, end });
  applyScope(q, scope);
  return `/api/cameras/${encodeURIComponent(cameraId)}/playback/playlist.m3u8?${q}`;
}

export function getVodExportUrl(cameraId: string, start: string, end: string, scope: RecordingScope = {}): string {
  const q = new URLSearchParams({ start, end });
  applyScope(q, scope);
  const creds = getCredentials();
  if (creds) q.set('token', btoa(`${creds.username}:${creds.password}`));
  return `/api/cameras/${encodeURIComponent(cameraId)}/playback/export.m3u8?${q}`;
}

export type UnifiedSource = 'nvr' | 'gb' | 'onvif';

export interface UnifiedTimelineClip {
  id: string;
  camera_id: string;
  started_at: string;
  ended_at: string;
  duration: number;
  format?: Recording['format'];
  source: UnifiedSource;
  merged?: boolean;
  gap_reason?: string;
  locked?: boolean;
  token?: string;
}

export async function setRecordingLocked(id: string, locked: boolean): Promise<void> {
  await apiRequest<void>(`/recordings/${encodeURIComponent(id)}/${locked ? 'lock' : 'unlock'}`, {
    method: 'POST',
  });
}

export function openRecordingDownload(id: string): void {
  const a = document.createElement('a');
  a.href = getRecordingPlaybackUrl(id);
  a.download = `recording_${id}.mp4`;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
}

export async function downloadRecording(
  id: string,
  onProgress?: (loaded: number, total: number) => void
): Promise<void> {
  if (!onProgress) {
    openRecordingDownload(id);
    return;
  }
  const url = `/api/recordings/${encodeURIComponent(id)}/download`;

  const blob = await new Promise<Blob>((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('GET', url);

    const authHeader = getAuthHeader();
    if (authHeader) {
      xhr.setRequestHeader('Authorization', authHeader);
    }

    xhr.responseType = 'blob';

    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(xhr.response);
      } else {
        reject(new Error(`HTTP ${xhr.status}`));
      }
    };

    xhr.onerror = () => reject(new Error('Network error'));

    if (onProgress) {
      xhr.onprogress = (e) => {
        if (e.lengthComputable) {
          onProgress(e.loaded, e.total);
        }
      };
    }

    xhr.send();
  });

  const objectUrl = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = objectUrl;
  a.download = `recording_${id}.mp4`;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(objectUrl);
}

// --- Frames (MJPEG recordings) ---

export async function listFrames(
  recordingId: string,
  signal?: AbortSignal
): Promise<FramesResponse> {
  return apiRequest<FramesResponse>(`/recordings/${recordingId}/frames`, { signal });
}

export async function loadFrameBlob(
  recordingId: string,
  frameIndex: number,
  signal?: AbortSignal
): Promise<string> {
  const blob = await apiRequestBlob(`/recordings/${recordingId}/download?frame=${frameIndex}`, { signal });
  return URL.createObjectURL(blob);
}

export async function loadRecordingVideoBlob(
  recordingId: string,
  signal?: AbortSignal
): Promise<string> {
  const blob = await apiRequestBlob(`/recordings/${recordingId}/download`, { signal });
  return URL.createObjectURL(blob);
}

// --- Stats ---

export async function getStats(signal?: AbortSignal): Promise<StorageStats> {
  return apiRequest<StorageStats>('/stats', { signal });
}

export async function getStatsTrends(
  days: number = 7,
  signal?: AbortSignal
): Promise<DailyStats[]> {
  return apiRequest<DailyStats[]>(`/stats/trends?days=${days}`, { signal });
}

// --- Archives ---

export async function listArchives(signal?: AbortSignal): Promise<ArchiveListResponse> {
  return apiRequest<ArchiveListResponse>('/archives', { signal });
}

export async function restoreArchiveGroup(
  cameraID: string,
  signal?: AbortSignal
): Promise<{ status: string }> {
  return apiRequest<{ status: string }>(`/archives/${cameraID}/restore`, {
    method: 'POST',
    signal,
  });
}

export async function listArchiveRecordings(
  cameraID: string,
  params?: { offset?: number; limit?: number; signal?: AbortSignal }
): Promise<RecordingListResponse> {
  const queryParams = new URLSearchParams();
  if (params?.offset !== undefined) queryParams.set('offset', String(params.offset));
  if (params?.limit !== undefined) queryParams.set('limit', String(params.limit));
  const query = queryParams.toString();
  const endpoint = query ? `/archives/${cameraID}/recordings?${query}` : `/archives/${cameraID}/recordings`;
  return apiRequest<RecordingListResponse>(endpoint, { signal: params?.signal });
}

export async function deleteArchiveGroup(
  cameraID: string,
  signal?: AbortSignal
): Promise<{ status: string }> {
  return apiRequest<{ status: string }>(`/archives/${cameraID}`, { method: 'DELETE', signal });
}

export async function deleteArchiveRecording(
  cameraID: string,
  recordingID: string,
  signal?: AbortSignal
): Promise<{ status: string }> {
  return apiRequest<{ status: string }>(`/archives/${cameraID}/recordings/${recordingID}`, {
    method: 'DELETE',
    signal,
  });
}

export async function setArchiveRetention(
  cameraID: string,
  retentionDays: number,
  signal?: AbortSignal
): Promise<{ status: string }> {
  return apiRequest<{ status: string }>(`/archives/${cameraID}/retention`, {
    method: 'PUT',
    body: JSON.stringify({ retention_days: retentionDays }),
    signal,
  });
}
