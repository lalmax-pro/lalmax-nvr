//go:build linux || darwin

package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/fsusage"
	"github.com/stretchr/testify/require"
)

func TestOnlineCheckReportsConnectionFailuresAndRejectsIncompleteRelease(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	manifest, signed := testRelease(t, "v1.2.11", 33, key)
	published := testPublishedRelease(t, manifest, signed)
	published.Assets = published.Assets[:2]
	index, err := json.Marshal([]githubRelease{published})
	require.NoError(t, err)
	manager := &Manager{
		keys:    []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
		source:  githubSource(),
		runtime: Runtime{Version: "v1.2.9", OS: "linux", Arch: "amd64"},
	}
	ctx := context.Background()
	manager.source.index.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network is unreachable")
	})
	offer, err := manager.Check(ctx, "stable", "")
	require.EqualError(t, err, "could not reach the official release source")
	require.Nil(t, offer)

	manager.source.index.Timeout = 50 * time.Millisecond
	manager.source.index.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	offer, err = manager.Check(ctx, "stable", "")
	require.ErrorIs(t, err, errUpdateTimeout)
	require.Nil(t, offer)

	manager.source.index.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(&stalledReleaseBody{
			prefix: bytes.NewReader(index[:1]), ctx: r.Context(), stalled: make(chan struct{}),
		})}, nil
	})
	offer, err = manager.Check(ctx, "stable", "")
	require.ErrorIs(t, err, errUpdateTimeout)
	require.Nil(t, offer)

	manager.source.index.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		return releaseTestResponse(index), nil
	})
	manager.source.assets.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != ReleaseURL(manifest.Tag, ManifestAsset) {
			return nil, errors.New("unexpected binary request")
		}
		return releaseTestResponse(signed), nil
	})
	offer, err = manager.Check(ctx, "stable", "")
	require.ErrorContains(t, err, "release artifacts are incomplete")
	require.Nil(t, offer)
}

func TestVerifyPublicBundleDownloadsBeforeAdvertisement(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	keys := []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}
	manifest, signed := testRelease(t, "v1.2.11", 33, key)
	_, alternate := testRelease(t, "v1.2.12", 33, key)
	amdbundle := testBundle(t, signed, testBinary(62))
	armbundle := testBundle(t, signed, testBinary(183))
	tampered := bytes.Clone(armbundle)
	tampered[len(tampered)-1] ^= 1
	for _, tc := range []struct {
		name string
		body []byte
		want string
	}{
		{"both anonymously readable", armbundle, ""},
		{"authenticated metadata only", nil, "public arm64 bundle: official release source returned HTTP 404"},
		{"wrong signed manifest", testBundle(t, alternate, testBinary(183)), "does not contain the expected signed manifest"},
		{"truncated executable", armbundle[:len(armbundle)-1], "size or SHA-256 differs"},
		{"extra bytes", append(bytes.Clone(armbundle), 1), "size or SHA-256 differs"},
		{"changed executable", tampered, "size or SHA-256 differs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/" + BundleAsset("amd64"):
					_, _ = w.Write(amdbundle)
				case "/" + BundleAsset("arm64"):
					if tc.body == nil {
						http.NotFound(w, req)
						return
					}
					_, _ = w.Write(tc.body)
				default:
					http.NotFound(w, req)
				}
			}))
			t.Cleanup(server.Close)
			source := githubSource()
			var fetched []string
			source.assets.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				require.Empty(t, req.Header.Get("Authorization"))
				name := filepath.Base(req.URL.Path)
				switch req.URL.Host {
				case "github.com":
					require.Equal(t, ReleaseURL(manifest.Tag, name), req.URL.String())
					return &http.Response{StatusCode: http.StatusFound, Body: http.NoBody,
						Header: http.Header{"Location": {"https://release-assets.githubusercontent.com/" + name}}}, nil
				case "release-assets.githubusercontent.com":
					fetched = append(fetched, name)
					return roundTripTestDownload(req, server)
				default:
					t.Fatalf("unexpected public download host %q", req.URL.Host)
					return nil, nil
				}
			})
			require.ErrorContains(t, source.verifyPublicBundleDownloads(t.Context(), signed, keys, "v1.2.10", manifest.Commit), "does not match")
			require.Empty(t, fetched)
			err := source.verifyPublicBundleDownloads(t.Context(), signed, keys, manifest.Tag, manifest.Commit)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.ElementsMatch(t, []string{BundleAsset("amd64"), BundleAsset("arm64")}, fetched)
		})
	}
}

