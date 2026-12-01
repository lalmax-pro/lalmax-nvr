package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/fsusage"
	"golang.org/x/mod/semver"
)

const stagedBundle = StagedBundleName

var (
	ErrBusy     = errors.New("another package is being prepared")
	ErrNoTask   = errors.New("update preparation task not found")
	ErrNoStage  = errors.New("update package preparation is unavailable")
	ErrNoSource = errors.New("online update check is unavailable")
)

type Runtime struct {
	Version    string `json:"version"`
	Commit     string `json:"commit"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Deployment string `json:"deployment"`
	Database   string `json:"database"`
	Media      string `json:"media"`
}

type Status struct {
	Runtime
	CheckAvailable   bool         `json:"check_available"`
	PrepareAvailable bool         `json:"prepare_available"`
	InstallAvailable bool         `json:"install_available"`
	InstallerReady   bool         `json:"installer_ready"`
	PrepareReason    string       `json:"prepare_reason,omitempty"`
	Prepared         *Offer       `json:"prepared,omitempty"`
	Task             *Task        `json:"task,omitempty"`
	Installation     *InstallTask `json:"installation,omitempty"`
}

type Offer struct {
	Manifest
	Digest          string `json:"digest,omitempty"`
	BundleSize      int64  `json:"bundle_size"`
	Compatible      bool   `json:"compatible"`
	Incompatibility string `json:"incompatibility,omitempty"`
}

type Task struct {
	ID        string    `json:"id"`
	Tag       string    `json:"tag,omitempty"`
	Channel   string    `json:"channel,omitempty"`
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty,omitzero"`
}

type Manager struct {
	runtime          Runtime
	keys             []ed25519.PublicKey
	source           releaseSource
	schema           func(context.Context) (int, error)
	cache            string
	dataDir          string
	reason           string
	installer        *installerClient
	cleanupThreshold int
	cacheSpace       func(*os.File, string) (cacheDiskSpace, error)

	mu     sync.Mutex
	task   Task
	cancel context.CancelFunc
}

func NewManager(info Runtime, cacheDir, dataDir string, schema func(context.Context) (int, error), cleanupThreshold ...int) *Manager {
	keys, err := ParsePublicKeys(releasePublicKeys)
	m := &Manager{runtime: info, keys: keys, source: githubSource(), schema: schema, dataDir: dataDir}
	if len(cleanupThreshold) > 0 {
		m.cleanupThreshold = cleanupThreshold[0]
	}
	switch {
	case err != nil || len(keys) == 0:
		m.reason = "this build has no trusted release key"
	case !supportedPlatform(info.OS, info.Arch):
		m.reason = "preparation requires Linux amd64 or arm64"
	case info.Deployment != "systemd":
		m.reason = "preparation requires an opted-in systemd deployment"
	case info.Database != "sqlite" || info.Media != "embedded":
		m.reason = "preparation requires local SQLite and the embedded media engine"
	default:
		m.cache, m.reason = privateCache(cacheDir, dataDir)
	}
	return m
}

func supportedPlatform(os, arch string) bool {
	return os == "linux" && (arch == "amd64" || arch == "arm64")
}

func privateCache(cacheDir, dataDir string) (string, string) {
	if !filepath.IsAbs(cacheDir) {
		return "", "configure an absolute update cache directory"
	}
	cache, err := filepath.EvalSymlinks(cacheDir)
	if err != nil {
		return "", "update cache directory is unavailable"
	}
	data, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return "", "could not verify the separation of update cache and recordings"
	}
	data, err = filepath.Abs(data)
	if err != nil || within(data, cache) || within(cache, data) {
		return "", "update cache must be separate from the recording storage directory"
	}
	info, err := os.Stat(cache)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || !ownsCache(info) {
		return "", "update cache directory must belong to the service user and have permissions 0700"
	}
	return cache, ""
}

func within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (m *Manager) Status(ctx context.Context) Status {
	status := Status{
		Runtime: m.runtime, CheckAvailable: len(m.keys) != 0,
		PrepareAvailable: m.cache != "", PrepareReason: m.reason,
	}
	m.mu.Lock()
	if m.task.ID != "" {
		task := m.task
		status.Task = &task
	}
	m.mu.Unlock()

	status.Prepared = m.preparedOffer(ctx)
	if m.installer != nil {
		installer, err := m.installer.status(ctx)
		if err == nil {
			status.InstallerReady = true
			status.InstallAvailable = installer.Available && m.cache != ""
			status.Installation = installer.Job
		}
	}
	return status
}

