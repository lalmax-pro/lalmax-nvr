---
name: lalmax-nvr-config
description: Trace YAML defaults, settings saves, external edits, reload conflicts and runtime rollback in lalmax-nvr. 适用于配置保存后不生效、热重载、配置冲突 409、敏感字段持久化或运行时回滚。
---

# Follow a setting from disk to the running service

Identify the effective config path, field, update method and runtime owner.
Use a temporary YAML file. Report field names and whether a value is present.
Keep secrets, keys and full configuration dumps out of reports.

## Locate the divergence

1. **Startup.** Follow [path resolution and validation](../../../cmd/lalmax-nvr/main.go) through [Load and defaults](../../../internal/config/config.go). Check [key source selection](../../../internal/config/crypto.go) for protected values. Camera rows live in the database and are omitted on YAML save.
2. **Web update.** Compare the [client payload](../../../web/src/lib/api/settings.ts) with the specific handler. Track omitted fields, normalization, mutation, persistence and runtime application. Check both memory and disk after a failure. [VoIP](../../../internal/api/handlers_voip.go) can restart before saving and needs runtime rollback.
3. **Conflict.** [The watcher](../../../internal/config/watcher.go) compares modification time and size. The [system settings path](../../../internal/api/handlers_system.go) also checks config pointer identity. On 409 preserve the intended edit, compare the external version and reconcile before saving. Avoid forcing an overwrite.
4. **Reload.** Compare GET `/api/config/check` with POST `/api/config/reload`. A watcher may report `no_changes`. For `reloaded`, inspect `installReloadedConfigLocked`, subscribers and the component's own apply or restart path. Check the running component separately from the handler's config pointer.

For container mounts, permissions or effective startup arguments, use the
[deployment workflow](../lalmax-nvr-deploy/SKILL.md).

## Focused checks

```sh
go test ./internal/config
go test ./internal/api -run 'Test(Api2SysConfig|PR28R1Watcher|PR28R1Reload|PR28R1SettingsSaveFailure|VoIPSettingsSaveFailure|AIEventPublisherSurvivesSettingsReload)'
```
