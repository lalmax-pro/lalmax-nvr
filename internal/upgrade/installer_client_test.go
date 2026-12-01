//go:build linux || darwin

package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInstallerClientSelectsExactSignedArtifactAndTracksAfterRestart(t *testing.T) {
	ctx := context.Background()
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	release, signed := testRelease(t, "V1.2.10", 33, key)
	artifact, ok := release.ArtifactFor("linux", "amd64")
	require.True(t, ok)
	ref := PackageRef{Tag: release.Tag, Digest: artifact.SHA256}
	identity := InstallIdentity{Version: ref.Tag, SHA256: ref.Digest}
	job := InstallTask{ID: "DT123456", PackageRef: ref, Actor: "admin", State: "queued", Target: &identity}
	requests := 0
	installer := &installerClient{http: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		var payload any
		code := http.StatusOK
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/status":
			payload = installerStatus{Protocol: UpdaterProtocol, Available: true, Job: &job}
		case "POST /v1/preflight":
			var got PackageRef
			require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
			require.Equal(t, ref, got)
			payload = InstallPreflight{Target: identity}
		case "POST /v1/install":
			var got struct {
				PackageRef
				Actor string `json:"actor"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
			require.Equal(t, ref, got.PackageRef)
			require.Equal(t, "admin", got.Actor)
			code, payload = http.StatusAccepted, job
		case "POST /v1/tasks/DT123456/cancel":
			job.State = "canceled"
			payload = job
		case "GET /v1/tasks/DT123456":
			payload = job
		default:
			t.Fatalf("unexpected updater request %s %s", r.Method, r.URL.Path)
		}
		data, err := json.Marshal(payload)
		require.NoError(t, err)
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}}
	m := &Manager{
		cache: t.TempDir(), dataDir: t.TempDir(), keys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
		runtime:   Runtime{Version: "v1.2.9", OS: "linux", Arch: "amd64", Database: "sqlite", Media: "embedded"},
		schema:    func(context.Context) (int, error) { return 33, nil },
		installer: installer,
	}
	_, err := m.Import(ctx, "admin", bytes.NewReader(testBundle(t, signed, testBinary(62))))
	require.NoError(t, err)
	_, err = m.Preflight(ctx, PackageRef{Tag: ref.Tag, Digest: strings.Repeat("0", 64)})
	require.ErrorContains(t, err, "package changed")
	require.Zero(t, requests)
	status := m.Status(ctx)
	require.True(t, status.InstallAvailable)
	require.Equal(t, ref.Digest, status.Prepared.Digest)
	require.True(t, status.Installation.Cancelable)
	report, err := m.Preflight(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, identity, report.Target)
	got, err := m.Install(ctx, ref, "admin")
	require.NoError(t, err)
	require.Equal(t, job.ID, got.ID)
	got, err = m.CancelInstall(ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, "canceled", got.State)
	require.False(t, got.Cancelable)

	restarted := &Manager{installer: installer}
	got, err = restarted.InstallTask(ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, job.ID, got.ID)
	require.Equal(t, job.State, got.State)
	require.False(t, restarted.Status(ctx).InstallAvailable)
	require.Equal(t, job.ID, restarted.Status(ctx).Installation.ID)
}

func TestInstallerStatusChecksProtocolAndValidStates(t *testing.T) {
	ctx := context.Background()
	for _, body := range []string{
		`{"available":true}`,
		`{"protocol":1,"available":true,"job":{"id":"../bad","state":"stopping"}}`,
		strings.Repeat("x", installerMaxResponse+1),
	} {
		m := &Manager{cache: t.TempDir(), installer: &installerClient{http: &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}}
		status := m.Status(ctx)
		require.False(t, status.InstallerReady)
		require.False(t, status.InstallAvailable)
	}
}
