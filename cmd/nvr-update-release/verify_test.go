package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"github.com/stretchr/testify/require"
)

func TestCheckBootstrapPublicKeys(t *testing.T) {
	args := []string{"-check-public-keys"}
	t.Setenv("NVR_UPDATE_SIGNING_SEED", "")
	t.Setenv("NVR_UPDATE_PUBLIC_KEYS", "")
	require.ErrorContains(t, run(args), "must contain at least one")
	t.Setenv("NVR_UPDATE_PUBLIC_KEYS", "invalid")
	require.ErrorContains(t, run(args), "invalid release public key")
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	oldKey := base64.StdEncoding.EncodeToString(key)
	nextKey := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	t.Setenv("NVR_UPDATE_PUBLIC_KEYS", oldKey+"\n")
	require.ErrorContains(t, run(args), "without whitespace")
	t.Setenv("NVR_UPDATE_PUBLIC_KEYS", oldKey+", "+nextKey)
	require.ErrorContains(t, run(args), "without whitespace")
	t.Setenv("NVR_UPDATE_PUBLIC_KEYS", oldKey+","+nextKey)
	require.NoError(t, run(args))
	require.ErrorContains(t, run(append(args, "-tag=v1.2.3")), "provide only")
}

func TestCheckArchivesDoesNotRequireSigningSeed(t *testing.T) {
	t.Setenv("NVR_UPDATE_SIGNING_SEED", "")
	executable := filepath.Join(t.TempDir(), "missing")
	args := []string{"-check-archives", "-tag", "v1.2.33", "-commit", strings.Repeat("a", 40),
		"-amd64", executable, "-arm64", executable, "-archive-dir", t.TempDir()}
	require.ErrorContains(t, run(args), "amd64 release binary:")
	require.ErrorContains(t, run(append(args, "unexpected")), "provide -check-archives")
}

func TestVerifyAdvertisementUsesLocalManifest(t *testing.T) {
	dir := t.TempDir()
	args := []string{"-verify-advertisement", dir, "-tag", "v1.2.33", "-commit", strings.Repeat("a", 40)}
	require.ErrorContains(t, run(args), upgrade.ManifestAsset)
	require.ErrorContains(t, run(append(args, "-verify-downloads", dir)), "provide either")
}

func TestVerifyReleaseAssets(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	keys := []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}
	manifest := upgrade.Manifest{
		Format: upgrade.Format, Tag: "V1.2.32", Commit: strings.Repeat("a", 40), Channel: "stable",
		MinimumSource: "v1.2.31", MinimumUpdater: upgrade.UpdaterProtocol, SourceSchema: 35, TargetSchema: 35,
	}
	binaries := make(map[string][]byte)
	for arch, machine := range map[string]uint16{"amd64": 62, "arm64": 183} {
		executable := make([]byte, 65)
		copy(executable, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
		binary.LittleEndian.PutUint16(executable[16:], 2)
		binary.LittleEndian.PutUint16(executable[18:], machine)
		size, digest, err := upgrade.BinaryDigest(bytes.NewReader(executable), arch)
		require.NoError(t, err)
		manifest.Artifacts = append(manifest.Artifacts, upgrade.Artifact{
			OS: "linux", Arch: arch, Variant: upgrade.BaselineVariant(arch), Size: size, SHA256: digest,
			URL: upgrade.ReleaseURL(manifest.Tag, upgrade.BundleAsset(arch)),
		})
		binaries[arch] = executable
	}
	dir, signed := writeReleaseAssetsForTest(t, manifest, key, binaries)
	_, err := upgrade.VerifyManifest(append(bytes.Clone(signed), ' '), keys)
	require.ErrorContains(t, err, "bundle size does not match")
	manifestPath := filepath.Join(dir, upgrade.ManifestAsset)
	require.NoError(t, verifyAssets(dir, manifest.Tag, manifest.Commit, keys, ""))
	require.ErrorContains(t, verifyAssets(dir, "v1.2.32", manifest.Commit, keys, ""), "release tag and commit")
	require.ErrorContains(t, verifyAssets(dir, manifest.Tag, strings.Repeat("b", 40), keys, ""), "release tag and commit")
	require.ErrorContains(t, verifyAssets(dir, manifest.Tag, manifest.Commit, nil, ""), "signature is not trusted")

	t.Run("trust root rotation and revocation", func(t *testing.T) {
		nextKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
		next := manifest
		next.Tag, next.MinimumSource = "v1.2.33", manifest.Tag
		next.Artifacts = slices.Clone(manifest.Artifacts)
		for i := range next.Artifacts {
			artifact := &next.Artifacts[i]
			artifact.URL = upgrade.ReleaseURL(next.Tag, upgrade.BundleAsset(artifact.Arch))
		}
		nextDir, _ := writeReleaseAssetsForTest(t, next, nextKey, binaries)
		oldPublic := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
		nextPublic := base64.StdEncoding.EncodeToString(nextKey.Public().(ed25519.PublicKey))
		bothPublic := oldPublic + "," + nextPublic
		t.Setenv("NVR_UPDATE_SIGNING_SEED", "")

		for _, tc := range []struct {
			name, roots, releaseDir, tag string
			trusted                      bool
		}{
			{"old release with original key", oldPublic, dir, manifest.Tag, true},
			{"new release before adding its key", oldPublic, nextDir, next.Tag, false},
			{"old release with overlapping keys", bothPublic, dir, manifest.Tag, true},
			{"new release with overlapping keys", bothPublic, nextDir, next.Tag, true},
			{"old release after removing its key", nextPublic, dir, manifest.Tag, false},
			{"new release after removing the old key", nextPublic, nextDir, next.Tag, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("NVR_UPDATE_PUBLIC_KEYS", tc.roots)
				err := run([]string{"-verify", tc.releaseDir, "-tag", tc.tag, "-commit", manifest.Commit})
				if tc.trusted {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, "release signature is not trusted")
				}
			})
		}
	})

	arm := filepath.Join(dir, upgrade.BundleAsset("arm64"))
	bundle, err := os.ReadFile(arm)
	require.NoError(t, err)
	tampered := bytes.Clone(bundle)
	tampered[len(tampered)-1] ^= 1
	require.NoError(t, os.WriteFile(arm, tampered, 0600))
	require.ErrorContains(t, verifyAssets(dir, manifest.Tag, manifest.Commit, keys, ""), "executable length or SHA-256")
	require.NoError(t, os.WriteFile(arm, bundle[:len(bundle)-1], 0600))
	require.ErrorContains(t, verifyAssets(dir, manifest.Tag, manifest.Commit, keys, ""), "executable length or SHA-256")

	manifest.Notes = "Different signed manifest with the same tag and binaries"
	replacement, err := signReleaseManifest(manifest, key)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, replacement, 0600))
	require.NoError(t, os.WriteFile(arm, bundle, 0600))
	require.ErrorContains(t, verifyAssets(dir, manifest.Tag, manifest.Commit, keys, ""), "published signed manifest")
}

