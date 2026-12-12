package main

import (
	"context"

	"github.com/lalmax-pro/lalmax-nvr/internal/adapter/gbplaydeps"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
)

// Capture persistence only: recovery must not acquire the App reload lock
// while server shutdown is waiting for its workers.
func recoveryGuard(repo gbplaydeps.Repository) gb28181.RecoveryGuard {
	s := gbplay.Service{Bindings: gbplaydeps.Bindings(repo)}
	return func(ctx context.Context, in gb28181.PlayInput) (bool, error) {
		return s.RecoveryAllowed(ctx, gbplay.Target{DeviceID: in.DeviceID, ChannelID: in.ChannelID, StreamID: in.InternalID})
	}
}

// gbLiveHTTP borrows the current server the same way as the hook, so
// a configuration reload cannot stop it mid-INVITE through this path.
type gbLiveHTTP struct{ app *App }

func (h gbLiveHTTP) Available() bool {
	h.app.gb28181Mu.RLock()
	defer h.app.gb28181Mu.RUnlock()
	return h.app.gb28181Svr != nil
}

func (h gbLiveHTTP) Manual(ctx context.Context, target gbplay.Target, reuse bool) (gbplay.Result, error) {
	h.app.gb28181Mu.RLock()
	defer h.app.gb28181Mu.RUnlock()
	return h.app.gbLiveService().Manual(ctx, target, reuse)
}

func (h gbLiveHTTP) MediaReady(ctx context.Context, streamID string) (bool, error) {
	return (gbplay.Service{Media: gbplaydeps.Media{Engine: h.app.mediaEngine}}).MediaReady(ctx, streamID)
}

// Callers hold gb28181Mu while borrowing the current SIP server.
func (a *App) gbLiveService() gbplay.Service {
	var s gbplay.Service
	if a.gb28181Svr != nil {
		s.SIP = gbplaydeps.Signaling{Server: a.gb28181Svr}
	}
	if a.db != nil {
		s.Bindings = gbplaydeps.Bindings(a.db)
	}
	if a.camMgr != nil {
		s.Cameras = gbplaydeps.Cameras(a.camMgr)
	}
	s.Media = gbplaydeps.Media{Engine: a.mediaEngine}
	return s
}

func (a *App) resolveGBOnDemand(ctx context.Context, streamID string) (gbplay.Target, error) {
	a.gb28181Mu.RLock()
	defer a.gb28181Mu.RUnlock()
	s := a.gbLiveService()
	if !s.Available() {
		return gbplay.Target{}, nil
	}
	target, err := s.Candidate(ctx, streamID)
	if err != nil {
		return gbplay.Target{}, err
	}
	if target.StreamID == "" || s.CheckOnline(target) != nil {
		return gbplay.Target{}, nil
	}
	return target, nil
}

// The App lock prevents hot-restart from disposing SIP mid-INVITE.
func (a *App) startGBOnDemand(target gbplay.Target) error {
	a.gb28181Mu.RLock()
	defer a.gb28181Mu.RUnlock()
	return a.gbLiveService().OnDemand(context.Background(), target)
}

func (a *App) gbControls() gbplay.Controls {
	return gbplay.Controls{Ready: gbLiveHTTP{app: a}.Available, Borrow: func(fn func(gbplay.ControlPort) error) error {
		a.gb28181Mu.RLock()
		defer a.gb28181Mu.RUnlock()
		if a.gb28181Svr == nil {
			return gbplay.ErrUnavailable
		}
		return fn(gbplaydeps.Signaling{Server: a.gb28181Svr})
	}}
}
