//go:build linux || darwin

package upgrade

import (
	"errors"
	"os"
	"syscall"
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
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &fs); err != nil {
		return cacheDiskSpace{}, err
	}
	if fs.Bsize <= 0 {
		return cacheDiskSpace{}, errors.New("invalid cache filesystem block size")
	}
	var cache, recordings syscall.Stat_t
	if err := syscall.Fstat(int(dir.Fd()), &cache); err != nil {
		return cacheDiskSpace{}, err
	}
	if err := syscall.Stat(dataDir, &recordings); err != nil {
		return cacheDiskSpace{}, err
	}
	blockSize := uint64(fs.Bsize)
	return cacheDiskSpace{
		total: uint64(fs.Blocks) * blockSize, available: uint64(fs.Bavail) * blockSize, blockSize: blockSize,
		sharesRecordingDevice: cache.Dev == recordings.Dev,
	}, nil
}
