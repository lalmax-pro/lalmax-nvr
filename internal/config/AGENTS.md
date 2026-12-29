# lalmax-nvr — Configuration

## Adding a setting

- Follow the YAML field through [Load, ApplyDefaults, Validate and Save](config.go). Loading applies defaults and handles decryption. Startup calls validation separately in [main](../../cmd/lalmax-nvr/main.go). Check reload and API validation explicitly. Test omission and an explicit zero or false where they differ.
- Save uses a copy, omits camera rows and renames a temporary file in the same directory. Clone mutable nested data before transforming it. For sensitive fields check [key selection and field handling](crypto.go), API redaction and round-trip tests using synthetic values.
- Verify the owner of the running setting. Updating the config pointer does not restart previously constructed services. Check [settings handlers](../api/handlers_system.go) and the affected service's apply path.

## Watcher ownership

[ReloadWithGuard](watcher.go) acquires the owner's guard before the watcher
mutex. Install the replacement under the owner guard. Release both locks
before callbacks, which may reenter the watcher. Preserve [reentrancy tests](watcher_reentrant_test.go).

Keep conflict checks on normal saves. `UpdateConfig` mutates the live object
before writing. A write failure alone does not undo the mutation. Test
runtime state, in-memory values and file contents after failed saves.

See the [configuration workflow](../../.agents/skills/lalmax-nvr-config/SKILL.md).
