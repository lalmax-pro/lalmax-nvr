package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"github.com/stretchr/testify/require"
)

func TestVerifyReleaseArchive(t *testing.T) {
	const name = "lalmax-nvr-linux-amd64"
	const releaseDir = name + "-release"
	const executable = releaseDir + "/" + name
	const updater = releaseDir + "/ota/lalmax-nvr-updater"
	revision, err := exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Skip("a Git checkout is needed to build the release-archive fixture")
	}
	commit := strings.TrimSpace(string(revision))
	trusted := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	other := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	updaterPath := filepath.Join(t.TempDir(), "lalmax-nvr-updater")
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=true", "-ldflags=-s -w -X "+releasePublicKeySymbol+"="+trusted,
		"-o", updaterPath, "../lalmax-nvr-updater")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "GOAMD64=v1", "CGO_ENABLED=0")
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)
	updaterBody, err := os.ReadFile(updaterPath)
	require.NoError(t, err)
	program := make([]byte, 65)
	copy(program, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(program[16:], 2)
	binary.LittleEndian.PutUint16(program[18:], 62)
	size, digest, err := upgrade.BinaryDigest(bytes.NewReader(program), "amd64")
	require.NoError(t, err)
	artifact := upgrade.Artifact{OS: "linux", Arch: "amd64", Size: size, SHA256: digest}

	type member struct {
		name string
		kind byte
		body []byte
	}
	good := member{executable, tar.TypeReg, program}
	readme := member{releaseDir + "/README.md", tar.TypeReg, []byte("release notes")}
	complete := []member{readme, good, {updater, tar.TypeReg, updaterBody}}
	for _, name := range []string{"config.example.yaml", "ota/README.md", "ota/updater.json",
		"ota/lalmax-nvr.service", "ota/lalmax-nvr-updater.service", "ota/lalmax-nvr-updater.conf",
		"ota/lalmax-nvr-updater-recover.service"} {
		complete = append(complete, member{releaseDir + "/" + name, tar.TypeReg, []byte("test data")})
	}
	tampered := bytes.Clone(program)
	tampered[len(tampered)-1] = 1
	wrongArch := bytes.Clone(program)
	binary.LittleEndian.PutUint16(wrongArch[18:], 183)
	for _, tc := range []struct {
		name  string
		files []member
		tail  []byte
		want  string
	}{
		{"matching archive", complete, make([]byte, 512), ""},
		{"missing executable", []member{readme}, nil, "missing required file"},
		{"missing updater", append(slices.Clone(complete[:2]), complete[3:]...), nil, updater},
		{"wrong updater architecture", []member{good, {updater, tar.TypeReg, wrongArch}}, nil, "updater: executable does not match the Linux architecture"},
		{"wrong updater trust roots", complete, nil, "updater trust roots do not match"},
		{"missing recovery unit", complete[:len(complete)-1], nil, "ota/lalmax-nvr-updater-recover.service"},
		{"linked OTA directory", []member{good, {releaseDir + "/ota", tar.TypeSymlink, nil}}, nil, "not a directory"},
		{"linked updater", []member{good, {updater, tar.TypeSymlink, nil}}, nil, "regular file at"},
		{"empty updater settings", []member{good, {releaseDir + "/ota/updater.json", tar.TypeReg, nil}}, nil, "nonempty regular file at"},
		{"duplicate executable", []member{good, good}, nil, "duplicate"},
		{"noncanonical executable", []member{good, {"./" + executable, tar.TypeReg, program}}, nil, "regular file at"},
		{"symlink executable", []member{{executable, tar.TypeSymlink, nil}}, nil, "regular file at"},
		{"hardlink executable", []member{{executable, tar.TypeLink, nil}}, nil, "regular file at"},
		{"linked release directory", []member{{releaseDir, tar.TypeSymlink, nil}, good}, nil, "not a directory"},
		{"wrong executable size", []member{{executable, tar.TypeReg, program[:64]}}, nil, "length differs"},
		{"wrong executable architecture", []member{{executable, tar.TypeReg, wrongArch}}, nil, "Linux architecture"},
		{"same length tampering", []member{{executable, tar.TypeReg, tampered}}, nil, "SHA-256 differs"},
		{"data after tar end", []member{good}, []byte("trailing data"), "unexpected data after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file, err := os.Create(filepath.Join(dir, name+".tar.gz"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = file.Close() })
			compressed, err := gzip.NewWriterLevel(file, gzip.BestSpeed)
			require.NoError(t, err)
			writer := tar.NewWriter(compressed)
			for _, entry := range tc.files {
				header := &tar.Header{Name: entry.name, Mode: 0755, Typeflag: entry.kind, Size: int64(len(entry.body))}
				if entry.kind == tar.TypeSymlink || entry.kind == tar.TypeLink {
					header.Linkname = "other"
				}
				require.NoError(t, writer.WriteHeader(header))
				_, err := writer.Write(entry.body)
				require.NoError(t, err)
			}
			require.NoError(t, writer.Close())
			_, err = compressed.Write(tc.tail)
			require.NoError(t, err)
			require.NoError(t, compressed.Close())
			require.NoError(t, file.Close())

			keys := trusted
			if tc.name == "wrong updater trust roots" {
				keys = other
			}
			err = verifyReleaseArchive(dir, artifact, commit, keys)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestVerifyReleaseArchiveUpdaterBuild(t *testing.T) {
	commit := strings.Repeat("a", 40)
	trusted := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	info := debug.BuildInfo{
		Path: "github.com/lalmax-pro/lalmax-nvr/cmd/lalmax-nvr-updater",
		Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: "linux"}, {Key: "GOARCH", Value: "arm64"}, {Key: "GOARM64", Value: "v8.0"},
			{Key: "vcs.revision", Value: commit}, {Key: "-ldflags", Value: "-X " + releasePublicKeySymbol + "=" + trusted},
		},
	}
	require.NoError(t, verifyArchiveUpdaterBuild(&info, "arm64", commit, trusted))
	for _, tc := range []struct{ name, key, value, error string }{
		{"updater built for a higher CPU level", "GOARM64", "v8.1", "GOARM64=v8.0"},
		{"mismatched checkout revision", "vcs.revision", strings.Repeat("b", 40), "commit does not match"},
		{"missing checkout revision", "vcs.revision", "", "commit does not match"},
		{"missing embedded trust roots", "-ldflags", "-s -w", "trust roots do not match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := info
			candidate.Settings = slices.Clone(info.Settings)
			for i := range candidate.Settings {
				if candidate.Settings[i].Key == tc.key {
					candidate.Settings[i].Value = tc.value
				}
			}
			require.ErrorContains(t, verifyArchiveUpdaterBuild(&candidate, "arm64", commit, trusted), tc.error)
		})
	}
	info.Path = "github.com/lalmax-pro/lalmax-nvr/cmd/lalmax-nvr"
	require.ErrorContains(t, verifyArchiveUpdaterBuild(&info, "arm64", commit, trusted), "independent updater command")
}
