package otaupdate

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

func (u *Updater) verifyRecoveryStorage(ctx context.Context, tx *transaction) ([]string, map[string]recoveryFilesystem, error) {
	var previousMounts []string
	var previousFilesystems map[string]recoveryFilesystem
	if tx != nil {
		previousMounts, previousFilesystems = tx.RecoveryMounts, tx.RecoveryFilesystems
	}
	mounts, err := u.service.RecoveryMounts(ctx, previousMounts)
	if err != nil {
		return nil, nil, err
	}
	filesystems, err := u.service.RecoveryFilesystems()
	if err != nil {
		return nil, nil, err
	}
	if previousFilesystems != nil {
		for _, path := range slices.Sorted(maps.Keys(previousFilesystems)) {
			if filesystems[path] != previousFilesystems[path] {
				return nil, nil, fmt.Errorf("the OTA recovery filesystem for %q changed since preflight", path)
			}
		}
		if len(previousFilesystems) != len(filesystems) {
			return nil, nil, fmt.Errorf("the configured OTA recovery paths changed since preflight")
		}
	}
	return mounts, filesystems, nil
}
