import { describe, expect, it } from 'vitest';
import { mediaOffsetToWallMs, wallMsToMediaOffset, playlistClips } from '../playback';
import type { Recording } from '$lib/api';

const rec = (id: string, start: string, end: string, duration: number, format: Recording['format'] = 'h264'): Recording => ({
  id,
  camera_id: 'cam',
  file_path: '',
  format,
  started_at: start,
  ended_at: end,
  duration,
  file_size: 1,
  frame_count: 1,
  merged: false,
});

describe('playback wall-clock mapping', () => {
  it('maps media time into a gap-aware wall clock', () => {
    const clips = [
      rec('a', '2026-09-02T00:00:00Z', '2026-09-02T00:10:00Z', 600),
      rec('b', '2026-09-02T00:20:00Z', '2026-09-02T00:30:00Z', 600),
    ];
    const wall = mediaOffsetToWallMs(clips, 650 * 1000);
    expect(new Date(wall).toISOString()).toBe('2026-09-02T00:20:50.000Z');
  });

  it('never substitutes the next file for an explicit seek', () => {
    const a = rec('a', '2026-09-02T00:00:00Z', '2026-09-02T00:00:01Z', 1);
    const b = rec('b', '2026-09-02T00:00:01Z', '2026-09-02T00:00:02Z', 1);
    const boundary = Date.parse(b.started_at);
    expect(wallMsToMediaOffset([a], boundary, 'b')).toBeNull();
    expect(wallMsToMediaOffset([a, b], boundary, 'a')?.mediaMs).toBe(999);
    expect(wallMsToMediaOffset([a, b], boundary)?.clip.id).toBe('b');
  });

  it('maps a wall-clock click onto the nearest clip', () => {
    const clips = [
      rec('a', '2026-09-02T00:00:00Z', '2026-09-02T00:10:00Z', 600),
      rec('b', '2026-09-02T00:20:00Z', '2026-09-02T00:30:00Z', 600),
    ];
    const mapped = wallMsToMediaOffset(clips, Date.parse('2026-09-02T00:25:00Z'));
    expect(mapped?.clip.id).toBe('b');
    expect(mapped?.offsetSec).toBe(300);
  });

  it('uses the complete HLS clock across midnight and omitted recordings', () => {
    const midnight = Date.parse('2026-09-03T00:00:00Z');
    const clips = playlistClips([
      { start: 0, duration: 2, programDateTime: midnight - 1000 },
      { start: 2, duration: 2, programDateTime: midnight + 1000 },
      // A file skipped by the server contributes wall time but no media time.
      { start: 4, duration: 1, programDateTime: midnight + 9000 },
    ]);
    expect(wallMsToMediaOffset(clips, midnight + 1500)?.mediaMs).toBe(2500);
    expect(mediaOffsetToWallMs(clips, 2500)).toBe(midnight + 1500);
    expect(mediaOffsetToWallMs(clips, 4000)).toBe(midnight + 9000);
    expect(wallMsToMediaOffset(clips, midnight + 9500)?.mediaMs).toBe(4500);
  });

  it('keeps offsets beyond a page and across undated fragments', () => {
    const clips = playlistClips(Array.from({ length: 1200 }, (_, i) => ({
      start: i, duration: 1, programDateTime: i === 1 ? null : i * 1000,
    })));
    expect(wallMsToMediaOffset(clips, 1199500)?.mediaMs).toBe(1199500);
    expect(mediaOffsetToWallMs(clips, 1199500)).toBe(1199500);
  });
});
