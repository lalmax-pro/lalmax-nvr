package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	installerReadTimeout   = 3 * time.Second
	installerActionTimeout = 90 * time.Second
	installerMaxResponse   = 32 << 10
)

var (
	ErrNoInstaller = errors.New("independent updater is unavailable")
	installerID    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// PackageRef identifies the selected platform binary in a signed release.
type PackageRef struct {
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
}

type InstallIdentity struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	SHA256  string `json:"sha256"`
	Schema  int    `json:"schema"`
}

type InstallPreflight struct {
	Source          InstallIdentity `json:"source"`
	Target          InstallIdentity `json:"target"`
	RequiredBytes   uint64          `json:"required_bytes"`
	StateFreeBytes  uint64          `json:"state_free_bytes"`
	BinaryFreeBytes uint64          `json:"binary_free_bytes"`
	DataFreeBytes   uint64          `json:"data_free_bytes"`
}

// InstallTask deliberately excludes the updater's private recovery metadata.
type InstallTask struct {
	ID string `json:"id"`
	PackageRef
	Actor      string           `json:"actor,omitempty"`
	Channel    string           `json:"channel"`
	State      string           `json:"state"`
	Error      string           `json:"error,omitempty"`
	Warning    string           `json:"warning,omitempty"`
	Source     *InstallIdentity `json:"source,omitempty"`
	Target     *InstallIdentity `json:"target,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
	UpdatedAt  time.Time        `json:"updated_at"`
	FinishedAt *time.Time       `json:"finished_at,omitempty"`
	ElapsedMS  int64            `json:"elapsed_ms,omitempty"`
	Recovered  int              `json:"recovered_recordings,omitempty"`
	Cancelable bool             `json:"cancelable"`
}

type installerStatus struct {
	Protocol  int          `json:"protocol"`
	Available bool         `json:"available"`
	Job       *InstallTask `json:"job"`
}

// InstallerError carries a public error returned by the local updater.
type InstallerError struct {
	Status int
	Text   string
}

func (e *InstallerError) Error() string {
	return e.Text
}

type installerClient struct {
	http *http.Client
}

// SetInstaller configures a fixed operator-provided local socket at startup.
func (m *Manager) SetInstaller(socket string) {
	if !supportedPlatform(m.runtime.OS, m.runtime.Arch) || m.runtime.Deployment != "systemd" {
		return
	}
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || len(socket) > 103 {
		return
	}
	m.installer = &installerClient{http: &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialInstaller(ctx, socket)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (m *Manager) Preflight(ctx context.Context, ref PackageRef) (InstallPreflight, error) {
	var result InstallPreflight
	if err := m.validateInstall(ctx, ref); err != nil {
		return result, err
	}
	err := m.installer.call(ctx, installerActionTimeout, http.MethodPost, "/v1/preflight", ref, &result)
	if err == nil && (result.Target.Version != ref.Tag || result.Target.SHA256 != ref.Digest) {
		err = ErrNoInstaller
	}
	return result, err
}

func (m *Manager) Install(ctx context.Context, ref PackageRef, actor string) (InstallTask, error) {
	if err := m.validateInstall(ctx, ref); err != nil {
		return InstallTask{}, err
	}
	input := struct {
		PackageRef
		Actor string `json:"actor"`
	}{PackageRef: ref, Actor: actor}
	task, err := m.installer.task(ctx, installerActionTimeout, http.MethodPost, "/v1/install", input)
	if err == nil && task.PackageRef != ref {
		err = ErrNoInstaller
	}
	return task, err
}

func (m *Manager) InstallTask(ctx context.Context, id string) (InstallTask, error) {
	if m.installer == nil {
		return InstallTask{}, ErrNoInstaller
	}
	if !installerID.MatchString(id) {
		return InstallTask{}, ErrNoTask
	}
	task, err := m.installer.task(ctx, installerReadTimeout, http.MethodGet, "/v1/tasks/"+id, nil)
	if err == nil && task.ID != id {
		err = ErrNoInstaller
	}
	return task, err
}

func (m *Manager) CancelInstall(ctx context.Context, id string) (InstallTask, error) {
	if m.installer == nil {
		return InstallTask{}, ErrNoInstaller
	}
	if !installerID.MatchString(id) {
		return InstallTask{}, ErrNoTask
	}
	task, err := m.installer.task(ctx, installerReadTimeout, http.MethodPost, "/v1/tasks/"+id+"/cancel", nil)
	if err == nil && task.ID != id {
		err = ErrNoInstaller
	}
	return task, err
}

func (m *Manager) validateInstall(ctx context.Context, ref PackageRef) error {
	if !validPackageRef(ref) {
		return &InstallerError{http.StatusBadRequest, "select a prepared update version and binary digest"}
	}
	if m.installer == nil {
		return ErrNoInstaller
	}
	prepared := m.preparedOffer(ctx)
	if prepared == nil || prepared.Tag != ref.Tag || prepared.Digest != ref.Digest {
		return &InstallerError{http.StatusConflict, "the prepared upgrade package changed"}
	}
	if !prepared.Compatible {
		return &InstallerError{http.StatusConflict, prepared.Incompatibility}
	}
	return nil
}

func validPackageRef(ref PackageRef) bool {
	_, err := normalizeVersion(ref.Tag)
	return err == nil && hexString(ref.Digest, sha256.Size)
}

func (client *installerClient) status(ctx context.Context) (installerStatus, error) {
	var status installerStatus
	err := client.call(ctx, installerReadTimeout, http.MethodGet, "/v1/status", nil, &status)
	if err != nil {
		return status, err
	}
	if status.Protocol != UpdaterProtocol || (status.Job != nil && !status.Job.valid()) {
		return installerStatus{}, ErrNoInstaller
	}
	return status, nil
}

func (client *installerClient) task(ctx context.Context, timeout time.Duration, method, path string, payload any) (InstallTask, error) {
	var task InstallTask
	err := client.call(ctx, timeout, method, path, payload, &task)
	if err == nil && !task.valid() {
		err = ErrNoInstaller
	}
	return task, err
}

func (task *InstallTask) valid() bool {
	if !installerID.MatchString(task.ID) || !validPackageRef(task.PackageRef) {
		return false
	}
	task.Cancelable = task.State == "queued" || task.State == "preflight"
	task.Channel = "stable"
	if strings.Contains(task.Tag, "-") {
		task.Channel = "prerelease"
	}
	if task.FinishedAt != nil && !task.CreatedAt.IsZero() && task.FinishedAt.After(task.CreatedAt) {
		task.ElapsedMS = task.FinishedAt.Sub(task.CreatedAt).Milliseconds()
	}
	switch task.State {
	case "queued", "preflight", "stopping", "backing_up", "switching", "starting", "validating", "committing",
		"succeeded", "rolling_back", "rollback_starting", "rolled_back", "failed", "canceled", "recovery_required":
		return true
	}
	return false
}

func (client *installerClient) call(ctx context.Context, timeout time.Duration, method, path string, payload, result any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return ErrNoInstaller
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://updater.local"+path, body)
	if err != nil {
		return ErrNoInstaller
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.http.Do(req)
	if err != nil {
		return ErrNoInstaller
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, installerMaxResponse+1))
	if err != nil || len(data) > installerMaxResponse {
		return ErrNoInstaller
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		if json.Unmarshal(data, result) != nil {
			return ErrNoInstaller
		}
		return nil
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict:
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &problem) != nil || problem.Error == "" || len(problem.Error) > 1024 {
			return ErrNoInstaller
		}
		return &InstallerError{Status: resp.StatusCode, Text: problem.Error}
	default:
		return ErrNoInstaller
	}
}
