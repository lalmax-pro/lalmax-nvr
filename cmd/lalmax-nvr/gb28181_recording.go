package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/recording"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

func (a *App) gbRecordingTarget(id string) (gbplay.Target, bool) {
	cam := a.camMgr.CameraByStream(id)
	if cam == nil || cam.Protocol != string(model.ProtoGB28181) || !cam.Enabled || cam.ActivationState == config.ActivationPending || a.camMgr.RecordingPaused(cam.ID) {
		return gbplay.Target{}, false
	}
	// Resolve demand and destination from the same binding snapshot.
	want, _ := a.recPlanner.ShouldRecord(id)
	if !recording.Wanted(want, a.deviceEventActive(id, cam.ID)) {
		return gbplay.Target{}, false
	}
	dev, ch, ok := gbplay.ParseChannelID(cam.ID)
	return gbplay.Target{DeviceID: dev, ChannelID: ch, StreamID: id}, ok
}

// The writer scheduler sees only existing publishers. Independently watch
// planned GB sources, including devices that regain a route via Keepalive
// without REGISTER. Never stop a shared live session when demand disappears.
func (a *App) runGBRecording(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	finished := make(chan string, 4)
	pending := map[string]bool{}
	next := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-finished:
			delete(pending, id)
			next[id] = time.Now().Add(5 * time.Second)
		case now := <-tick.C:
			for id, until := range next {
				if !now.Before(until) {
					delete(next, id)
				}
			}
			for id := range a.recPlanner.Desired() {
				if len(pending) >= cap(finished) || ctx.Err() != nil {
					break
				}
				if pending[id] || now.Before(next[id]) {
					continue
				}
				target, ok := a.gbRecordingTarget(id)
				if !ok {
					continue
				}
				a.gb28181Mu.RLock()
				svc := a.gbLiveService()
				online := svc.Available() && svc.CheckOnline(target) == nil
				a.gb28181Mu.RUnlock()
				if !online {
					continue
				}
				pending[id] = true
				wg.Add(1)
				go func(t gbplay.Target) {
					defer wg.Done()
					defer func() { finished <- t.StreamID }()
					a.gb28181Mu.RLock()
					defer a.gb28181Mu.RUnlock()
					err := a.gbLiveService().EnsureRecording(ctx, t, func() bool {
						current, ok := a.gbRecordingTarget(t.StreamID)
						return ok && current == t
					})
					if err != nil && ctx.Err() == nil {
						slog.Warn("GB28181 recording source retry pending", "stream_id", t.StreamID, "error", err)
					}
				}(target)
			}
		}
	}
}
