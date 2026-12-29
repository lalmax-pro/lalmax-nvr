# lalmax-nvr — Media authorization

- [MediaAuthorizer](media.go) looks up internal grants first. For ordinary streams, check protocol-specific credentials before the shared media map. Publish and playback are independent directions.
- Preserve the distinction between strict `AuthorizePlayback` and `CheckPlayback`. Only the latter allows ordinary playback when all playback maps are empty. With any playback policy configured, a missing stream entry must fail closed.
- [Internal reservations](media_internal.go) reject collisions with configured credentials and active grants. Revocation keeps a deny-only entry. Restoration must leave any active reservation intact. `InternalPlaybackRequired` also covers retired IDs. `ActiveInternalPublisher` excludes derived and retired outputs.
- Test the original stream and derived RTSP access before and after a source credential change. Use [grant tests](media_internal_test.go) and [HTTP policy tests](../api/handlers_transcode_authorization_test.go). Keep credentials out of URLs in diagnostics and assertion messages.

For HTTP users and roles see [middleware](../middleware/AGENTS.md).
Follow the [access workflow](../../.agents/skills/lalmax-nvr-auth/SKILL.md)
when a change crosses those boundaries.
