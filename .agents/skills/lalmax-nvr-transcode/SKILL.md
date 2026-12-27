---
name: lalmax-nvr-transcode
description: Trace lalmax-nvr FFmpeg or GStreamer transcode jobs, capability checks, demand leases, output readiness and derived playback. 适用于转码探测失败、任务起不来、按需转码不停、派生流不可播或重启后未恢复。
---

# Trace a transcode job

Correlate the source engine, app and stream with job ID, generation, profile
revision and run policy. The [catalog](../../../internal/transcode/variants.go)
derives a logical variant ID from the job. The manager assigns a fresh physical
output ID when starting work, and multiple jobs can share it. Correlate these
inside the service and report domain error codes without media URLs or tokens.

## Follow the observed symptom

- **Save or start rejected.** Check [job handlers](../../../internal/api/handlers_transcode_jobs.go) and [service](../../../internal/transcode/service.go) against the stored generation and profile revision. For `probe_required`, check the configured binary paths and [probe result](../../../internal/transcode/probe_service.go) for that exact configuration. A local shell's FFmpeg version cannot establish which tools the service found.
- **Source or publish unavailable.** [TranscodeAdapter](../../../internal/media/transcode_adapter.go) resolves an active embedded source to RTSP and reserves a separate loopback RTMP output. Check app identity, playback authorization, RTMP listener and output collisions. External engines and chained internal outputs are rejected.
- **Process alive, output unavailable.** Follow [BackendExecutor.Ready](../../../internal/transcode/executor.go) and [Manager.run](../../../internal/transcode/manager.go). Look for an active H.264 output and a fresh video timestamp from this run. Audio and metadata alone can increase byte counters. Check startup timeout separately from later media loss.
- **Unexpected restart or lingering process.** Compare persisted stop intent with the policy. Automatic recovery handles `always`. A `manual` job needs an explicit start. For `on_demand`, trace [lease acquisition and release](../../../internal/transcode/demand.go), including [HA preload](../../../internal/api/home_assistant_preload.go). Rearming clears stop intent. A new consumer is still required. Other jobs may own the same work.
- **Output runs but a viewer fails.** Check [source authorization](../../../internal/api/transcode_playback_authorization.go) before [resolving the selected output](../../../internal/api/transcode_playback_resolver.go). A demand lease expresses interest only. Preserve access checks and return an error if the selected variant is unavailable.

## Focused checks

```sh
go test ./internal/transcode -run 'Test(Always|Manager|Demand|ReconcileDemand|StoppedOnDemand|PrepareDemand|ProbeService|S2BackendExecutorReady)'
go test ./internal/media -run 'Test(Transcode|DerivedPlayback)'
go test ./internal/api -run 'Test(Transcode|Derived|HAPreload)'
npm --prefix web test -- TranscodeJobs.test.ts TranscodingApi.test.ts TranscodingSettings.test.ts
```

For lifecycle changes, test two consumers sharing one output, a stale
generation and the last release. Verify actual backend capabilities in the
target runtime when the issue depends on installed codecs or plugins.
