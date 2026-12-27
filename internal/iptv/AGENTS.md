# lalmax-nvr — IPTV

## Import and refresh

- [ParseM3U](parser.go) prefers playlist identifiers and falls back to a normalized name or URL. Changes to this choice affect refresh matching and stream identity. Test duplicate IDs, renamed entries and missing IDs.
- [Import](service.go) persists a job and items before starting asynchronous probes. Commit reuses the source linked to the job and skips enrolled external IDs. Preserve the source ID and external ID used by `channelStreamID` so plans and history stay attached.
- Refresh updates matching [saved channels](../storage/db_iptv.go) and rechecks enabled matches. Preserve user names and controls. Verify that a missing entry does not erase a saved channel and a new entry is not silently enrolled.

## HLS paths

[The proxy](hls_proxy.go) resolves playlist references against the final
response URL. Cover child playlists, URI attributes, redirects and byte ranges.
Preserve [URL and header validation](ssrf.go) and keep saved request headers
scoped to the source origin. Redact nested URLs in diagnostic output.

For server pulls, test `ReconcileSources` with overlapping publish, plan and
event demand. Release one demand at a time and assert a single stop when the
last one ends. See the [media sources workflow](../../.agents/skills/lalmax-nvr-media-sources/SKILL.md).
