package main

import (
	"os"
	"runtime"
	"runtime/debug"

	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

var commitHash string // release builds set this to the full commit SHA

func buildCommit() string {
	if commitHash != "" {
		return commitHash
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}

func deploymentMode() string {
	// These cover Docker/Podman and the project's container entrypoint.
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "container"
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return "container"
	}
	if os.Getenv("container") != "" || os.Getenv("NVR_DATA_DIR") != "" {
		return "container"
	}
	if runtime.GOOS == "linux" && os.Getenv("INVOCATION_ID") != "" {
		return "systemd"
	}
	return "binary"
}

func (a *App) upgradeManager() *upgrade.Manager {
	db := a.cfg.Storage.DatabaseDriver
	switch {
	case (db == "" || db == "sqlite") && a.cfg.Storage.DatabaseDSN != "":
		db = "custom-sqlite"
	case db == "":
		db = "sqlite"
	}
	media := a.cfg.Media.Mode
	if media == "" {
		media = "embedded"
	}
	manager := upgrade.NewManager(upgrade.Runtime{
		Version: appVersion, Commit: buildCommit(), OS: runtime.GOOS,
		Arch: runtime.GOARCH, Deployment: deploymentMode(), Database: db, Media: media,
	}, os.Getenv("NVR_UPDATE_CACHE_DIR"), a.cfg.Storage.RootDir, a.db.UpdateSchemaVersion, a.cfg.Cleanup.DiskThresholdPercent)
	if a.ota != nil {
		manager.SetInstaller(os.Getenv("NVR_UPDATE_SOCKET"))
	}
	return manager
}
