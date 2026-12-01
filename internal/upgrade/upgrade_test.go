//go:build linux || darwin

package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testBinary(machine uint16) []byte {
	executable := append(make([]byte, elfHeaderSize), []byte("signed build")...)
	copy(executable, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(executable[16:], 2)
	binary.LittleEndian.PutUint16(executable[18:], machine)
	return executable
}

func testRelease(t *testing.T, version string, schema int, key ed25519.PrivateKey) (Manifest, []byte) {
	t.Helper()
	m := Manifest{
		Format: Format, Tag: version, Channel: "stable", Commit: strings.Repeat("a", 40),
		MinimumSource: "v1.2.0", MinimumUpdater: UpdaterProtocol, SourceSchema: 33, TargetSchema: schema,
	}
	if strings.Contains(version, "-") {
		m.Channel = "prerelease"
	}
	for arch, machine := range map[string]uint16{"amd64": 62, "arm64": 183} {
		size, digest, err := BinaryDigest(bytes.NewReader(testBinary(machine)), arch)
		require.NoError(t, err)
		m.Artifacts = append(m.Artifacts, Artifact{OS: "linux", Arch: arch, Size: size, SHA256: digest, URL: ReleaseURL(version, BundleAsset(arch))})
	}
	encoded, err := SignManifest(m, key)
	require.NoError(t, err)
	return m, encoded
}

func testBundle(t *testing.T, encoded, executable []byte) []byte {
	t.Helper()
	var bundle bytes.Buffer
	require.NoError(t, WriteBundle(&bundle, encoded, bytes.NewReader(executable)))
	return bundle.Bytes()
}

func TestImportChecksBeforeReplacingPreparedBundle(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	_, signed := testRelease(t, "V1.2.10", 33, key)
	_, downgrade := testRelease(t, "v1.2.8", 33, key)
	_, schemaChange := testRelease(t, "v1.2.11", 34, key)
	_, forged := testRelease(t, "V1.2.10", 33, ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	originalKeys := releasePublicKeys
	releasePublicKeys = base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	t.Cleanup(func() { releasePublicKeys = originalKeys })

	ctx := context.Background()
	cache, data := t.TempDir(), t.TempDir()
	require.NoError(t, os.Chmod(cache, 0700))
	info := Runtime{Version: "1.2.9", OS: "linux", Arch: "amd64", Deployment: "systemd", Database: "sqlite", Media: "embedded"}
	open := func() *Manager {
		return NewManager(info, cache, data, func(context.Context) (int, error) { return 33, nil })
	}
	m := open()
	require.True(t, m.Status(ctx).PrepareAvailable)
	require.False(t, m.Status(ctx).InstallAvailable)
	executable := testBinary(62)
	good := testBundle(t, signed, executable)
	task, err := m.Import(ctx, "admin", bytes.NewReader(good))
	require.NoError(t, err)
	require.Equal(t, "prepared", task.State)
	staged := filepath.Join(cache, stagedBundle)
	require.FileExists(t, staged)
	require.Equal(t, "V1.2.10", open().Status(ctx).Prepared.Tag)

	tampered := bytes.Clone(good)
	tampered[len(tampered)-1] ^= 1
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"wrong architecture", testBundle(t, signed, testBinary(183)), "Linux architecture"},
		{"changed binary", tampered, "SHA-256"},
		{"truncated binary", good[:len(good)-1], "SHA-256"},
		{"trailing data", append(bytes.Clone(good), 1), "SHA-256"},
		{"untrusted key", testBundle(t, forged, executable), "signature"},
		{"older version", testBundle(t, downgrade, executable), "newer"},
		{"schema transition", testBundle(t, schemaChange, executable), "schema transition"},
		{"archive paths", []byte("../../lalmax-nvr"), "update header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, err := m.Import(ctx, "admin", bytes.NewReader(tc.data))
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, "failed", task.State)
			stored, err := os.ReadFile(staged)
			require.NoError(t, err)
			require.Equal(t, good, stored)
		})
	}
	t.Run("cache write permission denied", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("requires a service user without root write privileges")
		}
		require.NoError(t, os.Chmod(cache, 0500))
		t.Cleanup(func() { require.NoError(t, os.Chmod(cache, 0700)) })
		task, err := m.Import(ctx, "admin", bytes.NewReader(good))
		require.ErrorContains(t, err, "could not create a private update cache file")
		require.Equal(t, "failed", task.State)
		stored, err := os.ReadFile(staged)
		require.NoError(t, err)
		require.Equal(t, good, stored)
	})
	require.NoFileExists(t, filepath.Join(cache, ".pending.nvr-update.part"))
}

