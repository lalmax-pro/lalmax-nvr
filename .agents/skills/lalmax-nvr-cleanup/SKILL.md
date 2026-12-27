---
name: lalmax-nvr-cleanup
description: Trace recording retention, disk pressure, archived cameras, orphan reports and index repair. 适用于录像提前删除、磁盘超限未释放、归档保留、文件与索引不一致或时长修复。
---

# Explain one cleanup decision

Use a temporary storage root and test database for reproduction. Inspect the
recording ID, camera, UTC end time, archive and lock flags, file existence
and disk usage. Running the cleanup loop starts a pass immediately.

## Identify the selecting phase

- **Age.** Compare [RunOnce and retention](../../../internal/cleanup/cleanup.go) with the [SQL predicates](../../../internal/storage/db_recording.go). Regular cameras fall back to global days when the override is nonpositive. Archived cameras use their own retention. Nonpositive archive retention keeps their recordings. Locked or unfinished rows are excluded from these queries.
- **Disk pressure.** Check the integer used percentage against the threshold. This pass can select younger finished, unlocked, nonarchived recordings oldest first. Check failed IDs, bounded candidate expansion and the next usage sample before changing retention.
- **File and index disagree.** Follow [pending recording recovery](../../../internal/storage/recording_commit.go) before deletion logs. Distinguish an unlink failure, an already missing file and a failed index deletion. Unindexed final files are reported and retained. Use the [recording workflow](../lalmax-nvr-recording/SKILL.md) to trace the writer.
- **Repair only.** Missing pending JPEG or MJPEG files can have their merge status marked failed. Check [ffprobe wiring](../../../cmd/lalmax-nvr/main.go) and `RepairZeroDurationRecordings` eligibility for a zero duration. Keep health-event retention separate from media retention.

## Focused checks

```sh
go test ./internal/cleanup
go test ./internal/storage -run 'Test(ListExpiredRecordings|ListOldestRecordings|ListArchivedCameras|ListCamerasExcludesArchived)'
```
