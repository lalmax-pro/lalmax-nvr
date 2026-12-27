---
name: lalmax-nvr-api
description: Implement or debug lalmax-nvr dashboard HTTP contracts across Go Chi routes, role checks, TypeScript clients and Svelte consumers. 适用于新增接口、调整字段、权限校验或前后端返回值不一致。
---

# Change an HTTP contract

Start with the method, route, caller and expected status. Search for both the
route suffix and the client function name. The Web client adds `/api` and
Chi may register the path in nested groups.

## Follow the contract

1. Locate the route in `internal/api/handler.go` and its domain handler. Check `cmd/lalmax-nvr/app_http.go` for outer mounts and injected dependencies. Compare the intended roles with neighboring operations and `internal/middleware/rbac.go`. Test the mounted route for permission changes. A direct handler call skips route middleware.
2. Trace JSON tags, validation, defaults, status and error shape. For updates, distinguish omission from an explicit zero or false. For persistence changes, follow the repository interface in `internal/storage/` to the read and write paths. Check whether a successful save also requires a runtime refresh.
3. Find callers in `web/src/lib/api/` and check exports in `index.ts`. Preserve the client's response unwrapping, error handling and cancellation. Follow consumers into Svelte and update both `web/src/lib/i18n/en.json` and `zh.json` for changed UI text. Look for other consumers before changing a shared response.

## Worked example — recording plans

Compare `internal/api/handlers_recording_plans.go` with
`web/src/lib/api/recording-plans.ts`. A list returns an object containing
`plans`, while the client returns the array. An omitted `enabled` and an
explicit `false` reach Go through a pointer. Check persisted values and
planner refresh as well as the response.

```sh
go test ./internal/api -run 'Test(RecordingPlan_|PauseResume_|PromoteStream_|ProtectedEndpoints_)'
go test ./internal/middleware -run 'Test(S2RBACMiddleware|HomeAssistantReadAndOperatePermissions)'
npm --prefix web test -- RecordingPlans.test.ts
```

Substitute the affected feature's tests for other routes. Cover success,
invalid input and restricted access where relevant. When a UI test mocks
the client, verify the actual JSON envelope separately in a handler test.
