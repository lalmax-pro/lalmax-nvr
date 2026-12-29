---
name: lalmax-nvr-health
description: Trace camera health, frame stalls, stability trends, alert delivery and automatic recorder recovery. 适用于摄像头离线、冻结误报、帧率异常、健康告警丢失、自动重启或重新发现异常。
---

# Trace one camera health transition

Record camera ID, recorder status, effective overrides and a UTC interval.
Use [camera health and stability](../../../internal/api/handlers_health.go)
for the affected camera. A healthy process at `/api/health` says little about
one recorder.

## Match the signal to the symptom

1. **No data.** Check `Health.Enabled` and [manager wiring](../../../cmd/lalmax-nvr/main.go). Follow [camera registration](../../../internal/camera/manager.go) to [OnCameraAdded](../../../internal/health/manager.go). Compare the recorder key used for polling with the hub used for stats. A recorder without a hub can still report status.
2. **Offline or frozen.** Compare [connection thresholds](../../../internal/health/connection.go), [FPS, bitrate and IDR samples](../../../internal/health/collector.go) and [frame arrival time](../../../internal/health/freeze.go). An unchanged picture with continuing frames can pass the arrival check. For missing recovery events verify that the live callback reaches the recovery handler.
3. **Missing alert.** Check [cooldown and escalation](../../../internal/health/alerts.go) for the same camera, event type and message. Compare health history with the [unified event insert](../../../internal/storage/health.go). Storage and MQTT can fail independently. Follow the [event workflow](../lalmax-nvr-events/SKILL.md) for rules.
4. **No restart.** [Remediation](../../../internal/health/auto_remediate.go) uses recorder status. Error is immediately eligible. Offline and reconnecting must persist for `OfflineRestartSeconds`. Check camera enablement, cooldown, hourly and global limits, then blacklist and rediscovery. Use fake restart callbacks in tests.

## Focused checks

```sh
go test ./internal/health
go test ./internal/api -run 'Test(Health_|HealthCameras_|Stability_)'
go test ./internal/storage -run 'Test(InsertHealthEventMirrorsUnifiedEvent|HealthEvents)'
```
