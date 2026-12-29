---
name: lalmax-nvr-ai
description: Trace browser ONNX inference, detection webhooks, AI history, multimodal analysis and external alarms. 适用于浏览器检测无框、有框无记录、AI 配置重载、图片分析缺失或外部告警重复。
---

# Trace one detection or alarm

Record the backend from `/api/ai/status`, camera ID, timestamp and label set.
Keep images, model credentials and authorization headers out of reports.

## Find the first missing result

- **No overlay.** Check [WasmPlayer](../../../web/src/components/WasmPlayer.svelte) for browser mode, model URL, decoded frames, frame skipping and confidence. Follow the [worker client](../../../web/src/lib/ai-detection/inference-client.ts) into [ONNX initialization](../../../web/src/lib/ai-detection/runtime.ts). Check model delivery and WebGPU/WASM selection before changing thresholds.
- **Boxes but no submission.** The player sends nonempty results at most once per 30 seconds per player. Inspect the actual POST to `/api/ai/webhook`, including auth, camera ID and normalized x/y/width/height. The overlay is updated before the request completes.
- **Webhook accepted.** Compare [detection history and SSE](../../../internal/api/ai_handler.go) at `/api/ai/detections` and `/api/ai/events`. Check [manager replacement](../../../internal/api/handler.go) after settings changes. For a missing timeline row or action, follow the [event workflow](../lalmax-nvr-events/SKILL.md) through a separate archive filter.
- **Missing analysis.** [Automatic analysis](../../../internal/ai/manager.go) needs a base64 data URL in `image_url`. The player above submits boxes without an image. Check provider configuration, cooldown and available slots before testing with a synthetic image.
- **External alarm.** [POST /api/ai/alarms](../../../internal/api/handlers_ai_alarms.go) has its own bearer token (`NVR_AI_ALARM_TOKEN`), camera lookup and JPEG validation. [Storage](../../../internal/storage/events_ai_alarm.go) deduplicates by external `event_id` across cameras. Replaying the same ID must return the original row without another notification.

## Focused checks

```sh
go test ./internal/ai/...
go test ./internal/api -run 'Test(GetAIStatus|ServeAIModel|UpdateAISettings|AIEvents|AIEventPublisher|AIAlarm)'
go test ./internal/storage -run 'Test(AIAlarmInsert|CopyAIAlarm)'
npm --prefix web test -- AIDetection.test.ts ai-zones.test.ts ai-detection/inference.test.ts ai-detection/runtime.test.ts
```
