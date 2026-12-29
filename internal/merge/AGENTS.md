# lalmax-nvr — Segment merge

## Choose the merge path

- [manager.go](manager.go) runs periodic `RunOnce` passes with per-camera config, age, batch and disk limits. `MergeArchivedCamera` must stay scoped to archived rows during a concurrent restore.
- [rolling.go](rolling.go) debounces completion events. `MergeHour` uses the configured UTC window and can consume newly finalized segments immediately. Check both paths when changing selection.
- In [manager.go](manager.go), trace `groupByStreamFormat`, `mergeKey` and `adjacent`. Preserve stream and source identity, binding, continuity, codec parameters, timescales and audio configuration. The same camera and codec can still represent incompatible recordings.

## Preserve playable output

- [parser.go](parser.go) reads sample metadata. [mp4merge.go](mp4merge.go) streams samples through a bounded buffer, patches the mdat size and writes moov last so later appends can extend mdat. Preserve one-based sample description indexes.
- [append.go](append.go) extends compatible files in place. Keep the journal until the file and database agree. `reconcileMergeJournal` checks whether consumed rows remain to decide whether to restore the old file and hidden sources.
- [mjpegmerge.go](mjpegmerge.go) handles JPEG directories separately. Preserve source data on failed replacements.

For window, codec change and gap regressions start with [rolling_test.go](rolling_test.go).
For interrupted appends check [cov_append_test.go](cov_append_test.go) and
[cov_manager_test.go](cov_manager_test.go). To resume playback after replacement,
follow [merge receipts](../storage/db_merge_resume.go) from the original row ID.
