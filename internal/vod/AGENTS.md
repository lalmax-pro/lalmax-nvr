# lalmax-nvr — Recorded playback

## Timing and selection

- [FragmentRange](fmp4.go) uses inclusive sample indexes. Keep keyframe splitting and [export clipping](clip.go) consistent. A cut inside a GOP may require earlier and later samples for independent decoding.
- [playlist.go](playlist.go) emits a new init map and discontinuity at recording boundaries. Program date-time follows the recording start plus the first selected fragment's decode offset. Preserve wall time when applying media clock shifts.
- [timeline.go](timeline.go) derives offsets from the selected tracks. Rounded playlist durations can accumulate error. Account for composition offsets, individual track timescales and the final AAC tail.
- [WriteShiftedFragment](fmp4.go) translates decode clocks while preserving sample payload and composition offsets. Keep `shift_ns` in fragment URLs through [HTTP serving](../api/handlers_vod.go) so different windows can address different bytes.

## Regression checks

Use [timeline tests](timeline_test.go) for multi-file drift and [A/V fragment tests](av_fragment_test.go)
for audio boundaries, sync samples and payload offsets. For a browser seek
or merge retry follow the [VOD workflow](../../.agents/skills/lalmax-nvr-vod/SKILL.md).