func TestSignedManifestRejectsUnsupportedPlatformAndCPUVariant(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	keys := []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}
	manifest, legacy := testRelease(t, "v1.2.10", 33, key)
	_, err := VerifyManifest(legacy, keys)
	require.NoError(t, err)
	for i := range manifest.Artifacts {
		manifest.Artifacts[i].Variant = BaselineVariant(manifest.Artifacts[i].Arch)
	}
	signed, err := SignManifest(manifest, key)
	require.NoError(t, err)
	verified, err := VerifyManifest(signed, keys)
	require.NoError(t, err)
	require.Equal(t, manifest.Artifacts, verified.Artifacts)

	for _, tc := range []struct {
		name string
		arch string
		edit func(*Artifact)
		want string
	}{
		{"wrong OS", "amd64", func(a *Artifact) { a.OS = "windows" }, "invalid Linux amd64 artifact"},
		{"wrong architecture", "arm64", func(a *Artifact) { a.Arch = "arm" }, "invalid Linux arm64 artifact"},
		{"higher x86 baseline", "amd64", func(a *Artifact) { a.Variant = "v3" }, "unsupported Linux amd64 CPU variant"},
		{"optional ARM extension", "arm64", func(a *Artifact) { a.Variant = "v8.0,lse" }, "unsupported Linux arm64 CPU variant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := manifest
			m.Artifacts = append([]Artifact(nil), manifest.Artifacts...)
			for i := range m.Artifacts {
				if m.Artifacts[i].Arch == tc.arch {
					tc.edit(&m.Artifacts[i])
				}
			}
			_, err := SignManifest(m, key)
			require.ErrorContains(t, err, tc.want)
			payload, err := json.Marshal(m)
			require.NoError(t, err)
			envelope, err := json.Marshal(signedManifest{Payload: payload, Signature: ed25519.Sign(key, payload)})
			require.NoError(t, err)
			_, err = VerifyManifest(envelope, keys)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testPublishedRelease(t *testing.T, manifest Manifest, encoded []byte) githubRelease {
	t.Helper()
	data := map[string]any{
		"tag_name": manifest.Tag, "prerelease": manifest.Channel == "prerelease",
		"assets": []map[string]any{
			{"name": ManifestAsset, "state": "uploaded", "size": len(encoded)},
			{"name": BundleAsset("amd64"), "state": "uploaded", "size": len(testBundle(t, encoded, testBinary(62)))},
			{"name": BundleAsset("arm64"), "state": "uploaded", "size": len(testBundle(t, encoded, testBinary(183)))},
		},
	}
	body, err := json.Marshal(data)
	require.NoError(t, err)
	var release githubRelease
	require.NoError(t, json.Unmarshal(body, &release))
	return release
}

func TestGitHubSignedReleaseSelectionAndDownload(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	stable, stableSigned := testRelease(t, "V1.2.10", 33, key)
	preview, previewSigned := testRelease(t, "v1.2.11-rc.2", 33, key)
	stableIndex, previewIndex := testPublishedRelease(t, stable, stableSigned), testPublishedRelease(t, preview, previewSigned)
	list, err := json.Marshal([]githubRelease{previewIndex, stableIndex})
	require.NoError(t, err)
	tag, err := json.Marshal(stableIndex)
	require.NoError(t, err)
	pack := testBundle(t, stableSigned, testBinary(183))
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		var payload []byte
		status := http.StatusOK
		switch {
		case strings.HasSuffix(r.URL.Path, "/tags/"+stable.Tag):
			payload = tag
		case strings.Contains(r.URL.Path, "/tags/"):
			status = http.StatusNotFound
		case strings.HasSuffix(r.URL.Path, "/releases"):
			payload = list
		case r.URL.String() == ReleaseURL(stable.Tag, ManifestAsset):
			payload = stableSigned
		case r.URL.String() == ReleaseURL(preview.Tag, ManifestAsset):
			payload = previewSigned
		case r.URL.String() == ReleaseURL(stable.Tag, BundleAsset("arm64")):
			payload = pack
		default:
			return nil, fmt.Errorf("unexpected release request")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})}
	m := &Manager{
		cache: t.TempDir(), dataDir: t.TempDir(), keys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
		source:  releaseSource{index: client, assets: client},
		runtime: Runtime{Version: "v1.2.9", OS: "linux", Arch: "arm64", Database: "sqlite", Media: "embedded"},
		schema:  func(context.Context) (int, error) { return 33, nil },
	}
	ctx := context.Background()
	offer, err := m.Check(ctx, "stable", "")
	require.NoError(t, err)
	require.Equal(t, stable.Tag, offer.Tag)
	offer, err = m.Check(ctx, "prerelease", "")
	require.NoError(t, err)
	require.Equal(t, preview.Tag, offer.Tag)
	offer, err = m.Check(ctx, "stable", "1.2.10")
	require.NoError(t, err)
	require.True(t, offer.Compatible)
	require.Equal(t, stable.Tag, offer.Tag)
	task, err := m.Download("admin", "stable", offer.Tag)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		state := m.Status(ctx)
		return state.Task != nil && state.Task.ID == task.ID && state.Task.State == "prepared"
	}, time.Second, time.Millisecond*10)
	require.Equal(t, stable.Tag, m.Status(ctx).Prepared.Tag)
}

