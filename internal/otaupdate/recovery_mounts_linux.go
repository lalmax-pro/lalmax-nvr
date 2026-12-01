package otaupdate

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RecoveryMounts checks the recovery unit's effective mount dependencies.
// Systemd only orders a RequiresMountsFor entry after the mounts needed to
// reach that path. A declaration for a parent does not cover child mounts.
func (s *LinuxService) RecoveryMounts(ctx context.Context, previous []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	recovery, err := s.unitProperties(ctx, s.cfg.RecoveryUnit, "Requires,After")
	if err != nil {
		return nil, err
	}
	configured, err := s.run(ctx, "list-unit-files", "--type=mount", "--full", "--no-legend")
	if err != nil {
		return nil, err
	}
	loaded, err := s.run(ctx, "list-units", "--type=mount", "--all", "--plain", "--full", "--no-legend")
	if err != nil {
		return nil, err
	}

	mounts := make(map[string]bool)
	for _, line := range strings.Split(string(configured), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 0 && strings.HasSuffix(fields[0], ".mount") {
			mounts[fields[0]] = false
		}
	}
	for _, line := range strings.Split(string(loaded), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && strings.HasSuffix(fields[0], ".mount") {
			mounts[fields[0]] = fields[1] == "loaded" && fields[2] == "active" && fields[3] == "mounted"
		}
	}

	required := append([]string{}, previous...)
	paths := s.recoveryPaths()
	for unit := range mounts {
		path, err := strconv.Unquote(`"/` + strings.ReplaceAll(strings.TrimSuffix(unit, ".mount"), "-", "/") + `"`)
		if err != nil {
			return nil, fmt.Errorf("decode systemd mount unit %q: %w", unit, err)
		}
		path = filepath.Clean(path)
		if path == "/" {
			continue
		}
		if slices.ContainsFunc(paths, func(destination string) bool { return pathContains(path, destination) }) {
			required = append(required, unit)
		}
	}
	slices.Sort(required)
	required = slices.Compact(required)
	requires, after := strings.Fields(recovery["Requires"]), strings.Fields(recovery["After"])
	for _, unit := range required {
		if !slices.Contains(requires, unit) || !slices.Contains(after, unit) {
			return nil, fmt.Errorf("the OTA recovery unit must require and start after %s", unit)
		}
		if !mounts[unit] {
			return nil, fmt.Errorf("the OTA recovery filesystem %s is not mounted", unit)
		}
		if previous != nil && !slices.Contains(previous, unit) {
			return nil, fmt.Errorf("the OTA recovery filesystem %s was added since preflight", unit)
		}
	}
	return required, nil
}

func (s *LinuxService) recoveryPaths() []string {
	cfg := s.cfg
	media := cfg.MediaConfig
	if media == "" {
		media = filepath.Join(cfg.DataDir, "config", "lalmax.conf.json")
	}
	effective := filepath.Join(cfg.DataDir, "lalmax-nvr.yaml")
	database := filepath.Join(cfg.DataDir, databaseName)
	return []string{
		cfg.StateDir, filepath.Join(cfg.StateDir, "jobs"), filepath.Join(cfg.StateDir, "state.json"),
		cfg.DataDir, database, database + "-wal", database + "-shm", database + "-journal",
		cfg.Executable, cfg.TrialFile, cfg.Config, cfg.Config + ".target", cfg.Config + ".encryption-key", effective,
		effective + ".encryption-key", media, cfg.EncryptionKey,
	}
}
