package fsusage

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestBtrfsFSInfoLayout(t *testing.T) {
	var info btrfsFSInfo
	if size, offset := unsafe.Sizeof(info), unsafe.Offsetof(info.fsid); size != 1024 || offset != 16 {
		t.Fatalf("Btrfs FS_INFO buffer size %d, FSID offset %d", size, offset)
	}
	switch runtime.GOARCH {
	case "amd64", "arm64":
		if got := btrfsFSInfoRequest; got != 0x8400941f {
			t.Fatalf("Btrfs FS_INFO request %#x", got)
		}
	}
}

func TestBtrfsSiblingCapacityPool(t *testing.T) {
	first := os.Getenv("LALMAX_TEST_BTRFS_PARENT")
	second := os.Getenv("LALMAX_TEST_BTRFS_SIBLING")
	if first == "" || second == "" {
		t.Skip("set LALMAX_TEST_BTRFS_PARENT and LALMAX_TEST_BTRFS_SIBLING to existing directories in distinct subvolumes of one filesystem")
	}
	var firstStat, secondStat syscall.Stat_t
	if err := syscall.Stat(first, &firstStat); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(second, &secondStat); err != nil {
		t.Fatal(err)
	}
	if firstStat.Dev == secondStat.Dev {
		t.Fatal("test paths must have distinct st_dev values")
	}

	dir, err := os.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	firstSpace, err := MeasureFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	secondSpace, err := MeasurePath(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstSpace.Pool.BtrfsFSID == ([16]byte{}) || firstSpace.Pool != secondSpace.Pool {
		t.Fatalf("Btrfs subvolume capacity pools differ: %+v, %+v", firstSpace.Pool, secondSpace.Pool)
	}
	if firstSpace.ReadOnly || secondSpace.ReadOnly {
		t.Fatal("both sibling subvolumes must be writable")
	}
	if firstSpace.Total == 0 || firstSpace.Total != secondSpace.Total {
		t.Fatalf("Btrfs subvolume capacities differ: %d, %d", firstSpace.Total, secondSpace.Total)
	}
}

func TestBtrfsReadOnlySubvolume(t *testing.T) {
	path := os.Getenv("LALMAX_TEST_BTRFS_READ_ONLY")
	if path == "" {
		t.Skip("set LALMAX_TEST_BTRFS_READ_ONLY to a directory in a read-only Btrfs subvolume under a writable mount")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		t.Fatal(err)
	}
	if !needsFilesystemDescriptor(&fs) || fs.Flags&1 != 0 {
		t.Fatal("test directory must use Btrfs without the mount's read-only flag")
	}
	space, err := MeasurePath(path)
	if err != nil {
		t.Fatal(err)
	}
	if !space.ReadOnly {
		t.Fatal("read-only Btrfs subvolume reported writable")
	}
}