func (m *Manager) preparedOffer(ctx context.Context) *Offer {
	if m.cache == "" {
		return nil
	}
	file, err := os.Open(filepath.Join(m.cache, stagedBundle))
	if err != nil {
		return nil
	}
	defer file.Close()
	encoded, err := readManifest(file)
	if err != nil {
		return nil
	}
	manifest, err := VerifyManifest(encoded, m.keys)
	if err != nil {
		return nil
	}
	offer := m.offer(ctx, encoded, manifest)
	if info, err := file.Stat(); err == nil && info.Mode().IsRegular() && info.Size() == offer.BundleSize {
		return &offer
	}
	return nil
}

func (m *Manager) offer(ctx context.Context, encoded []byte, manifest Manifest) Offer {
	artifact, ok := manifest.ArtifactFor(m.runtime.OS, m.runtime.Arch)
	offer := Offer{Manifest: manifest}
	if ok {
		offer.Digest = artifact.SHA256
		offer.BundleSize = BundleByteSize(len(encoded), artifact.Size)
	}
	switch {
	case !ok:
		offer.Incompatibility = "release has no bundle for this platform"
	default:
		offer.Incompatibility = m.compatibility(ctx, manifest)
	}
	offer.Compatible = offer.Incompatibility == ""
	return offer
}

func (m *Manager) compatibility(ctx context.Context, manifest Manifest) string {
	running, err := normalizeVersion(m.runtime.Version)
	target, _ := normalizeVersion(manifest.Tag)
	minimum, _ := normalizeVersion(manifest.MinimumSource)
	switch {
	case err != nil:
		return "running version is not a valid release version"
	case semver.Compare(running, target) >= 0:
		return "target must be newer than the running version"
	case semver.Compare(running, minimum) < 0 || semver.Major(running) != semver.Major(target):
		return "running version is outside the signed source range"
	case manifest.MinimumUpdater > UpdaterProtocol:
		return "release requires a newer updater protocol"
	case m.runtime.Database != "sqlite" || m.runtime.Media != "embedded":
		return "release preparation requires local SQLite and the embedded media engine"
	case manifest.SourceSchema != manifest.TargetSchema || m.schema == nil:
		return "release requires an unsupported database schema transition"
	}
	schema, err := m.schema(ctx)
	if err != nil || schema != manifest.SourceSchema {
		return "running database does not match the signed source schema"
	}
	return ""
}

func (m *Manager) Check(ctx context.Context, channel, tag string) (*Offer, error) {
	if len(m.keys) == 0 {
		return nil, ErrNoSource
	}
	encoded, manifest, err := m.source.find(ctx, m.keys, channel, tag)
	if err != nil || encoded == nil {
		return nil, err
	}
	if tag == "" {
		running, err := normalizeVersion(m.runtime.Version)
		target, _ := normalizeVersion(manifest.Tag)
		if err == nil && semver.Compare(running, target) >= 0 {
			return nil, nil
		}
	}
	offer := m.offer(ctx, encoded, manifest)
	return &offer, nil
}

func (m *Manager) begin(ctx context.Context, actor, tag, channel, state string) (context.Context, Task, error) {
	if m.cache == "" {
		return nil, Task{}, ErrNoStage
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return nil, Task{}, ErrBusy
	}
	ctx, m.cancel = context.WithTimeout(ctx, 4*time.Minute)
	m.task = Task{ID: rand.Text(), Tag: tag, Channel: channel, State: state, StartedAt: time.Now().UTC()}
	slog.Info("update package preparation started", "task", m.task.ID, "actor", actor,
		"source_version", m.runtime.Version, "target_version", tag, "channel", channel, "state", state)
	return ctx, m.task, nil
}

func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.task.ID != id || m.cancel == nil || m.task.State == "committing" {
		return ErrNoTask
	}
	m.cancel()
	return nil
}

func (m *Manager) finish(ctx context.Context, actor string, manifest Manifest, err error) Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	canceled := errors.Is(ctx.Err(), context.Canceled)
	m.cancel()
	m.cancel = nil
	m.task.EndedAt = time.Now().UTC()
	if manifest.Tag != "" {
		m.task.Tag, m.task.Channel = manifest.Tag, manifest.Channel
	}
	switch {
	case err == nil:
		m.task.State = "prepared"
	case canceled:
		m.task.State = "canceled"
	default:
		m.task.State, m.task.Error = "failed", err.Error()
	}
	slog.Info("update package preparation finished", "task", m.task.ID, "actor", actor,
		"source_version", m.runtime.Version, "target_version", m.task.Tag, "channel", m.task.Channel,
		"state", m.task.State, "elapsed", m.task.EndedAt.Sub(m.task.StartedAt), "error", m.task.Error)
	return m.task
}

func (m *Manager) Download(actor, channel, tag string) (Task, error) {
	if _, err := normalizeVersion(tag); err != nil {
		return Task{}, err
	}
	if channel != "stable" && channel != "prerelease" {
		return Task{}, errors.New("unknown release channel")
	}
	ctx, task, err := m.begin(context.Background(), actor, tag, channel, "downloading")
	if err != nil {
		return Task{}, err
	}
	go func() {
		manifest, err := m.download(ctx, channel, tag)
		m.finish(ctx, actor, manifest, err)
	}()
	return task, nil
}

