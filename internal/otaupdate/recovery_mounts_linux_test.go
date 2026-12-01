package otaupdate

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecoveryMountDependencies(t *testing.T) {
	const recordings = `srv-camera\x20data.mount`
	const media = `srv-camera\x20data-config.mount`
	const keys = "key-volume.mount"
	const rootMount = "-.mount loaded active mounted Root Mount\n"
	const mountUnits = recordings + " generated enabled\n" + media + " generated enabled\n" + keys + " static enabled\n"
	const loaded = rootMount + recordings + " loaded active mounted recordings\n" +
		media + " loaded active mounted media\n" + keys + " loaded active mounted keys\n"
	const dependencies = recordings + " " + media + " " + keys

	for _, tc := range []struct {
		name, files, loaded, requires, after string
		previous, want                       []string
		failure                              string
	}{
		{name: "root filesystem", loaded: rootMount, want: []string{}},
		{name: "loaded custom dependencies", files: mountUnits, loaded: loaded, requires: dependencies, after: dependencies,
			want: []string{keys, media, recordings}},
		{name: "parent omits the nested mount", files: mountUnits, loaded: loaded, requires: recordings + " " + keys, after: dependencies,
			failure: "must require and start after " + media},
		{name: "nofail volume is configured but not mounted", files: mountUnits, loaded: strings.ReplaceAll(loaded, "active mounted media", "inactive dead media"),
			requires: dependencies, after: dependencies, failure: media + " is not mounted"},
		{name: "known volume removed between boots", loaded: rootMount, previous: []string{recordings},
			failure: "must require and start after " + recordings},
		{name: "mount added since root-only preflight", files: mountUnits, loaded: loaded, requires: dependencies, after: dependencies,
			previous: []string{}, failure: keys + " was added since preflight"},
		{name: "requires without ordering", files: mountUnits, loaded: loaded, requires: dependencies, after: recordings + " " + media,
			failure: "must require and start after " + keys},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := NewLinuxService(LinuxConfig{
				RecoveryUnit: "nvr-recover.service", StateDir: "/var/lib/nvr-updater",
				DataDir: "/srv/camera data", Config: "/srv/camera data/nvr.yaml",
				EncryptionKey: "/key/volume/nvr.key", TrialFile: "/opt/nvr/trial", Executable: "/opt/nvr/nvr",
			})
			service.run = func(_ context.Context, args ...string) ([]byte, error) {
				switch args[0] {
				case "show":
					require.Equal(t, []string{"show", "--property=Requires,After", "--", "nvr-recover.service"}, args)
					return []byte("Requires=" + tc.requires + "\nAfter=" + tc.after + "\n"), nil
				case "list-unit-files":
					return []byte(tc.files), nil
				case "list-units":
					return []byte(tc.loaded), nil
				default:
					t.Fatalf("unexpected systemctl call: %v", args)
					return nil, nil
				}
			}
			got, err := service.RecoveryMounts(t.Context(), tc.previous)
			if tc.failure == "" {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
			} else {
				require.ErrorContains(t, err, tc.failure)
			}
		})
	}
}
