# lalmax-nvr — SFU bridges

## Source and output ownership

- [Service](service.go) owns the room session, capacity slot, output grant and publisher. Request context governs setup. After handoff, stop the handle and wait for `Done` before treating resources as released.
- Keep [runtime validation](../../cmd/lalmax-nvr/sfu_runtime.go) on the negotiated source. Check H.264 profile, packetization and B-frame constraints or Opus. Combined output needs distinct video and audio publications from the same participant in one room. Check sender reports when diagnosing drift.
- Use `NewPersistent` in the NVR. Persist the generated output identity before publishing. Restore historical IDs as denied on restart. Keep credentials out of persistence, logs and status responses. Revoke the grant after the publisher exits.

## Registry changes

[Registry](registry.go) checks ownership and authorization for each operation.
Keep authorization outside the registry lock and recheck the entry afterward.
`pending` covers the active lifetime without a separate ready state. Stop
requests enter `stopping`. Only `stopped` and `failed` entries can be removed.

Run `go test ./internal/sfubridge` from the root. Cover [source termination](source_cleanup_test.go),
[authorization races](registry_test.go) and [restart behavior](persistence_test.go).
See the [service contract](README.md) and [meeting workflow](../../.agents/skills/lalmax-nvr-sfu/SKILL.md).