func TestAssetRedirectRestrictsDestination(t *testing.T) {
	for _, location := range []string{
		"http://github.com/file", "https://github.com.evil.invalid/file",
		"https://github.com:8080/file", "https://user@github.com/file",
	} {
		r, err := http.NewRequest(http.MethodGet, location, nil)
		require.NoError(t, err)
		require.Error(t, assetRedirect(r, nil))
	}
	r, err := http.NewRequest(http.MethodGet, "https://release-assets.githubusercontent.com/file", nil)
	require.NoError(t, err)
	require.NoError(t, assetRedirect(r, nil))
	require.Error(t, assetRedirect(r, []*http.Request{r, r, r, r}))
}

func TestConcurrentPreparationAndCancellation(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	_, signed := testRelease(t, "v1.2.10", 33, key)
	m := &Manager{
		cache: t.TempDir(), dataDir: t.TempDir(), keys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
		runtime: Runtime{Version: "v1.2.9", OS: "linux", Arch: "amd64", Database: "sqlite", Media: "embedded"},
		schema:  func(context.Context) (int, error) { return 33, nil },
	}
	ctx := context.Background()
	receiver, sender := io.Pipe()
	defer receiver.Close()
	defer sender.Close()
	result := make(chan Task, 1)
	go func() {
		task, _ := m.Import(ctx, "admin", receiver)
		result <- task
	}()
	require.NoError(t, WriteBundle(sender, signed, bytes.NewReader(nil)))
	status := m.Status(ctx)
	require.NotNil(t, status.Task)
	duplicate, err := m.Import(ctx, "other-admin", bytes.NewReader(nil))
	require.ErrorIs(t, err, ErrBusy)
	require.Empty(t, duplicate.ID)
	require.NoError(t, m.Cancel(status.Task.ID))
	require.NoError(t, sender.Close())
	select {
	case task := <-result:
		require.Equal(t, "canceled", task.State)
		require.Empty(t, task.Error)
	case <-time.After(time.Second):
		t.Fatal("preparation did not finish after cancellation and disconnect")
	}
	require.Nil(t, m.Status(ctx).Prepared)
}
