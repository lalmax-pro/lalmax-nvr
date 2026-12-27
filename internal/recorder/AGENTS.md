# lalmax-nvr — Recorder

## Decide who writes

- [planner.go](planner.go) and [scheduler.go](scheduler.go) reconcile stream-keyed plans, event windows and live publishers. Keep the pure decision in [application/recording](../application/recording/decision.go). Unknown publisher state cannot establish a disconnect.
- [ReconcilePlannedWriter](../camera/recording_reconcile.go) checks the owner and binding under the camera lock. Honor both `handled` and `retry`. Starting a fallback task during a pending handoff risks two writers.
- [group_writer.go](group_writer.go) owns subscriptions. [group_session.go](group_session.go) processes queued frames and switches disk writing separately from live delivery. Keep disk I/O out of subscriber callbacks.
- [task.go](task.go) serializes starts and stops per stream. Lifecycle callbacks may re-enter the manager. Invoke them outside the reservation and mutex, preserving transition order.

## Media and segments

- For H.264/H.265, follow the active input in [h264.go](h264.go) or [h265.go](h265.go). Check both media frame subscriptions and RTSP fallback. Preserve non-blocking frame delivery, decoder configuration and random-access starts.
- For grouped input, [access_unit.go](access_unit.go) keeps slices from one coded packet in a single sample. Preserve DTS/PTS relationships across rotation. Check [admission.go](admission.go) for required audio and bounded pre-roll.
- For JPEG and ONVIF, see [mjpeg.go](mjpeg.go), [http_jpeg.go](http_jpeg.go), [timelapse.go](timelapse.go) and [onvif.go](onvif.go). Check camera construction in [manager.go](../camera/manager.go).
- Clean up failed initialization before publishing a segment. Once closed, use [commitSegment](segment_commit.go) to coordinate file publication, indexing and notification. Preserve pending media needed for recovery.

Use the [recording workflow](../../.agents/skills/lalmax-nvr-recording/SKILL.md)
for symptom-specific checks. For handoff changes, exercise stale observations,
concurrent starts and stop/rebuild ordering in [scheduler_policy_test.go](scheduler_policy_test.go)
and [task_test.go](task_test.go).
