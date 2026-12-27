# lalmax-nvr — Events

## Delivery and ownership

| Path | Behavior under load | Channel ownership |
| --- | --- | --- |
| [EventBus](bus.go) for typed topics | Attempts to evict the oldest delivery when full. `Dropped()` counts discarded deliveries across subscribers. | The subscriber supplies a buffered channel. Unsubscribe from every topic before closing it. |
| [LiveHub](live.go) for persisted events | Skips a new event for a full subscriber. Readers can refresh history after disconnects. | The hub creates and closes each channel. Defer `Unsubscribe` in the stream handler. |

## Adding an event source

- For a bus topic, pair the constant with a [payload](types.go). The [archiver](archive.go) subscribes by topic and dispatches by concrete payload type. Cover both, including cancellation and unsubscribe. Segment completion has a [separate consumer](../merge/rolling.go).
- Check whether the producer already persists an event. [Health](../storage/health.go) and [external alarms](../storage/events_ai_alarm.go) write directly. A second insert can repeat actions. Notify only after obtaining the stored ID.
- Keep the live feed and [rule dispatch](../linkage/engine.go) attached to the [storage notifier](../api/handler.go). Check the exact source, type and severity. Archived AI detections use info severity while external alarms use warning.

Run `go test -race ./internal/event ./internal/linkage` from the root.
Use the [event workflow](../../.agents/skills/lalmax-nvr-events/SKILL.md)
to follow actions into the recorder and UI.
