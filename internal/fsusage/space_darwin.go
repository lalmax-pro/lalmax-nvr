package fsusage

import (
	"os"
	"syscall"
)

func needsFilesystemDescriptor(*syscall.Statfs_t) bool {
	return false
}

func measureMountedFilesystem(_ *os.File, fs *syscall.Statfs_t, device uint64) (Space, error) {
	return filesystemSpace(fs, PoolID{Device: device})
}
