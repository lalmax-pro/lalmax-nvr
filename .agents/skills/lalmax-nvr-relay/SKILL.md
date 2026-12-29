---
name: lalmax-nvr-relay
description: Diagnose outgoing RTMP relay tasks in lalmax-nvr, including derived sources, push and pull handshakes, statistics and shutdown races. 适用于转推无流、推流目标连接失败、停止卡死或转推统计异常。
---

# Trace one outbound relay task

Follow the task ID, logical stream ID, optional transcode job ID and status
changes. Both target and pull addresses can contain credentials. Use the
task ID and error code when sharing diagnostics.

## Trace the two connections

1. Compare the [Web client](../../../web/src/lib/api/relay.ts), [create and start handlers](../../../internal/api/handlers_relay.go) and [persisted record](../../../internal/storage/db_relay.go). Creation stores the task. `StartTask` resolves its input when it runs.
2. In [relay.go](../../../internal/relay/relay.go), check that the source is active. Ordinary sources need a valid engine playback URL. Derived sources resolve the logical source and job to a current physical output. The relay does not start an encoder. For an unavailable variant, follow [transcoding](../lalmax-nvr-transcode/SKILL.md).
3. Follow the worker in order. `running` can appear before either handshake completes. `relay_push_failed` points to the destination handshake. `relay_source_failed` points to the subsequent pull. After both connect, compare `trackRelayMedia` on input with push wire counters and write errors before inferring delivery.
4. For stop or restart races, verify both sockets are disposable during handshake. Check `pushReady`, `disposed` and `statsMu` around statistics access. Wait for the previous worker's `done` before reuse. A retained final snapshot can outlive an active task.

## Focused checks

```sh
go test ./internal/api -run TestIssue74Relay
go test -race -count=1 -timeout=180s ./internal/relay
go -C third/lal test -race -count=1 -timeout=120s ./pkg/rtmp -run TestClientSessionDisposeDuringConnect
npm --prefix web test -- RelayTranscodeApi.test.ts
```

The socket tests need loopback listeners. For intermittent failures, use
[the repeated CI checks](../../../.github/workflows/relay-lifecycle.yml)
and report which handshake was in progress when cancellation arrived.
