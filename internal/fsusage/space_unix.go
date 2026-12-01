//go:build linux || darwin

package fsusage

import (
	"errors"
	"os"
	"syscall"
)

// MeasurePath measures a filesystem at an existing directory.
func MeasurePath(path string) (Space, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return Space{}, err
	}
	if needsFilesystemDescriptor(&fs) {
		file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err != nil {
			return Space{}, err
		}
		defer file.Close()
		return MeasureFile(file)
	}
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		return Space{}, err
	}
	return filesystemSpace(&fs, PoolID{Device: uint64(stat.Dev)})
}

// MeasureFile measures the filesystem of an open directory.
func MeasureFile(file *os.File) (Space, error) {
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(int(file.Fd()), &fs); err != nil {
		return Space{}, err
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &stat); err != nil {
		return Space{}, err
	}
	return measureMountedFilesystem(file, &fs, uint64(stat.Dev))
}

func filesystemSpace(fs *syscall.Statfs_t, pool PoolID) (Space, error) {
	if fs.Bsize <= 0 {
		return Space{}, errors.New("invalid filesystem block size")
	}
	blockSize := uint64(fs.Bsize)
	return Space{
		Pool: pool, Total: uint64(fs.Blocks) * blockSize, Available: uint64(fs.Bavail) * blockSize,
		BlockSize: blockSize, ReadOnly: fs.Flags&1 != 0, // ST_RDONLY and MNT_RDONLY use the same bit.
	}, nil
}
