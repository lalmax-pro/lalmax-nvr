---
name: lalmax-nvr-mqtt
description: Trace MQTT camera triggers, event or adaptive recording and outbound health alerts in lalmax-nvr. 适用于 MQTT 消息收不到、触发录像不启停、重连后无消息、健康告警未推送。
---

# Follow one MQTT message

Identify the direction, configured topic prefix, camera ID and time. Reproduce
with the [loopback broker fixture](../../../internal/mqtt/s2_mqtt_coverage_test.go).
Keep broker credentials and production topics out of test logs.

## Choose the direction

- **No inbound messages.** Check `MQTT.Enabled`, the broker address and [startup](../../../cmd/lalmax-nvr/app_lifecycle.go). The [client](../../../internal/mqtt/client.go) subscribes to `<prefix>/trigger/+` on each connection. Confirm subscription acceptance separately from the connection.
- **Message ignored.** On `<prefix>/trigger/<camera_id>`, use a JSON object such as `{"action":"start"}`. After trimming and lowercasing, `record`, `start` and `trigger` signal activity. `end`, `stop` and `off` end an event window. A plain text payload or unknown action is ignored.
- **Event visible but recording unchanged.** [Application wiring](../../../cmd/lalmax-nvr/main.go) publishes a bus event and independently handles the action. [Camera activity](../../../internal/camera/p0.go) selects event or adaptive mode. End actions call [EventManager.End](../../../internal/recorder/event_manager.go). Check the adaptive hold separately. For repeated triggers also inspect [rules on archived events](../lalmax-nvr-events/SKILL.md).
- **No outbound alert.** [Health alerts](../../../internal/health/alerts.go) require health monitoring, MQTT alert enablement and a connected injected client. Check cooldown and the final topic `<prefix>/health/<camera_id>`. These messages are non-retained. Test with a subscriber already listening.

## Focused checks

```sh
go test ./internal/mqtt
go test ./internal/event -run 'Test(ArchiverHandlesAIDetectionAndMQTTTrigger|S2ArchiverMQTTAndRecorderErrors)'
go test ./internal/recorder -run 'Test(EventManager|EventRenewal|CovEventManager)'
go test ./internal/health -run 'TestAlert(Dispatch|MQTTDisabled|NilMQTT)'
```