func TestVerifyPublicAdvertisementUsesAnonymousLookup(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	keys := []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}
	manifest, signed := testRelease(t, "v1.2.11", 33, key)
	otherManifest := manifest
	otherManifest.Notes = "Different signed notes for the same release"
	otherSigned, err := SignManifest(otherManifest, key)
	require.NoError(t, err)

	for _, tc := range []struct {
		name        string
		publicIndex bool
		publicAsset bool
		complete    bool
		advertised  []byte
		wantError   string
	}{
		{"exact manifest publicly discoverable", true, true, true, signed, ""},
		{"release metadata accessible only with a token", false, true, true, signed, "no signed release found"},
		{"manifest accessible only with a token", true, false, true, signed, "HTTP 404"},
		{"public index missing bundle metadata", true, true, false, signed, "release artifacts are incomplete"},
		{"different signed manifest", true, true, true, otherSigned, "does not contain the expected signed manifest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			published := testPublishedRelease(t, manifest, tc.advertised)
			if !tc.complete {
				published.Assets = published.Assets[:len(published.Assets)-1]
			}
			metadata, err := json.Marshal(published)
			require.NoError(t, err)
			source := githubSource()
			source.index.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				require.Empty(t, req.Header.Get("Authorization"))
				require.Equal(t, "api.github.com", req.URL.Host)
				if !tc.publicIndex || !strings.HasSuffix(req.URL.Path, "/releases/tags/"+manifest.Tag) {
					return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
				}
				return releaseTestResponse(metadata), nil
			})
			var fetchedManifest bool
			source.assets.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				require.Empty(t, req.Header.Get("Authorization"))
				require.Equal(t, ReleaseURL(manifest.Tag, ManifestAsset), req.URL.String())
				fetchedManifest = true
				if !tc.publicAsset {
					return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
				}
				return releaseTestResponse(tc.advertised), nil
			})
			err = source.verifyPublicAdvertisement(t.Context(), signed, keys, manifest.Tag, manifest.Commit)
			require.Equal(t, tc.publicIndex, fetchedManifest)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestOnlineDownloadFaultsPreservePreparedBundle(t *testing.T) {
	ctx := context.Background()
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	previous, previousSigned := testRelease(t, "v1.2.10", 33, key)
	target, signed := testRelease(t, "v1.2.11", 33, key)
	published := testPublishedRelease(t, target, signed)
	index, err := json.Marshal(published)
	require.NoError(t, err)
	pack := testBundle(t, signed, testBinary(62))
	tampered := bytes.Clone(pack)
	tampered[len(tampered)-1] ^= 1
	var envelope signedManifest
	require.NoError(t, json.Unmarshal(signed, &envelope))
	envelope.Signature[0] ^= 1
	invalidSignature, err := json.Marshal(envelope)
	require.NoError(t, err)
	require.Len(t, invalidSignature, len(signed))

	// Ending this HTTPS response before its promised length closes the socket
	// after the valid manifest and ELF header have been sent.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(pack)))
		if _, err := w.Write(pack[:len(pack)-1]); err != nil {
			t.Errorf("write release prefix: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	disconnect := func(r *http.Request, _ chan struct{}) (*http.Response, error) {
		return roundTripTestDownload(r, server)
	}
	stall := func(r *http.Request, stalled chan struct{}) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(&stalledReleaseBody{
			prefix: bytes.NewReader(pack[:len(pack)-1]), ctx: r.Context(), stalled: stalled,
		})}, nil
	}
	priorInstall := InstallTask{
		ID: "earlier-install", PackageRef: PackageRef{Tag: "v1.2.9", Digest: strings.Repeat("a", 64)},
		Channel: "stable", State: "succeeded",
	}
	installStatus, err := json.Marshal(installerStatus{Protocol: UpdaterProtocol, Available: true, Job: &priorInstall})
	require.NoError(t, err)

	const temporaryCredential = "temporary-download-credential"
	for _, tc := range []struct {
		name       string
		state      string
		wantError  string
		manifest   []byte
		assetReply func(*http.Request, chan struct{}) (*http.Response, error)
	}{
		{"stream timeout", "failed", errUpdateTimeout.Error(), signed, stall},
		{"canceled stream", "canceled", "", signed, stall},
		{"socket disconnect", "failed", "could not read executable", signed, disconnect},
		{"invalid signature", "failed", "release signature is not trusted", invalidSignature, nil},
		{"truncated stream", "failed", "SHA-256", signed, func(_ *http.Request, _ chan struct{}) (*http.Response, error) {
			return releaseTestResponse(pack[:len(pack)-1]), nil
		}},
		{"tampered stream", "failed", "SHA-256", signed, func(_ *http.Request, _ chan struct{}) (*http.Response, error) {
			return releaseTestResponse(tampered), nil
		}},
		{"unsafe redirect", "failed", "could not reach the official release source", signed, func(_ *http.Request, _ chan struct{}) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound, Body: http.NoBody,
				Header: http.Header{"Location": {"https://example.invalid/?token=" + temporaryCredential}},
			}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := &Manager{
				cache: t.TempDir(), dataDir: t.TempDir(), keys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
				source:  githubSource(),
				runtime: Runtime{Version: "v1.2.9", OS: "linux", Arch: "amd64", Database: "sqlite", Media: "embedded"},
				schema:  func(context.Context) (int, error) { return 33, nil },
			}
			original := testBundle(t, previousSigned, testBinary(62))
			_, err := manager.Import(ctx, "admin", bytes.NewReader(original))
			require.NoError(t, err)
			var unexpectedRequests atomic.Int32
			manager.installer = &installerClient{http: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/status" {
					unexpectedRequests.Add(1)
					return nil, errors.New("download must not modify the installation")
				}
				return releaseTestResponse(installStatus), nil
			})}}
			manager.source.index.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api.github.com" || !strings.HasSuffix(r.URL.Path, "/tags/"+target.Tag) {
					return nil, errors.New("unexpected release index request")
				}
				return releaseTestResponse(index), nil
			})
			stalled := make(chan struct{})
			if tc.wantError == errUpdateTimeout.Error() {
				manager.source.assets.Timeout = 300 * time.Millisecond
			}
			manager.source.assets.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case ReleaseURL(target.Tag, ManifestAsset):
					return releaseTestResponse(tc.manifest), nil
				case ReleaseURL(target.Tag, BundleAsset("amd64")):
					if tc.assetReply != nil {
						return tc.assetReply(r, stalled)
					}
				}
				unexpectedRequests.Add(1)
				return nil, errors.New("unexpected download request")
			})
			task, err := manager.Download("admin", "stable", target.Tag)
			require.NoError(t, err)
			if tc.state == "canceled" {
				select {
				case <-stalled:
				case <-time.After(5 * time.Second):
					t.Fatal("download did not start streaming the binary")
				}
				status := manager.Status(ctx)
				require.Equal(t, "downloading", status.Task.State)
				require.Equal(t, previous.Tag, status.Prepared.Tag)
				_, err := manager.Download("admin", "stable", target.Tag)
				require.ErrorIs(t, err, ErrBusy)
				require.NoError(t, manager.Cancel(task.ID))
			}
			require.Eventually(t, func() bool {
				status := manager.Status(ctx)
				return status.Task.ID == task.ID && status.Task.State == tc.state
			}, 5*time.Second, 10*time.Millisecond)
			status := manager.Status(ctx)
			if tc.wantError == "" {
				require.Empty(t, status.Task.Error)
			} else {
				require.Contains(t, status.Task.Error, tc.wantError)
			}
			require.NotContains(t, status.Task.Error, temporaryCredential)
			require.Zero(t, unexpectedRequests.Load())
			require.Equal(t, previous.Tag, status.Prepared.Tag)
			require.Equal(t, "v1.2.9", status.Version)
			require.Equal(t, &priorInstall, status.Installation)
			stored, err := os.ReadFile(filepath.Join(manager.cache, stagedBundle))
			require.NoError(t, err)
			require.Equal(t, original, stored)
			require.NoFileExists(t, filepath.Join(manager.cache, ".pending.nvr-update.part"))
		})
	}
}

