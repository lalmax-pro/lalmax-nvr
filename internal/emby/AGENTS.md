# lalmax-nvr — Emby

## Library and playback identity

- [AddItem](service.go) derives the NVR stream ID from the external Emby item ID. Distinguish both from the local row ID in [item queries](../storage/db_emby.go). Keep the NVR stream name synchronized when adding an item.
- Config reads expose `has_token`. A blank token on save can reuse the stored value. Use a [mock Emby server](../api/handlers_emby_integration_test.go) and omit API keys, signed URLs and request headers from diagnostics.
- Keep playlist creation inside `PlaylistURLProvider` so each reopen can request fresh PlaybackInfo. Preserve origin-scoped headers. Emby runtime ticks are 100 ns each.

## Publication lifetime

Compare the persisted publish and loop flags with the active stream map,
completion timer and epoch in [the service](service.go). A map value of
false can represent an active one-shot stream. Check membership separately.

Exercise [stale completion after restart](service_branches_test.go) and
[asynchronous stop](service_test.go). An old callback or fallback timer must
leave a newer publication alone. Check recovery of enabled items and ensure
stopping Emby leaves unrelated IPTV pulls running.

Use the [media sources workflow](../../.agents/skills/lalmax-nvr-media-sources/SKILL.md)
for shared puller and local database checks.
