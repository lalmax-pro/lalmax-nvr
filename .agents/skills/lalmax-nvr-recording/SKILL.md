---
name: lalmax-nvr-recording
description: Trace or change lalmax-nvr recording plans, event windows, writer ownership, segment indexing, crash recovery and merge continuity. 适用于有流无录像、重复录制、换绑串流、文件存在但时间轴缺失。
---

# Trace one recording

Use one affected time range. Identify the stream ID, camera binding at that time,
and any source or binding revision in the recording metadata. A camera can
change streams. Comparing only its current name can hide a handoff.

## Start at the first missing result

| Observation | Trace |
| --- | --- |
| Live video, no writer | Check the persisted plan in `internal/storage/db_recording_plan.go`, then `refreshRecordingPlans` in `internal/api/handlers_recording_plans.go`. Compare the planner snapshot, event window and publisher state in `internal/recorder/scheduler.go` with `internal/application/recording/decision.go`. A plan read failure must not switch recordings off. |
| Duplicate writer or recording after rebind | Follow `SetWriteSwitch` in `cmd/lalmax-nvr/recording_wiring.go` to [ReconcilePlannedWriter](../../../internal/camera/recording_reconcile.go). Check who owns disk writes and whether an old callback still targets the new binding. A group subscription can stay live with writing off. |
| Writer runs, no playable segment | Follow the active writer to the first decodable keyframe, track configuration, rotation and muxer close. Check the temporary file and commit error before investigating the timeline. |
| File present, missing from list | Follow `commitSegment` in `internal/recorder/segment_commit.go` into `internal/storage/recording_commit.go`. Compare pending intent, final path, indexed row, query filters and cache generation. Preserve media and journal together. See [recovery ordering](../../../docs/recording-lifecycle.md). |
| Gap appears after merge | Compare original source identities and UTC ranges in `internal/merge/manager.go` (`mergeKey`, `adjacent`). Distinguish periodic selection from rolling append. Check archive scope and locks before blaming playback. |

## Reproduce the affected transition

Choose the matching checks from the repository root. For a regression, add a
case that changes one input mid-operation, such as a rebind during a writer
handoff or a failed index insert followed by recovery. Assert the owner and
row count after a second reconciliation or replay.

```sh
go test ./internal/application/recording
go test ./internal/recorder -run 'Test(Scheduler|TaskManager|GroupWriterRebind|Issue259.*Rebind|HEVCWriterRecovers)'
go test ./internal/storage -run TestRecordingIntent
go test ./internal/merge -run 'Test(MergeHour|MergeWindowUTC|Issue259MergeGap)'
```