const (
	downloadWorkerRootEnv   = "NVR_TEST_DOWNLOAD_WORKER_ROOT"
	downloadWorkerActionEnv = "NVR_TEST_DOWNLOAD_WORKER_ACTION"
	downloadWorkerExit      = 23
	downloadWorkerOldTag    = "v1.2.10"
	downloadWorkerNewTag    = "v1.2.11"
)

func TestOnlineDownloadOwnerExitPreservesPreparedBundle(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	action := os.Getenv(downloadWorkerActionEnv)
	root := os.Getenv(downloadWorkerRootEnv)
	if action == "" {
		root = t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(root, "cache"), 0700))
		require.NoError(t, os.Mkdir(filepath.Join(root, "recordings"), 0700))
	} else {
		require.True(t, filepath.IsAbs(root))
		require.Contains(t, []string{"interrupt", "retry"}, action)
	}
	manager := &Manager{
		cache: filepath.Join(root, "cache"), dataDir: filepath.Join(root, "recordings"),
		keys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}, source: githubSource(),
		runtime: Runtime{Version: "v1.2.9", OS: "linux", Arch: "amd64", Database: "sqlite", Media: "embedded"},
		schema:  func(context.Context) (int, error) { return 33, nil },
	}
	if action != "" {
		runDownloadWorker(t, manager, key, action == "interrupt")
		return
	}

	_, signed := testRelease(t, downloadWorkerOldTag, 33, key)
	original := testBundle(t, signed, testBinary(62))
	_, err := manager.Import(t.Context(), "admin", bytes.NewReader(original))
	require.NoError(t, err)
	staged := filepath.Join(manager.cache, stagedBundle)
	partial := filepath.Join(manager.cache, ".pending.nvr-update.part")
	testBin, err := os.Executable()
	require.NoError(t, err)
	run := func(action string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		worker := exec.CommandContext(ctx, testBin, "-test.run=^"+t.Name()+"$")
		worker.Env = append(worker.Environ(), downloadWorkerRootEnv+"="+root, downloadWorkerActionEnv+"="+action)
		return worker.CombinedOutput()
	}

	output, err := run("interrupt")
	var exited *exec.ExitError
	require.ErrorAs(t, err, &exited, "%s", output)
	require.Equal(t, downloadWorkerExit, exited.ExitCode(), "%s", output)
	stored, err := os.ReadFile(staged)
	require.NoError(t, err)
	require.Equal(t, original, stored)
	prepared := manager.Status(t.Context()).Prepared
	require.NotNil(t, prepared)
	require.Equal(t, downloadWorkerOldTag, prepared.Tag)
	stale, err := os.ReadFile(partial)
	require.NoError(t, err)
	reader := bytes.NewReader(stale)
	encoded, err := readManifest(reader)
	require.NoError(t, err)
	manifest, err := VerifyManifest(encoded, manager.keys)
	require.NoError(t, err)
	require.Equal(t, downloadWorkerNewTag, manifest.Tag)
	prefix, err := io.ReadAll(reader)
	require.NoError(t, err)
	executable := testBinary(62)
	require.Equal(t, executable[:len(executable)-1], prefix)

	output, err = run("retry")
	require.NoError(t, err, "%s", output)
	require.NoFileExists(t, partial)
	prepared = manager.Status(t.Context()).Prepared
	require.NotNil(t, prepared)
	require.Equal(t, downloadWorkerNewTag, prepared.Tag)
}

