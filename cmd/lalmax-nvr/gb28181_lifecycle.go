package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
)

func gbRuntimeConfig(cfg config.GB28181Config) (*gb28181.Config, error) {
	if cfg.Enabled == nil || !*cfg.Enabled {
		return nil, nil
	}
	toStart := &gb28181.Config{
		Enabled: true, Host: cfg.Host, Port: cfg.Port, ID: cfg.ID, Password: cfg.Password,
		MediaIP: cfg.MediaIP, MediaPort: cfg.MediaPort, StandardVersion: cfg.StandardVersion,
	}
	if err := toStart.Validate(); err != nil {
		return nil, fmt.Errorf("GB28181 config: %w", err)
	}
	toStart.ApplyDefaults()
	return toStart, nil
}

// RestartGB28181 applies a complete configuration snapshot. A bind failure
// leaves the last successful configuration in effect if it can be recovered.
func (a *App) RestartGB28181(ctx context.Context, cfg *config.GB28181Config) error {
	if cfg == nil {
		return errors.New("missing GB28181 configuration")
	}
	a.lifecycleMu.Lock()
	if a.stopping {
		a.lifecycleMu.Unlock()
		return errors.New("application stopping")
	}
	a.gb28181Mu.Lock()
	a.lifecycleMu.Unlock()
	defer a.gb28181Mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	next := cfg.Clone()
	candidate, err := gbRuntimeConfig(next)
	if err != nil {
		return err
	}
	old := a.gbApplied.Clone()
	previouslyRunning := a.gb28181Svr != nil

	if a.gbWHEPHook != nil {
		a.gbWHEPHook.SetEnabled(false)
	}
	if previouslyRunning {
		a.gb28181Svr.Stop()
		a.gb28181Svr = nil
	}

	if candidate != nil {
		a.gb28181Svr, err = gb28181.NewServerWithRecoveryGuard(candidate, a.mediaEngine, a.db, recoveryGuard(a.db))
		if err != nil {
			applyErr := fmt.Errorf("start GB28181 listeners: %w", err)
			if !previouslyRunning {
				return applyErr
			}
			restore, restoreErr := gbRuntimeConfig(old)
			if restoreErr == nil && restore != nil {
				a.gb28181Svr, restoreErr = gb28181.NewServerWithRecoveryGuard(restore, a.mediaEngine, a.db, recoveryGuard(a.db))
			}
			if restoreErr != nil || a.gb28181Svr == nil {
				if restoreErr == nil {
					restoreErr = errors.New("previous configuration unavailable")
				}
				return errors.Join(applyErr, fmt.Errorf("restore GB28181 listeners: %w", restoreErr))
			}
			if a.gbWHEPHook != nil {
				a.gbWHEPHook.SetEnabled(old.WHEPOnDemandEnabled)
			}
			return applyErr
		}
	}

	a.gbApplied = next
	if a.gbWHEPHook != nil {
		a.gbWHEPHook.SetEnabled(candidate != nil && next.WHEPOnDemandEnabled)
	}
	return nil
}
