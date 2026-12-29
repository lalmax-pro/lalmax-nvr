# lalmax-nvr — Storage

## Queries and migrations

- [db.go](db.go) opens SQLite, PostgreSQL and MySQL. Check both fresh schema creation and upgrades in `Init`. Use the helpers in [dialect.go](dialect.go) for SQL translation and placeholder handling. Exercise the relevant driver when changing dialect-specific behavior.
- Follow repository contracts in [contracts.go](contracts.go) and [contracts_api.go](contracts_api.go) to the matching `db_*.go`. For new camera fields check [CameraRow](db_camera.go), selects, scans, inserts, updates and [config conversion](camera_extras.go). Preserve nullable overrides such as `MergeEnabled`.
- Keep timestamps in UTC through `timeToDB`, `parseTime` and `scanTime`. Retain support for existing database formats.
- [db_recording_plan.go](db_recording_plan.go) keys plans by stream. [db_recording.go](db_recording.go) handles recording queries. Keep filters aligned between list and count. Invalidate [the generation cache](recordings_cache.go) after successful recording mutations. Check the cache key when adding filters.

## Cross-driver migration

- [MigrateTo](database_migration.go) holds the exclusive `dbMu` lock from source validation through cutover. Avoid helpers that reacquire the source lock. Keep target initialization and marker creation separate from the data transaction.
- Check [retry eligibility](database_migration_test.go) before clearing anything. Only the matching marker and tables drawn from the source are allowed on a nonempty target. Preserve the marker when clearing rows. Test conversions with nulls, booleans and [binary snapshots](events_ai_alarm_test.go) in addition to per-table counts.
- Reset PostgreSQL sequences before commit. Commit the target before the [configuration callback](../api/handlers_database_migration.go). Only after it succeeds should the live handle, driver and path change, the old handle retire and the recordings cache be invalidated.

Use the [migration workflow](../../.agents/skills/lalmax-nvr-db-migration/SKILL.md)
for local tests and failed cutover diagnosis.

## File and index recovery

[manager.go](manager.go) owns temporary and final paths. For an indexed live
segment, [CommitRecording](recording_commit.go) writes exact metadata under
`.recording-index` before publishing the closed media and indexing it. A nil DB
selects file-only behavior. See [the lifecycle guide](../../docs/recording-lifecycle.md).

Run `RecoverPendingRecordings` before temporary-file cleanup. Preserve the
intent and payload together on retryable failures. Replaying an already indexed
segment must leave one row and must not re-emit live completion events.
Use [recording_commit_test.go](recording_commit_test.go) for failure injection.
Merge append recovery has a [separate journal](../merge/append.go).
