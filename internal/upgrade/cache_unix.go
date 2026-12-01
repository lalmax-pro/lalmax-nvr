//go:build linux || darwin

package upgrade

import (
	"errors"
	"os"
	"syscall"

	"github.com/lalmax-pro/lalmax-nvr/internal/fsusage"
)

// LockCache takes the exclusive staging and installation lock on the cache
// directory. It returns ErrBusy on contention. Close the file to release it.
func LockCache(path string) (*os.File, error) {
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errors.New("could not open the update cache directory")
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, errors.New("could not lock the update cache directory")
	}
	return dir, nil
}

func ownsCache(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func measureCacheSpace(dir *os.File, dataDir string) (cacheDiskSpace, error) {
	cache, err := fsusage.MeasureFile(dir)
	if err != nil {
		return cacheDiskSpace{}, err
	}
	recordings, err := fsusage.MeasurePath(dataDir)
	if err != nil {
		return cacheDiskSpace{}, err
	}
	return cacheDiskSpace{cache: cache, recordings: recordings}, nil
}
