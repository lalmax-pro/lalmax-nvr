//go:build linux || darwin

package otaupdate

import (
	"errors"
	"os"
	"syscall"
)

func statMetadata(info os.FileInfo) (ownership, uint64, uint64, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ownership{}, 0, 0, errors.New("file ownership is unavailable")
	}
	return ownership{UID: int(stat.Uid), GID: int(stat.Gid), Mode: info.Mode().Perm()},
		uint64(stat.Dev), uint64(stat.Nlink), nil
}

func filesystemSpace(path string) (device, total, free uint64, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, 0, err
	}
	_, device, _, err = statMetadata(info)
	if err != nil {
		return 0, 0, 0, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return 0, 0, 0, err
	}
	// ST_RDONLY on Linux and MNT_RDONLY on Darwin share this bit.
	if fs.Flags&1 != 0 {
		return 0, 0, 0, errors.New("filesystem is read-only")
	}
	blockSize := uint64(fs.Bsize)
	return device, uint64(fs.Blocks) * blockSize, uint64(fs.Bavail) * blockSize, nil
}

func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	_, _, links, err := statMetadata(info)
	if err != nil || !info.Mode().IsRegular() || links != 1 {
		f.Close()
		return nil, errors.New("expected a regular file with one link")
	}
	return f, nil
}

func acquireLock(path string, nonblocking bool) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, privateFile)
	if err != nil {
		return nil, err
	}
	if err := validatePrivateStateFile(file); err != nil {
		file.Close()
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("invalid updater lock file")
	}
	_, _, links, err := statMetadata(info)
	if err != nil || links != 1 {
		file.Close()
		return nil, errors.New("invalid updater lock file links")
	}
	mode := syscall.LOCK_EX
	if nonblocking {
		mode |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(file.Fd()), mode); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return file, nil
}
