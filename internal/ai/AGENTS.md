# lalmax-nvr — AI detection

## Detection lifecycle

- [Receiver.HandleHTTP](webhook/receiver.go) launches callbacks asynchronously. HTTP 200 confirms acceptance only. In tests, wait for a callback or store observation with a deadline.
- When changing a detection field, follow the receiver payload through [persistDetection](manager.go), [Store](types.go) and [SQL storage](../storage/db_ai.go). Check the separate projections in [AI SSE](../api/ai_handler.go) and the [event publisher](../../cmd/lalmax-nvr/app_http.go). A failed history insert still allows callback dispatch.
- Keep callback invocation outside the manager lock. During settings reload, [SetAIManager](../api/handler.go) removes the old publisher, attaches the store and binds the new publisher once. Cover repeat installation and stale manager callbacks in the [reload test](../api/ai_detection_rebind_test.go).

## Automatic analysis

The manager checks nonempty detections and image input before calling
`triggerMultimodalAnalysis`. The per-camera cooldown advances before slot
acquisition and image decoding. A skipped or invalid request can therefore
delay the next valid frame. Preserve slot release on decode failure and
worker exit. Use synthetic data URLs and fake providers in [tests](manager_test.go).

See the [AI workflow](../../.agents/skills/lalmax-nvr-ai/SKILL.md) for browser
inference and the independent external alarm endpoint.
