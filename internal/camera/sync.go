package camera

import (
	"context"
	"log/slog"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// SyncCamerasFromStorage makes the database the source of truth for cameras.
// Legacy cameras listed in YAML are migrated into the DB once, then stripped from the config file.
func SyncCamerasFromStorage(ctx context.Context, cfg *config.Config, db storage.CameraSyncRepository, configPath string) error {
	if cfg == nil || db == nil {
		return nil
	}

	legacy := append([]config.CameraConfig(nil), cfg.Cameras...)
	if len(legacy) > 0 {
		for i := range legacy {
			legacy[i].StreamID = config.IngestStreamID(legacy[i])
			legacy[i].RTSPTransport = config.NormalizeRTSPTransport(legacy[i].RTSPTransport)
		}
		if err := db.ImportLegacyCameras(ctx, legacy); err != nil {
			return err
		}
		slog.Info("migrated cameras from YAML config to database", "count", len(legacy))
	}

	loaded, err := db.ListCameraConfigs(ctx)
	if err != nil {
		return err
	}
	cfg.Cameras = loaded

	if len(legacy) > 0 && configPath != "" {
		if err := config.Save(configPath, cfg); err != nil {
			return err
		}
		slog.Info("removed cameras from YAML config file", "path", configPath)
	}
	return nil
}
