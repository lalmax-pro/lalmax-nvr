package otaupdate

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type namespaceMount struct {
	device, root, point, filesystem string
}

// RecoveryFilesystems identifies the storage visible from the updater's own
// mount namespace. A kernel mount ID is only used to resolve that current
// view. It is never persisted or compared across processes or boots.
func (s *LinuxService) RecoveryFilesystems() (map[string]recoveryFilesystem, error) {
	info, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer info.Close()
	mounts, err := readNamespaceMounts(info)
	if err != nil {
		return nil, err
	}
	filesystems := make(map[string]recoveryFilesystem)
	for _, path := range s.recoveryPaths() {
		if path == "" {
			continue
		}
		identity, err := identifyRecoveryFilesystem(path, mounts)
		if err != nil {
			return nil, fmt.Errorf("identify the OTA recovery filesystem for %q: %w", path, err)
		}
		filesystems[path] = identity
	}
	return filesystems, nil
}

func readNamespaceMounts(reader io.Reader) (map[string]namespaceMount, error) {
	mounts := make(map[string]namespaceMount)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for scanner.Scan() {
		left, right, ok := strings.Cut(scanner.Text(), " - ")
		before, after := strings.Fields(left), strings.Fields(right)
		if !ok || len(before) < 6 || len(after) < 3 {
			return nil, errors.New("invalid Linux mountinfo record")
		}
		mounts[before[0]] = namespaceMount{
			device: before[2], root: unescape.Replace(before[3]), point: unescape.Replace(before[4]), filesystem: after[0],
		}
	}
	return mounts, scanner.Err()
}

func identifyRecoveryFilesystem(path string, mounts map[string]namespaceMount) (recoveryFilesystem, error) {
	fd, err := openMountedPath(path)
	if err != nil {
		return recoveryFilesystem{}, err
	}
	defer unix.Close(fd)
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return recoveryFilesystem{}, err
	}
	for _, line := range strings.Split(string(info), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			mount, ok := mounts[strings.TrimSpace(id)]
			if !ok {
				break
			}
			identity, err := stableMountIdentity(fd, mount)
			return recoveryFilesystem{Type: mount.filesystem, Identity: identity, MountRoot: mount.root, MountPoint: mount.point}, err
		}
	}
	return recoveryFilesystem{}, errors.New("the active mount is missing from the updater's mount namespace view")
}

func openMountedPath(path string) (int, error) {
	for {
		fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if !errors.Is(err, unix.ENOENT) || path == "/" {
			return fd, err
		}
		// Optional files, like the trial marker, can disappear between the
		// first check and recovery. Their containing mount must stay the same.
		path = filepath.Dir(path)
	}
}

func stableMountIdentity(fd int, mount namespaceMount) (string, error) {
	switch mount.filesystem {
	case "ext4", "btrfs", "tmpfs":
		var statfs unix.Statfs_t
		if err := unix.Fstatfs(fd, &statfs); err != nil {
			return "", err
		}
		id := fmt.Sprintf("%08x%08x", uint32(statfs.Fsid.Val[0]), uint32(statfs.Fsid.Val[1]))
		if mount.filesystem == "tmpfs" {
			boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
			if err != nil {
				return "", err
			}
			return "boot:" + strings.TrimSpace(string(boot)) + ":" + mount.device + ":" + id, nil
		}
		// These kernels derive f_fsid from the filesystem UUID. Btrfs
		// also includes the subvolume object ID on supported kernels.
		return "fsid:" + id, nil
	default:
		return filesystemUUID(mount)
	}
}

func filesystemUUID(mount namespaceMount) (string, error) {
	const byUUID = "/dev/disk/by-uuid"
	entries, err := os.ReadDir(byUUID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, entry := range entries {
		var stat unix.Stat_t
		if unix.Stat(filepath.Join(byUUID, entry.Name()), &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFBLK &&
			fmt.Sprintf("%d:%d", unix.Major(uint64(stat.Rdev)), unix.Minor(uint64(stat.Rdev))) == mount.device {
			return "uuid:" + entry.Name(), nil
		}
	}
	return "", fmt.Errorf("no stable filesystem identity is available for mount type %q", mount.filesystem)
}
