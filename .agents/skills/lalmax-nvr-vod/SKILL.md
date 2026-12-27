---
name: lalmax-nvr-vod
description: Diagnose indexed NVR recording playback, HLS/fMP4 seek, merged recording resume and clip exports. 适用于时间轴有录像但无法回放、拖动跳错时间、跨片卡顿、合并后续播失败或导出范围异常。
---

# Trace a recording from wall time to the player

Start with an indexed NVR recording. Note camera ID, stream filter, archive
flag, recording ID, selected wall time and timezone. The [unified timeline](../../../web/src/lib/unified-timeline.ts)
can also include camera-side recordings. For missing disk rows, use the
[recording workflow](../lalmax-nvr-recording/SKILL.md).

## Locate the mismatch

- **Visible entry, missing playlist item.** Compare timeline and playlist queries in [handlers_vod.go](../../../internal/api/handlers_vod.go) using the same scope and RFC3339 bounds. Check overlapping rows, format, MP4 parsing and samples. HTTP 422 with `vod_unsupported_audio` offers the original download.
- **Wrong seek or drift.** Compare [playlist tags](../../../internal/vod/playlist.go) with HLS fragment starts and [clip mapping](../../../web/src/lib/playback.ts). A wall-clock gap can be absent from the media timeline. For drift across files, inspect [per-track shifts](../../../internal/vod/timeline.go), including B-frame display ends and the final audio tail.
- **Retry after merge.** Separate a pending user selection from an automatic checkpoint in [VodPlayer](../../../web/src/lib/components/VodPlayer.svelte). An unfiltered retry sends `resume_from` and `resume_ms` for [receipt verification](../../../internal/storage/db_merge_resume.go). A stream-scoped retry can use a unique covering clip. Preserve the requested scope and avoid guessing between overlapping recordings.
- **Unexpected export bounds.** The export handler accepts up to 24 hours and returns an M3U8 playlist. [ClipWindow and ClipFragments](../../../internal/vod/clip.go) choose samples then expand to decodable GOP boundaries. Compare the selected interval with the first and last included GOPs.

## Focused checks

```sh
go test ./internal/vod
go test ./internal/api -run 'Test(Issue74VOD|Issue74RecordingsTimeline|Issue259MergeResume|G726ContinuousVOD)'
npm --prefix web test -- VodPlayer.test.ts recording-scope.test.ts TimelineWindow.test.ts
```

For a seek regression, test a gap and overlapping clips with distinct IDs.
Verify the selected recording and resulting wall time after a fragment retry.
