# lalmax-nvr — MQTT client

## Connection lifecycle

- [Start](client.go) returns immediately for an empty broker address. Configured clients retry the initial connection until success or cancellation. Subsequent reconnects use the library's reconnect handler. Keep topic subscription inside the connection callback.
- The application cancels the context and calls [Stop during shutdown](../../cmd/lalmax-nvr/app_lifecycle.go). Check both the unconnected and connected cases. A successful connect does not establish that the subscription succeeded. The callback currently waits for the token without checking its error.

## Message contracts

Keep inbound action parsing in the client and camera operations in
[application wiring](../../cmd/lalmax-nvr/main.go). Test invalid JSON,
missing camera IDs, action normalization and repeated delivery. The callback
can run again for the same action.

Outbound `Publish` adds the configured prefix once, marshals JSON, waits for
the QoS 1 publish result and reports errors. Pass a relative topic from
[health alerts](../health/alerts.go). Use [the broker fixture](s2_mqtt_coverage_test.go)
and the [MQTT workflow](../../.agents/skills/lalmax-nvr-mqtt/SKILL.md).
