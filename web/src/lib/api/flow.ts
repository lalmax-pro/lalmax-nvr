/**
 * Distribution path from the source to playback and recording.
 */
import { apiRequest } from './client';
import type { StreamStatus } from './streams';

export type CameraFlowState = 'active' | 'idle' | 'unknown' | 'disabled' | 'writing' | 'waiting' | 'paused' | 'error' | 'reconnecting';

export interface CameraFlow {
  camera_id: string;
  name: string;
  status: string;
  protocol: string;
  encoding: string;
  stream_id?: string;
  stream_status?: StreamStatus;
  path?: 'media' | 'direct' | 'unbound';
  media_status?: CameraFlowState;
  error?: string;
  source: {
    active: boolean;
    status?: CameraFlowState;
    url_host?: string;
    transport?: string;
  };
  engine?: {
    active: boolean;
    video_codec?: string;
    audio_codec?: string;
    fps: number;
    last_frame_age_s?: number;
    publisher_protocol?: string;
  };
  recording: {
    status: CameraFlowState;
    paused: boolean;
    merge_pending: number;
  };
  substream: { active: boolean; stream_id?: string; status?: CameraFlowState };
  viewers_by_protocol: Record<string, number>;
}

export async function getCameraFlow(cameraId: string, signal?: AbortSignal): Promise<CameraFlow> {
  return apiRequest<CameraFlow>(`/cameras/${encodeURIComponent(cameraId)}/flow`, { signal });
}

export async function getStreamFlow(streamId: string, signal?: AbortSignal): Promise<CameraFlow> {
  return apiRequest<CameraFlow>(`/streams/${encodeURIComponent(streamId)}/flow`, { signal });
}

export async function getFlowStreams(signal?: AbortSignal): Promise<CameraFlow[]> {
  const res = await apiRequest<{ cameras: CameraFlow[] }>('/flow/streams', { signal });
  return res.cameras || [];
}
