---
name: lalmax-nvr-events
description: Diagnose event history, live SSE and alarm rules for recording, PTZ presets or outgoing webhooks. 适用于事件中心漏报、联动重复、告警规则不生效、事件录像未触发或提前结束。
---

# Trace an event to its action

Use one camera, source, type, severity and time range. Find the persisted event
ID in [event history](../../../internal/api/handlers_events.go) before testing actions.
Use fake recorders and PTZ adapters and a loopback webhook in tests.

## Separate the failure stages

1. **No row.** Follow AI, MQTT or recorder reconnect payloads through the [archiver](../../../internal/event/archive.go). Check subscription startup, bus drops and required fields. AI suppresses the same camera and sorted label set for 30 seconds after insertion, even if counts change. [External AI alarms](../lalmax-nvr-ai/SKILL.md) write directly to storage.
2. **Row exists.** Trace `NotifyEvent` to [SetEventNotifier](../../../internal/api/handler.go). It publishes to the live hub and starts rule dispatch asynchronously. For a missing live update, compare `/api/events/stream` with a fresh list and the [client subscription](../../../web/src/lib/api/events.ts). Acknowledging the row does not replay it.
3. **No action or duplicate actions.** Compare every enabled [rule](../../../internal/storage/db_alarm_rule.go) with the persisted fields. [Dispatch](../../../internal/linkage/engine.go) runs every match. Blank filters match any value. For PTZ check the camera and preset token. For webhooks verify receipt and response status at the receiver because the sender closes the response without checking its status.
4. **No recording.** [HandleActivity](../../../internal/camera/p0.go) branches on recording mode. Adaptive mode uses a hold. Event mode [renews the window](../../../internal/recorder/event_manager.go) up to the original maximum duration. Check [scheduler wiring](../../../cmd/lalmax-nvr/recording_wiring.go) before following the [writer and index](../lalmax-nvr-recording/SKILL.md).

## Focused checks

```sh
go test -race ./internal/event ./internal/linkage
go test ./internal/api -run 'TestEvents_'
go test ./internal/recorder -run 'Test(EventManager|EventRenewal|Scheduler_EventWindow|Issue259EventRebind)'
npm --prefix web test -- Events.test.ts events-subscribe.test.ts
```
