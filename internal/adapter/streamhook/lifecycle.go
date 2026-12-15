package streamhook

import (
	"context"
	"log/slog"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/recording"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
)

var lifecycleLogger = slog.Default().With("component", "stream-events")

type EventSource interface {
	SubscribeEvents(context.Context, media.EventFilter) (<-chan media.Event, error)
}

// MonitorLifecycle converts a reconnectable media subscription into ordered
// observations. Restoring the subscription prompts a fresh snapshot because
// events may have been lost during the gap.
func MonitorLifecycle(ctx context.Context, src EventSource, restored func(), handle func(context.Context, media.Event)) {
	delay := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		events, err := src.SubscribeEvents(ctx, media.EventFilter{
			Types: []media.EventType{
				media.EventPublisherStarted, media.EventPublisherStopped,
				media.EventRelayPullStarted, media.EventRelayPullStopped,
				media.EventStreamActive, media.EventStreamStopped,
			},
		})
		if err != nil || events == nil {
			lifecycleLogger.Warn("failed to subscribe to stream events; retrying", "error", err, "delay", delay)
		} else {
			lifecycleLogger.Info("stream event monitoring started")
			if restored != nil {
				restored()
			}
			delay = time.Second
		monitor:
			for {
				select {
				case <-ctx.Done():
					lifecycleLogger.Info("stream event monitoring stopped")
					return
				case ev, ok := <-events:
					if !ok {
						lifecycleLogger.Warn("stream event channel closed; retrying")
						break monitor
					}
					handle(ctx, ev)
				}
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
	}
}

func PublisherState(event media.Event) recording.StreamState {
	if event.StreamID == "" || media.IsSubStreamID(event.StreamID) {
		return recording.StreamUnknown
	}
	switch event.Type {
	case media.EventPublisherStarted, media.EventRelayPullStarted, media.EventStreamActive:
		return recording.StreamLive
	case media.EventPublisherStopped, media.EventRelayPullStopped, media.EventStreamStopped:
		return recording.StreamDown
	default:
		return recording.StreamUnknown
	}
}
