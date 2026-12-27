# lalmax-nvr — HTTP middleware

## Authentication and roles

- [auth_multi.go](auth_multi.go) authenticates database users and sets the request user. An empty user table enables legacy fallback with a synthetic super admin. A failed user count must not enable fallback.
- [auth.go](auth.go) provides `NewAuthMiddleware`, authentication failure tracking and the separate `NewRateLimiter` for request limits. Use the shared [password helpers](../auth/password.go). Keep credentials out of logs.
- [rbac.go](rbac.go) reads the injected user. `RequireOperatePermission` requires super admin. `RequireReadPermission` also accepts a regular user. Check the actual route group in [Routes](../api/handler.go) and outer mounts in [buildRouter](../../cmd/lalmax-nvr/app_http.go).
- Test missing credentials, regular users and super admins through the mounted route. See [multi-user tests](s2_middleware_auth_test.go) and [role tests](rbac_test.go).

## Streaming and logs

- [logging.go](logging.go) records request outcomes. When wrapping the response writer, preserve [StatusRecorder](recorder.go) support for WebSocket hijacking and SSE flushing as well as status codes and byte counts.
- For log destinations and the service-log viewer, check [slogutil.go](slogutil.go), [logfile.go](logfile.go) and [logring.go](logring.go).
- Review [security.go](security.go) and [headers.go](headers.go) when changing browser security headers or streaming behavior.
