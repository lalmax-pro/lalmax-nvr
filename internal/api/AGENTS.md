# lalmax-nvr — REST API

## Route ownership

- Register Chi routes in `Handler.Routes` in [handler.go](handler.go). Put endpoint logic alongside related methods in `handlers_*.go`. Check [buildRouter](../../cmd/lalmax-nvr/app_http.go) for dependencies supplied by the running app.
- Check the actual route group and per-route middleware. The protected group prefers `multiUserMW` and falls back to `authMW`. Privileged operations use `RequireOperatePermission`. Some routes outside this group implement their own checks, such as the SFU signaling ticket.
- For dashboard changes, follow the [API workflow](../../.agents/skills/lalmax-nvr-api/SKILL.md). Use `writeJSON` and `writeError` for ordinary JSON responses. Preserve existing error codes and list envelopes.

## Where to look

| Task | Location | What to preserve |
| --- | --- | --- |
| Recording plans | [handlers_recording_plans.go](handlers_recording_plans.go) | Stream identity and planner refresh. Promoting a stream does not create a plan. |
| Recording list and downloads | [handlers_recording.go](handlers_recording.go) | Filtered total, offset and limit. Keep range support for file responses via `http.ServeFile`. |
| HLS proxy | [handlers_hls.go](handlers_hls.go) | Resolve quality and stream ID before building the upstream URL. |
| Camera snapshots | [handlers_snapshot.go](handlers_snapshot.go) | Both snapshot routes use `serveCameraSnapshot`. The in-memory TTL and HTTP cache lifetime are separate. |
| Service logs | [handlers_service_logs.go](handlers_service_logs.go) | Both snapshot and SSE endpoints require operate permission. |
| Health and settings | [handlers_system.go](handlers_system.go) | Distinguish public health from protected details. Check runtime rollback on settings failures. |

## Tests

`TestHandler` takes a caller-supplied repository and store and bypasses auth.
`TestHandlerWithAuth` authenticates and then injects a super admin. For a
regular-user denial, mount the route with a user role, as in
[GB28181 control tests](issue74_gb_handlers_test.go). Use `t.Helper()` in test helpers.