func (m *Manager) download(ctx context.Context, channel, tag string) (Manifest, error) {
	encoded, manifest, err := m.source.find(ctx, m.keys, channel, tag)
	if err != nil {
		return Manifest{}, err
	}
	offer := m.offer(ctx, encoded, manifest)
	if !offer.Compatible {
		return manifest, errors.New(offer.Incompatibility)
	}
	artifact, _ := manifest.ArtifactFor(m.runtime.OS, m.runtime.Arch)
	body, err := m.source.download(ctx, artifact)
	if err != nil {
		return manifest, err
	}
	defer body.Close()
	return m.prepare(ctx, body, encoded)
}

func (m *Manager) Import(ctx context.Context, actor string, body io.Reader) (Task, error) {
	ctx, _, err := m.begin(ctx, actor, "", "", "uploading")
	if err != nil {
		return Task{}, err
	}
	manifest, err := m.prepare(ctx, body, nil)
	return m.finish(ctx, actor, manifest, err), err
}

func (m *Manager) prepare(ctx context.Context, body io.Reader, expected []byte) (Manifest, error) {
	encoded, err := readManifest(body)
	if err != nil {
		return Manifest{}, err
	}
	if expected != nil && !bytes.Equal(encoded, expected) {
		return Manifest{}, errors.New("bundle does not match the checked release")
	}
	manifest, err := VerifyManifest(encoded, m.keys)
	if err != nil {
		return Manifest{}, err
	}
	offer := m.offer(ctx, encoded, manifest)
	if !offer.Compatible {
		return manifest, errors.New(offer.Incompatibility)
	}
	artifact, _ := manifest.ArtifactFor(m.runtime.OS, m.runtime.Arch)
	return manifest, m.storeBundle(ctx, body, encoded, artifact)
}

type cacheDiskSpace struct {
	cache, recordings fsusage.Space
}

func (m *Manager) checkCacheSpace(dir *os.File, required uint64) error {
	measure := m.cacheSpace
	if measure == nil {
		measure = measureCacheSpace
	}
	space, err := measure(dir, m.dataDir)
	if err != nil {
		return errors.New("could not measure update cache and recording disk space")
	}
	if extra := required % space.cache.BlockSize; extra != 0 {
		required += space.cache.BlockSize - extra
	}
	if space.cache.Available < required {
		return errors.New("insufficient free space in the update cache")
	}
	if space.cache.Pool == space.recordings.Pool {
		reserve := RecordingDiskReserve(space.recordings.Total, m.cleanupThreshold)
		if space.recordings.Available < required || space.recordings.Available-required < reserve {
			return errors.New("insufficient free space to protect recordings on the shared update cache disk")
		}
	}
	return nil
}

func (m *Manager) storeBundle(ctx context.Context, binaryFile io.Reader, encoded []byte, artifact Artifact) error {
	dir, err := LockCache(m.cache)
	if err != nil {
		return err
	}
	defer dir.Close()

	partial := filepath.Join(m.cache, ".pending.nvr-update.part")
	if err := os.Remove(partial); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("could not remove an interrupted update download")
	}
	required := uint64(BundleByteSize(len(encoded), artifact.Size))
	if err := m.checkCacheSpace(dir, required); err != nil {
		return err
	}
	stage, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("could not create a private update cache file")
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	if err := WriteBundle(stage, encoded, bytes.NewReader(nil)); err != nil {
		return errors.New("could not write the bundle header")
	}
	// Check for trailing data without writing past the signed size.
	signedBinary := io.TeeReader(io.LimitReader(binaryFile, artifact.Size), stage)
	size, digest, err := BinaryDigest(io.MultiReader(signedBinary, io.LimitReader(binaryFile, 1)), artifact.Arch)
	if err != nil {
		return err
	}
	if size != artifact.Size || digest != artifact.SHA256 {
		return errors.New("executable size or SHA-256 differs from the signed manifest")
	}
	if err := stage.Sync(); err != nil {
		return errors.New("could not synchronize the prepared bundle")
	}
	if err := stage.Close(); err != nil {
		return errors.New("could not close the prepared bundle")
	}
	m.mu.Lock()
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return err
	}
	m.task.State = "committing"
	m.mu.Unlock()
	if err := os.Rename(stage.Name(), filepath.Join(m.cache, stagedBundle)); err != nil {
		return errors.New("could not publish the prepared bundle")
	}
	if err := dir.Sync(); err != nil {
		return errors.New("could not synchronize the update cache directory")
	}
	return nil
}
