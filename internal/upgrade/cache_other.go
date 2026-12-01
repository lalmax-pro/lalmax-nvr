//go:build !linux && !darwin

package upgrade

import "os"

// LockCache returns ErrNoStage on platforms without OTA cache locking.
func LockCache(string) (*os.File, error) {
	return nil, ErrNoStage
}

func ownsCache(os.FileInfo) bool { return false }

func measureCacheSpace(*os.File, string) (cacheDiskSpace, error) { return cacheDiskSpace{}, ErrNoStage }
