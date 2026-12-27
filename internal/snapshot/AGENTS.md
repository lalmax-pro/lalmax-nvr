# lalmax-nvr — Snapshot capture

## Shared work

- [Manager.Get](manager.go) shares one running capture per key. A zero TTL bypasses saved results but can still join an in-flight capture. Treat returned JPEG bytes as read-only.
- Keep the work deadline independent of any single waiter. Cancel shared work when the last waiter leaves. A late worker must check job identity before removing a replacement or populating its cache entry.
- Check [preview keys](../api/snapshot_sources.go) for size, source and binding or frame identity. The periodic file and legacy stale image are handled separately in [HTTP handlers](../api/handlers_snapshot.go).

## Image contracts

[Size](image.go) bounds the image without enlarging it. Zero means unconstrained
inside the package. The HTTP parser validates explicitly supplied dimensions.
Keep byte and decoded pixel limits in place. Keyframes need an Annex B access
unit with parameter sets. Avoid returning raw FFmpeg arguments in errors.

Exercise [cancellation and cache behavior](manager_test.go) and [image decoding](image_test.go).
See the [snapshot workflow](../../.agents/skills/lalmax-nvr-snapshot/SKILL.md).
