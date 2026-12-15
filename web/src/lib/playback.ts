export type TimelineClip = {
  id: string;
  started_at: string;
  ended_at: string;
  duration: number;
  mediaStartMs?: number;
};

export function dayStartFromISO(dateStr: string): Date {
  const d = new Date(/^\d{4}-\d{2}-\d{2}$/.test(dateStr) ? dateStr + 'T00:00:00' : dateStr);
  d.setHours(0, 0, 0, 0);
  return d;
}

export function wallMsToHour(wallMs: number, dayStart: Date): number {
  return (wallMs - dayStart.getTime()) / 3600000;
}

export function hourToWallMs(hour: number, dayStart: Date): number {
  return dayStart.getTime() + hour * 3600000;
}

export function mediaOffsetToWallMs(clips: TimelineClip[], mediaMs: number): number {
  let acc = 0;
  for (const clip of clips) {
    const dur = Math.max(0, (clip.duration || 0) * 1000);
    acc = clip.mediaStartMs ?? acc;
    if (mediaMs < acc + dur) {
      return new Date(clip.started_at).getTime() + (mediaMs - acc);
    }
    acc += dur;
  }
  if (clips.length === 0) return 0;
  return new Date(clips[clips.length - 1].ended_at).getTime();
}

export function wallMsToMediaOffset(clips: TimelineClip[], wallMs: number, recordingId?: string): { clip: TimelineClip; offsetSec: number; mediaMs: number } | null {
  let acc = 0;
  // Limit an explicit click to that recording, but retain absolute HLS offsets.
  const prefer = recordingId && clips.some(c => c.id === recordingId);
  let nearest: { clip: TimelineClip; offsetSec: number; mediaMs: number; dist: number } | null = null;
  for (const clip of clips) {
    const start = new Date(clip.started_at).getTime();
    acc = clip.mediaStartMs ?? acc;
    const durMs = Math.max(0, clip.duration * 1000);
    if (prefer && clip.id !== recordingId) {
      acc += durMs;
      continue;
    }
    const end = start + durMs;
    if (wallMs >= start && wallMs < end) {
      return { clip, offsetSec: (wallMs - start) / 1000, mediaMs: acc + (wallMs - start) };
    }
    const distStart = Math.abs(wallMs - start);
    const distEnd = Math.abs(wallMs - end);
    if (!nearest || distStart < nearest.dist) {
      nearest = { clip, offsetSec: 0, mediaMs: acc, dist: distStart };
    }
    if (distEnd < nearest.dist) {
      nearest = { clip, offsetSec: durMs / 1000, mediaMs: acc + durMs, dist: distEnd };
    }
    acc += durMs;
  }
  return nearest ? { clip: nearest.clip, offsetSec: nearest.offsetSec, mediaMs: nearest.mediaMs } : null;
}

// Use the player’s actual VOD timeline, not the independently paginated
// recording list. Hls.js propagates PROGRAM-DATE-TIME within each recording.
export function playlistClips(fragments: readonly {
  start: number;
  duration: number;
  programDateTime: number | null;
  relurl?: string;
  url?: string;
}[]): TimelineClip[] {
  const clips: TimelineClip[] = [];
  for (const { start, duration, programDateTime, relurl, url } of fragments) {
    if (programDateTime == null || !Number.isFinite(programDateTime) || duration <= 0) continue;
    const match = (relurl || url || '').match(/\/playback\/([^/?#]+)\/f\d+-\d+\.m4s(?:[?#]|$)/);
    let id = String(start);
    if (match) {
      try { id = decodeURIComponent(match[1]); } catch { id = match[1]; }
    }
    clips.push({
      id,
      mediaStartMs: start * 1000,
      started_at: new Date(programDateTime).toISOString(),
      ended_at: new Date(programDateTime + duration * 1000).toISOString(),
      duration,
    });
  }
  return clips;
}