func runDownloadWorker(t *testing.T, manager *Manager, key ed25519.PrivateKey, interrupt bool) {
	t.Helper()
	target, signed := testRelease(t, downloadWorkerNewTag, 33, key)
	index, err := json.Marshal(testPublishedRelease(t, target, signed))
	require.NoError(t, err)
	pack := testBundle(t, signed, testBinary(62))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(pack)))
		body := pack
		if interrupt {
			body = pack[:len(pack)-1]
		}
		if _, err := w.Write(body); err != nil {
			t.Errorf("write test bundle: %v", err)
			return
		}
		if interrupt {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush partial HTTPS response: %v", err)
				return
			}
			<-r.Context().Done()
		}
	}))
	t.Cleanup(server.Close)
	manager.source.index.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/tags/"+target.Tag) {
			return nil, errors.New("unexpected release index request")
		}
		return releaseTestResponse(index), nil
	})
	manager.source.assets.Timeout = 10 * time.Second
	manager.source.assets.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case ReleaseURL(target.Tag, ManifestAsset):
			return releaseTestResponse(signed), nil
		case ReleaseURL(target.Tag, BundleAsset("amd64")):
			return roundTripTestDownload(r, server)
		default:
			return nil, errors.New("unexpected download request")
		}
	})
	prepared := manager.Status(t.Context()).Prepared
	require.NotNil(t, prepared)
	require.Equal(t, downloadWorkerOldTag, prepared.Tag)
	task, err := manager.Download("admin", "stable", target.Tag)
	require.NoError(t, err)
	if interrupt {
		partial := filepath.Join(manager.cache, ".pending.nvr-update.part")
		require.Eventually(t, func() bool {
			status := manager.Status(t.Context())
			info, err := os.Stat(partial)
			return err == nil && info.Size() == int64(len(pack)-1) && status.Task.State == "downloading"
		}, 5*time.Second, 10*time.Millisecond)
		// Exit this test process before the transfer can run its deferred cleanup.
		os.Exit(downloadWorkerExit)
	}
	require.Eventually(t, func() bool {
		status := manager.Status(t.Context())
		return status.Task.ID == task.ID && !status.Task.EndedAt.IsZero()
	}, 5*time.Second, 10*time.Millisecond)
	status := manager.Status(t.Context())
	require.Equal(t, "prepared", status.Task.State, status.Task.Error)
	stored, err := os.ReadFile(filepath.Join(manager.cache, stagedBundle))
	require.NoError(t, err)
	require.Equal(t, pack, stored)
}

