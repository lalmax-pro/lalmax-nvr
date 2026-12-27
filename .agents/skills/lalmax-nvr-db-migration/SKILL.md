---
name: lalmax-nvr-db-migration
description: Trace SQLite to PostgreSQL or MySQL migration, target validation, copy retries and live cutover. 适用于数据库迁移、目标库非空、复制行数不一致、配置保存失败或重试风险判断。
---

# Diagnose a database migration

Identify the active driver, target driver and last successful stage without
printing DSNs. For schema upgrades within one driver, start with
[storage initialization](../../../internal/storage/AGENTS.md). The
[migration workflow](../../../docs/zh/database-migration.md) copies database
rows, leaving recording files in place.

## Establish which database owns writes

1. **Settings.** Follow [Settings](../../../web/src/routes/Settings.svelte) through the [client](../../../web/src/lib/api/settings.ts) to [database-migration handlers](../../../internal/api/handlers_database_migration.go). GET omits the DSN. POST `/test` checks connectivity. PUT tests and saves the target separately from the active connection. Neither proves the destination is empty.
2. **Preflight.** POST `/run` invokes [MigrateTo](../../../internal/storage/database_migration.go) for SQLite to PostgreSQL or MySQL. Verify a backup and a dedicated target before a real run. A nonempty destination requires a matching `lalmax_migration_meta` identity and compatible table list. Identity uses source path and destination driver, so independently verify the source contents and target ownership.
3. **Copy.** Storage operations pause during migration. A retry clears destination data and recopies from the current source. Preserve the marker and investigate unexpected tables or new writes before any retry. Check the failing table, column conversions, row counts and PostgreSQL sequences.
4. **Cutover.** Destination commit precedes config save and live handle replacement. If config save fails, SQLite stays active and copied rows can remain. Compare saved settings, runtime driver and destination state before retrying. After success verify reads and new writes on the target.

## Local checks

```sh
go test ./internal/storage -run 'Test(BackupAsSQLite|MigrateToRejects|IsResumableMigrationTarget|TableColumnsCountAndClear|CopyTableAndEmptyColumns|CovMigrationCopyHelpers|MigrationQuoteAndIdentity|SQLiteBool|ResetPostgresSequences)'
go test ./internal/api -run 'Test(DatabaseMigrationSettingsDoNotReturnDSN|DatabaseMigrationTargetCanBeTestedAndSaved|RunDatabaseMigrationRequiresConfiguredTarget)'
```

These cover local helpers and settings. For driver changes, use disposable
databases to test copy, failed config save, retry and the first generated ID
after cutover. Never use a production DSN for these tests.
