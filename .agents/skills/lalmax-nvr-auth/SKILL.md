---
name: lalmax-nvr-auth
description: Trace NVR access decisions across user login, HTTP roles, media publishing, playback and internal streams. 适用于登录失败、普通用户权限、推流或播放被拒、转码与 SFU 内部流授权回归。
---

# Locate the access decision

Identify the route or protocol, operation, role, source stream and output
stream. Record response status and credential presence only. Use synthetic
identities in local tests.

## Follow the relevant policy

- **Dashboard or API.** Check the [outer mount](../../../cmd/lalmax-nvr/app_http.go) and actual [route group](../../../internal/api/handler.go). Trace [user lookup](../../../internal/middleware/auth_multi.go) and [role checks](../../../internal/middleware/rbac.go) separately. Only a successful zero user count selects legacy authentication. Exercise missing credentials, disabled users, regular users and super admins.
- **Publish or play.** Locate the [configured token maps](../../../cmd/lalmax-nvr/main.go). Compare direction, protocol and exact stream ID in [MediaAuthorizer](../../../internal/auth/media.go). Identify whether the caller uses strict authorization or `CheckPlayback`. A logged-in dashboard session alone does not establish media access.
- **Derived output.** Start at [source playback authorization](../../../internal/api/transcode_playback_authorization.go). Verify the source policy before resolving the output. Check that changing the source credential invalidates previous derived RTSP access and that caller authorization stays out of upstream WHEP requests.
- **Internal stream.** Compare reservation, active publication, revocation and restart in [the grant registry](../../../internal/auth/media_internal.go). A historical ID can remain protected without a live publisher. For bridge ownership continue with the [SFU workflow](../lalmax-nvr-sfu/SKILL.md).

## Focused checks

```sh
go test ./internal/auth
go test ./internal/middleware -run 'Test(S2MultiUserAuth|S2RBAC|HomeAssistantReadAndOperatePermissions)'
go test ./internal/api -run 'Test(DerivedPlaybackRoutes|DerivedWHEPDoesNotForward|HomeAssistantMediaRoutesRequire)'
```