func TestOnlineDownloadReservesRecordingDiskSpace(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	previous, previousSigned := testRelease(t, "v1.2.10", 33, key)
	target, signed := testRelease(t, "v1.2.11", 33, key)
	index, err := json.Marshal(testPublishedRelease(t, target, signed))
	require.NoError(t, err)
	original := testBundle(t, previousSigned, testBinary(62))
	bundle := testBundle(t, signed, testBinary(62))
	required := uint64(len(bundle))
	const blockSize = 4096
	const total = 250 * blockSize
	const reserve = 194_561 // Cleanup starts when integer usage exceeds 80%.
	const allocatedReserve = (reserve/blockSize + 1) * blockSize

	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Host == "api.github.com" && strings.HasSuffix(r.URL.Path, "/tags/"+target.Tag):
			return releaseTestResponse(index), nil
		case r.URL.String() == ReleaseURL(target.Tag, ManifestAsset):
			return releaseTestResponse(signed), nil
		case r.URL.String() == ReleaseURL(target.Tag, BundleAsset("amd64")):
			return releaseTestResponse(bundle), nil
		default:
			return nil, errors.New("unexpected release request")
		}
	})}
	sharedPool := fsusage.PoolID{BtrfsFSID: [16]byte{1}}
	otherPool := fsusage.PoolID{BtrfsFSID: [16]byte{2}}
	for _, tc := range []struct {
		name                     string
		cachePool                fsusage.PoolID
		blockSize                uint64
		cacheFree, recordingFree uint64
		wantError                string
	}{
		{"shared Btrfs pool below recording reserve", sharedPool, 1, required + reserve, required + reserve - 1, "protect recordings"},
		{"shared Btrfs pool at recording reserve", sharedPool, 1, required, required + reserve, ""},
		{"shared Btrfs pool has less than the required bytes on the recording path", sharedPool, 1, required + reserve, required - 1, "protect recordings"},
		{"shared Btrfs pool must cover filesystem allocation", sharedPool, blockSize, allocatedReserve, allocatedReserve, "protect recordings"},
		{"separate Btrfs pool can use its full free space", otherPool, 1, required, 0, ""},
		{"separate Btrfs pool still needs room for the whole bundle", otherPool, 1, required - 1, 0, "insufficient free space"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{
				cache:            t.TempDir(),
				dataDir:          t.TempDir(),
				keys:             []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
				source:           releaseSource{index: client, assets: client},
				runtime:          Runtime{Version: "v1.2.9", OS: "linux", Arch: "amd64", Database: "sqlite", Media: "embedded"},
				schema:           func(context.Context) (int, error) { return 33, nil },
				cleanupThreshold: 80,
				cacheSpace: func(*os.File, string) (cacheDiskSpace, error) {
					return cacheDiskSpace{
						cache:      fsusage.Space{Pool: tc.cachePool, Available: tc.cacheFree, BlockSize: tc.blockSize},
						recordings: fsusage.Space{Pool: sharedPool, Total: total, Available: tc.recordingFree},
					}, nil
				},
			}
			staged := filepath.Join(m.cache, stagedBundle)
			require.NoError(t, os.WriteFile(staged, original, 0600))
			task, err := m.Download("admin", "stable", target.Tag)
			require.NoError(t, err)
			ctx := t.Context()
			require.Eventually(t, func() bool {
				status := m.Status(ctx)
				return status.Task != nil && status.Task.ID == task.ID && !status.Task.EndedAt.IsZero()
			}, 5*time.Second, 10*time.Millisecond)

			status := m.Status(ctx)
			stored, err := os.ReadFile(staged)
			require.NoError(t, err)
			require.NoFileExists(t, filepath.Join(m.cache, ".pending.nvr-update.part"))
			require.NotNil(t, status.Prepared)
			if tc.wantError != "" {
				require.Equal(t, "failed", status.Task.State)
				require.Contains(t, status.Task.Error, tc.wantError)
				require.Equal(t, previous.Tag, status.Prepared.Tag)
				require.Equal(t, original, stored)
				return
			}
			require.Equal(t, "prepared", status.Task.State)
			require.Equal(t, target.Tag, status.Prepared.Tag)
			require.Equal(t, bundle, stored)
		})
	}
}

func roundTripTestDownload(r *http.Request, server *httptest.Server) (*http.Response, error) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, server.URL+r.URL.EscapedPath(), nil)
	if err != nil {
		return nil, err
	}
	req.Header = r.Header.Clone()
	return server.Client().Transport.RoundTrip(req)
}

func releaseTestResponse(data []byte) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}
}

type stalledReleaseBody struct {
	prefix  *bytes.Reader
	ctx     context.Context
	stalled chan struct{}
}

func (r *stalledReleaseBody) Read(p []byte) (int, error) {
	if r.prefix.Len() > 0 {
		return r.prefix.Read(p)
	}
	close(r.stalled)
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}
