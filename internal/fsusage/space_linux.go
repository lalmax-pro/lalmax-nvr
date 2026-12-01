package fsusage

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const btrfsFSInfoSize = 1024

// BTRFS_IOC_FS_INFO is _IOR(0x94, 31, struct btrfs_ioctl_fs_info_args).
// FS_IOC_GETFLAGS supplies this architecture's _IOR direction bits.
const btrfsFSInfoRequest = unix.FS_IOC_GETFLAGS&0xc0000000 | btrfsFSInfoSize<<16 | 0x94<<8 | 31

type btrfsFSInfo struct {
	maxDevice, numDevices uint64
	fsid                  [16]byte
	remaining             [btrfsFSInfoSize - 32]byte
}

func needsFilesystemDescriptor(fs *syscall.Statfs_t) bool {
	return uint32(fs.Type) == unix.BTRFS_SUPER_MAGIC
}

func measureMountedFilesystem(file *os.File, fs *syscall.Statfs_t, device uint64) (Space, error) {
	if !needsFilesystemDescriptor(fs) {
		return filesystemSpace(fs, PoolID{Device: device})
	}
	// Btrfs reports a different st_dev for each subvolume. FS_INFO returns
	// the mounted filesystem's whole-pool FSID from an ordinary directory FD.
	var info btrfsFSInfo
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, file.Fd(), btrfsFSInfoRequest, uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(file)
	if errno != 0 {
		return Space{}, fmt.Errorf("read Btrfs filesystem identity: %w", errno)
	}
	if info.fsid == ([16]byte{}) {
		return Space{}, errors.New("Btrfs filesystem identity is empty")
	}
	space, err := filesystemSpace(fs, PoolID{BtrfsFSID: info.fsid})
	if err == nil && !space.ReadOnly {
		space.ReadOnly = btrfsSubvolumeReadOnly(file)
	}
	return space, err
}

func btrfsSubvolumeReadOnly(file *os.File) bool {
	// statfs describes the mount. A write-access check also asks Btrfs
	// about the directory's subvolume without changing it.
	fd := int(file.Fd())
	err := unix.Faccessat2(fd, "", unix.W_OK, unix.AT_EMPTY_PATH|unix.AT_EACCESS)
	if err == unix.ENOSYS || err == unix.EPERM {
		// Use the older kernel call so Btrfs still checks the inode. It
		// uses real IDs, so do not treat access denials as read-only.
		err = unix.Faccessat(fd, ".", unix.W_OK, 0)
	}
	runtime.KeepAlive(file)
	return err == unix.EROFS
}