func TestVerifyReleaseBuildIdentity(t *testing.T) {
	const tag = "V1.2.33"
	commit := strings.Repeat("a", 40)
	keys := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	flags := "-s -w -X=main.appVersion=" + tag + " -X 'main.commitHash=" + commit + "' -X " + releasePublicKeySymbol + "=" + keys
	valid := debug.BuildInfo{
		Path: "github.com/lalmax-pro/lalmax-nvr/cmd/lalmax-nvr",
		Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: "linux"}, {Key: "GOARCH", Value: "arm64"}, {Key: "GOARM64", Value: "v8.0"},
			{Key: "vcs.revision", Value: commit}, {Key: "-ldflags", Value: flags},
		},
	}
	got, err := verifyReleaseBuild(&valid, "arm64", tag, commit)
	require.NoError(t, err)
	require.Equal(t, releaseBinaryBuild{variant: "v8.0", publicKeys: keys}, got)

	for _, tc := range []struct {
		name, setting, value, want string
	}{
		{"another command", "path", "another/cmd", "NVR command"},
		{"higher baseline", "GOARM64", "v8.1", "GOARM64=v8.0"},
		{"stale linked tag", "-ldflags", strings.Replace(flags, tag, "V1.2.32", 1), "version or commit"},
		{"stale linked commit", "-ldflags", strings.Replace(flags, commit, strings.Repeat("b", 40), 1), "version or commit"},
		{"stale checkout", "vcs.revision", strings.Repeat("b", 40), "version or commit"},
		{"missing checkout revision", "vcs.revision", "", "version or commit"},
		{"missing trust roots", "-ldflags", strings.TrimSuffix(flags, keys), "release trust roots"},
		{"invalid trust roots", "-ldflags", strings.TrimSuffix(flags, keys) + "invalid", "release trust roots"},
		{"duplicate linker assignments", "-ldflags", flags + " -X main.appVersion=" + tag, "ambiguous build linker assignments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := valid
			info.Settings = slices.Clone(valid.Settings)
			if tc.setting == "path" {
				info.Path = tc.value
			}
			for i := range info.Settings {
				if info.Settings[i].Key == tc.setting {
					info.Settings[i].Value = tc.value
				}
			}
			_, err := verifyReleaseBuild(&info, "arm64", tag, commit)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func writeReleaseAssetsForTest(t *testing.T, manifest upgrade.Manifest, key ed25519.PrivateKey, binaries map[string][]byte) (string, []byte) {
	t.Helper()
	signed, err := signReleaseManifest(manifest, key)
	require.NoError(t, err)
	verified, err := upgrade.VerifyManifest(signed, []ed25519.PublicKey{key.Public().(ed25519.PublicKey)})
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, upgrade.ManifestAsset), signed, 0600))
	for arch, executable := range binaries {
		var bundle bytes.Buffer
		require.NoError(t, upgrade.WriteBundle(&bundle, signed, bytes.NewReader(executable)))
		artifact, ok := verified.ArtifactFor("linux", arch)
		require.True(t, ok)
		require.Equal(t, int64(bundle.Len()), artifact.BundleSize)
		require.NoError(t, os.WriteFile(filepath.Join(dir, upgrade.BundleAsset(arch)), bundle.Bytes(), 0600))
	}
	return dir, signed
}
