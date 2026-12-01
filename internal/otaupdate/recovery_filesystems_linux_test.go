package otaupdate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadRecoveryMountNamespace(t *testing.T) {
	mounts, err := readNamespaceMounts(strings.NewReader(`19 18 8:1 / / rw shared:1 - ext4 /dev/vda rw
33 19 0:24 /subvolume\040one /srv/camera\040data rw shared:3 - btrfs /dev/vdb rw,subvol=/subvolume\040one
34 33 8:2 /bind\134target /srv/camera\040data/config rw - xfs /dev/vdc rw
`))
	require.NoError(t, err)
	require.Equal(t, namespaceMount{device: "8:1", root: "/", point: "/", filesystem: "ext4"}, mounts["19"])
	require.Equal(t, namespaceMount{device: "0:24", root: "/subvolume one", point: "/srv/camera data", filesystem: "btrfs"}, mounts["33"])
	require.Equal(t, namespaceMount{device: "8:2", root: `/bind\target`, point: "/srv/camera data/config", filesystem: "xfs"}, mounts["34"])
}

func TestIdentifyActualRecoveryFilesystem(t *testing.T) {
	info, err := os.Open("/proc/self/mountinfo")
	require.NoError(t, err)
	defer info.Close()
	mounts, err := readNamespaceMounts(info)
	require.NoError(t, err)
	path := t.TempDir()
	parent, err := identifyRecoveryFilesystem(path, mounts)
	if err != nil && strings.Contains(err.Error(), "no stable filesystem identity") {
		t.Skip(err)
	}
	require.NoError(t, err)
	require.NotEmpty(t, parent.Identity)
	require.True(t, pathContains(parent.MountPoint, path))
	missing, err := identifyRecoveryFilesystem(filepath.Join(path, "not-created", "trial"), mounts)
	require.NoError(t, err)
	require.Equal(t, parent, missing)
}
