# lalmax-nvr — Transcoding

## Ownership

- [Service](service.go) coordinates persisted job intent with the [repository](repository.go). Match both job generation and profile revision. After a slow probe, re-read current intent before starting work. A stop or delete can arrive during the probe.
- [Manager](manager.go) owns processes under the NVR lifecycle context. Multiple jobs can share a `WorkKey`. Keep all owners when restarting shared work and release the process only after the last owner leaves.
- [Demand leases](demand.go) are ephemeral consumer interest within a job. Keep lease tokens out of URLs and storage. [Waiting for readiness](demand_wait.go) leaves release to the caller. Check timeout and cancellation paths.
- [Variants](variants.go) expose logical IDs to clients. Keep physical output names and credential-bearing endpoints inside the [media adapter](../media/transcode_adapter.go) and trusted playback path.

## Backend changes

Use configured [tool paths](config.go) and validated profiles for
[FFmpeg](ffmpeg.go) and [GStreamer](gstreamer.go). Keep capability checks
aligned with the actual pipeline. [ProbeService](probe_service.go) invalidates
the previous approval when rechecking and verifies freshness and fingerprint.

Follow [executor.go](executor.go) through resolution, reservation, process
start, media readiness and cleanup. Cover both direct execution and the
[isolated worker](worker.go) when changing a template. Revoke output access
before fallible cleanup and preserve retries on partial failure.

Use the [transcode workflow](../../.agents/skills/lalmax-nvr-transcode/SKILL.md)
for cross-package tests and [recovery tests](service_recovery_test.go) for
stale probes, restart backoff and stopped jobs.
