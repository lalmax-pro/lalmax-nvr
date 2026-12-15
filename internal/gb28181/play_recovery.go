package gb28181

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
)

const liveRecoveryWindow = 45 * time.Second

type liveRecoveryTarget struct {
	request *PlayInput
	bytes   uint64
	pubID   string
	seen    bool
	viewed  bool
}

type liveViewerEvidence struct {
	request *PlayInput
	until   time.Time
}

func hasLiveViewers(info *media.StreamInfo) bool {
	return info != nil && len(info.Subscribers) > 0
}

// logout may close downstream transports before REGISTER returns. Only a
// recently observed external subscriber counts, not the old Play button.
func (g *GB28181API) rememberLiveViewersAtLogout(dev *Device, stream *Streams) {
	value, ok := dev.liveRequests.Load(stream.ChannelID)
	if !ok || g.mediaEngine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	info, err := g.mediaEngine.GetStream(ctx, stream.InternalID)
	cancel()
	if err == nil && hasLiveViewers(info) {
		dev.liveOfflineViewers.Store(stream.ChannelID, liveViewerEvidence{value.(*PlayInput), time.Now().Add(liveRecoveryWindow)})
	} else {
		dev.liveOfflineViewers.Delete(stream.ChannelID)
	}
}

// REGISTER itself is not evidence that a media dialog died. Only check explicit
// live requests; a normal refresh with advancing media must leave SIP untouched.
func (g *GB28181API) recoverLiveAfterRegister(deviceID string, registeredAt time.Time) {
	dev, ok := g.store.Load(deviceID)
	if !ok || g.mediaEngine == nil {
		return
	}
	var targets []*liveRecoveryTarget
	dev.liveRequests.Range(func(_, value any) bool {
		targets = append(targets, &liveRecoveryTarget{request: value.(*PlayInput)})
		return true
	})
	if len(targets) == 0 {
		return
	}

	dev.playMutex.Lock()
	if !registeredAt.After(dev.liveRecoveryAt) {
		dev.playMutex.Unlock()
		return
	}
	if dev.liveRecoveryCancel != nil {
		dev.liveRecoveryCancel()
	}
	parent, ok := g.reserveLifecycleWorker()
	if !ok {
		dev.playMutex.Unlock()
		return
	}
	ctx, cancel := context.WithDeadline(parent, registeredAt.Add(liveRecoveryWindow))
	dev.liveRecoveryAt = registeredAt
	dev.liveRecoveryCancel = cancel
	dev.playMutex.Unlock()

	go func() {
		defer g.cleanupWorkers.Done()
		defer cancel()
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for len(targets) != 0 {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			pending := targets[:0]
			for _, target := range targets {
				if ctx.Err() != nil {
					return
				}
				if !g.recoverLiveStep(ctx, dev, target, registeredAt) {
					pending = append(pending, target)
				}
			}
			targets = pending
		}
	}()
}

// True means this registration requires no further action for this request.
// Pending cleanup can be polled, but a new INVITE is attempted at most once.
func (g *GB28181API) recoverLiveStep(ctx context.Context, dev *Device, target *liveRecoveryTarget, registeredAt time.Time) bool {
	in := *target.request
	dev.playMutex.Lock()
	defer dev.playMutex.Unlock()
	if current, ok := dev.liveRequests.Load(in.ChannelID); !ok || current != target.request {
		return true // an operator stopped or replaced this request
	}
	currentDevice, found := g.store.Load(in.DeviceID)
	ch, hasChannel := dev.GetChannel(in.ChannelID)
	if ctx.Err() != nil || !found || currentDevice != dev || !hasChannel || !dev.messagingSnapshot().online {
		return true
	}
	check := func(ctx context.Context) (bool, error) {
		if g.recoveryGuard == nil {
			return true, nil
		}
		probe, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		defer cancel()
		allowed, err := g.recoveryGuard(probe, in)
		if err == nil && !allowed {
			dev.liveRequests.CompareAndDelete(in.ChannelID, target.request)
			dev.liveOfflineViewers.Delete(in.ChannelID)
		}
		return allowed, err
	}
	key := playStreamKey(in.DeviceID, in.ChannelID)
	if stream, ok := g.streams.loadStream(key); ok {
		if stream.InternalID != in.InternalID {
			return true
		}
		if !stream.isPlaying() || stream.configPending.Load() {
			return false
		}
		if stream.StartedAt.After(registeredAt) {
			return true // another viewer already created a fresh dialog
		}
		probeCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		info, err := g.mediaEngine.GetStream(probeCtx, stream.InternalID)
		cancel()
		if err != nil {
			return false // failed observation is not proof of missing media
		}
		if liveMediaAdvanced(info, target, registeredAt) {
			return true
		}
		hadVideo := info != nil && !info.LastFrameTime.IsZero()
		if !hadVideo && time.Since(stream.StartedAt) < initialGB28181RTPTimeout {
			return false // the initial-packet grace only applies before the first frame
		}
		if (hadVideo && time.Since(info.LastFrameTime) < 5*time.Second) ||
			(!hadVideo && info != nil && info.Active && info.Publisher != nil) {
			return false // avoid replacing a fresh or unclassifiable publisher
		}
		if !hasLiveViewers(info) {
			return true // a historical Play request must not revive an idle stream
		}
		if ok, err := check(ctx); err != nil || !ok {
			return err == nil
		}
		target.viewed = true
		if err := g.stopPlayWithWait(key, stream, false); err != nil {
			slog.Warn("[GB28181][RECOVER] stale media cleanup pending", "device_id", in.DeviceID, "channel_id", in.ChannelID, "error", err)
		}
		return false
	}
	if !target.viewed {
		if v, found := dev.liveOfflineViewers.LoadAndDelete(in.ChannelID); found {
			watch := v.(liveViewerEvidence)
			target.viewed = watch.request == target.request && time.Now().Before(watch.until)
		}
	}
	if !target.viewed {
		probeCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		info, err := g.mediaEngine.GetStream(probeCtx, in.InternalID)
		cancel()
		if err != nil || !hasLiveViewers(info) {
			return true
		}
	}
	target.viewed = true
	if ok, err := check(ctx); err != nil || !ok {
		return err == nil
	}
	var prepare PreparePlayCamera
	_, err := g.playLocked(ch, &in, true, &prepare, false)
	if err == nil {
		// Recheck after the network round trip. Finalize can roll back only
		// the generation created here, never a newer or reused receiver.
		err = prepare(ctx, func(ctx context.Context) error {
			allowed, err := check(ctx)
			if err != nil {
				return err
			}
			if !allowed {
				return fmt.Errorf("live binding changed during recovery")
			}
			return nil
		})
	}
	if err != nil {
		slog.Warn("[GB28181][RECOVER] re-INVITE failed", "device_id", in.DeviceID, "channel_id", in.ChannelID, "error", err)
	} else {
		slog.Info("[GB28181][RECOVER] re-INVITE established", "device_id", in.DeviceID, "channel_id", in.ChannelID)
	}
	return true
}

func liveMediaAdvanced(info *media.StreamInfo, target *liveRecoveryTarget, registeredAt time.Time) bool {
	if info == nil || !info.Active || info.Publisher == nil {
		return false
	}
	if info.LastFrameTime.After(registeredAt) {
		return true
	}
	pub := info.Publisher
	advanced := target.seen && target.pubID == pub.SessionID && target.bytes < pub.ReadBytesSum
	target.seen, target.pubID, target.bytes = true, pub.SessionID, pub.ReadBytesSum
	return advanced
}
