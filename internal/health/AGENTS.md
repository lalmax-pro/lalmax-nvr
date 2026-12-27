# lalmax-nvr — Camera health

## Recorder lifecycle

- [Manager](manager.go) polls status every ten seconds. Preserve both StreamHub subscriptions when replacing a recorder. Remove the old stats and freeze subscriptions and camera state on removal. Keep frame callbacks nonblocking.
- [Freeze detection](freeze.go) checks elapsed wall time since the last frame while recording. On a frozen camera, `OnFrame` updates the timestamp and signals the manager without blocking. A single wakeup can cover several cameras. Check only for recoveries on wakeup and leave new detections to the periodic tick. Exercise both paths in the [StreamHub regression tests](manager_test.go).
- Status transitions update both [quality trackers](quality.go). Keep the one-hour trend window distinct from the 24-hour baseline. A pause can affect uptime while remaining ineligible for [automatic restart](auto_remediate.go).

## Alert delivery

[Alerts](alerts.go) deduplicate by camera, type and message. Avoid adding
volatile values to messages when they belong in metadata. The [storage
adapter](../storage/health.go) writes health history before mirroring the
event. Verify both writes when testing partial failures.

See the [health workflow](../../.agents/skills/lalmax-nvr-health/SKILL.md).
