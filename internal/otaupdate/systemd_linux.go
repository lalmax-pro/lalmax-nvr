package otaupdate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/otaprobe"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"golang.org/x/sys/unix"
)

const (
	probeLimit = 1 << 20
	stopLimit  = 60 * time.Second
	startLimit = 110 * time.Second
)

type unitState struct {
	pid        int
	invocation string
	control    string
	active     string
	result     string
	exitCode   string
	exitStatus string
	restarts   string
}

type shutdownChallenge struct {
	request    otaprobe.StopRequest
	preparedAt time.Time
}

// LinuxService controls only the fixed systemd unit from LinuxConfig.
type LinuxService struct {
	cfg       LinuxConfig
	run       func(context.Context, ...string) ([]byte, error)
	bus       func(context.Context, ...string) ([]byte, error)
	mu        sync.Mutex
	challenge shutdownChallenge
	started   unitState

	// Unit identity is checked every time. Reuse its digest only while the
	// same invocation still executes the same immutable installed inode.
	hashed unitState
	inode  os.FileInfo
	digest string
}

func NewLinuxService(cfg LinuxConfig) *LinuxService {
	return &LinuxService{cfg: cfg, run: runSystemctl, bus: runBusctl}
}

func runSystemctl(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", append([]string{"--system", "--no-pager", "--no-ask-password"}, args...)...)
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl %s failed: %w", args[0], err)
	}
	return out, nil
}

func (s *LinuxService) snapshot(ctx context.Context) (unitState, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	props, err := s.unitProperties(ctx, s.cfg.Unit, "LoadState,User,MainPID,InvocationID,ControlGroup,ActiveState,KillMode,Result,ExecMainCode,ExecMainStatus,NRestarts")
	if err != nil {
		return unitState{}, err
	}
	if props["LoadState"] != "loaded" {
		return unitState{}, errors.New("the configured NVR systemd unit is not loaded")
	}
	if props["User"] != s.cfg.AppUser {
		return unitState{}, errors.New("the NVR unit does not use the configured dedicated account")
	}
	if props["KillMode"] != "mixed" && props["KillMode"] != "control-group" {
		return unitState{}, errors.New("the NVR unit must terminate its entire control group")
	}
	pid, err := strconv.Atoi(props["MainPID"])
	if err != nil || pid < 0 {
		return unitState{}, errors.New("systemd returned an invalid NVR process ID")
	}
	return unitState{
		pid: pid, invocation: props["InvocationID"],
		control: props["ControlGroup"], active: props["ActiveState"],
		result: props["Result"], exitCode: props["ExecMainCode"], exitStatus: props["ExecMainStatus"],
		restarts: props["NRestarts"],
	}, nil
}

func (u unitState) up() bool {
	return u.active == "active" && u.pid > 0 && validInvocation(u.invocation)
}

func (u unitState) down() bool {
	return u.pid == 0 && (u.active == "inactive" || u.active == "failed")
}

func validInvocation(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id || strings.Trim(id, "0") == "" {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *LinuxService) Inspect(ctx context.Context) (Instance, error) {
	return s.inspectSource(ctx, true)
}

// InspectServing verifies the original process without requiring the upgrade
// decoder or boot recovery units. Those gates apply only to an installation.
func (s *LinuxService) InspectServing(ctx context.Context) (Instance, error) {
	return s.inspectSource(ctx, false)
}

func (s *LinuxService) inspectSource(ctx context.Context, forInstall bool) (Instance, error) {
	u, err := s.snapshot(ctx)
	if err != nil {
		return Instance{}, err
	}
	status, err := s.inspectApp(ctx, u)
	if err != nil {
		return Instance{}, err
	}
	if forInstall && status.DatabaseTransition {
		return Instance{}, fmt.Errorf("%w: database migration prevents an application update", ErrInvalid)
	}
	if forInstall && !status.MediaProbeReady {
		return Instance{}, fmt.Errorf("%w: the recording decoder is not ready", ErrInvalid)
	}
	if status.Trial || status.Maintenance || (!status.DatabaseTransition && (!status.Ready || !status.StorageWritable)) {
		return Instance{}, errors.New("the running NVR is not ready for an update")
	}
	if forInstall {
		if err := s.verifyInstallUnits(ctx); err != nil {
			slog.Warn("systemd OTA boot recovery verification failed", "error", err)
			return Instance{}, fmt.Errorf("%w: systemd OTA boot recovery verification failed", ErrInvalid)
		}
	}
	digest, err := s.processDigest(ctx, u)
	if err != nil {
		return Instance{}, err
	}
	return Instance{
		Identity: Identity{Version: status.Version, Commit: status.Commit, SHA256: digest, Schema: status.Schema},
		PID:      u.pid, InvocationID: status.InvocationID, Config: status.Config, DataDir: status.DataDir,
		Database: status.Database, Media: status.Media, MediaConfig: status.MediaConfig,
		EncryptionKey: status.EncryptionKey, databaseTransition: status.DatabaseTransition,
	}, nil
}

func (s *LinuxService) inspectApp(ctx context.Context, u unitState) (otaprobe.Status, error) {
	if !u.up() {
		return otaprobe.Status{}, errors.New("the NVR unit is not running")
	}
	var status otaprobe.Status
	if err := s.probe(ctx, u, http.MethodGet, "/v1/inspect", nil, &status); err != nil {
		return otaprobe.Status{}, err
	}
	if status.InvocationID != u.invocation || status.PID != u.pid {
		return otaprobe.Status{}, errors.New("the NVR probe identity does not match the systemd unit")
	}
	return status, nil
}

func (s *LinuxService) processDigest(ctx context.Context, u unitState) (string, error) {
	procPath := filepath.Join("/proc", strconv.Itoa(u.pid), "exe")
	f, err := os.Open(procPath)
	if err != nil {
		return "", errors.New("cannot read the executable of the managed NVR process")
	}
	defer f.Close()
	running, err := f.Stat()
	if err != nil {
		return "", err
	}
	installed, err := os.Lstat(s.cfg.Executable)
	if err != nil {
		return "", err
	}
	if !installed.Mode().IsRegular() || !rootControlled(installed) || !os.SameFile(running, installed) {
		return "", errors.New("the running process does not use the protected NVR executable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hashed.pid == u.pid && s.hashed.invocation == u.invocation && s.inode != nil &&
		os.SameFile(s.inode, installed) && s.inode.Size() == installed.Size() && s.inode.ModTime() == installed.ModTime() {
		return s.digest, nil
	}
	if running.Size() < 1 || running.Size() > upgrade.MaxBinarySize {
		return "", errors.New("the running NVR executable has an invalid size")
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, f}, upgrade.MaxBinarySize+1))
	if err != nil {
		return "", err
	}
	if n != running.Size() {
		return "", errors.New("the NVR executable changed during verification")
	}
	s.hashed, s.inode, s.digest = u, installed, hex.EncodeToString(hash.Sum(nil))
	return s.digest, nil
}

func (s *LinuxService) PrepareStop(ctx context.Context, instance Instance) (Baseline, error) {
	u, err := s.snapshot(ctx)
	if err != nil {
		return Baseline{}, err
	}
	if !u.up() || u.invocation != instance.InvocationID || u.pid != instance.PID {
		return Baseline{}, errors.New("the source NVR process changed before maintenance")
	}
	request := otaprobe.StopRequest{TaskID: rand.Text(), InvocationID: instance.InvocationID}
	s.mu.Lock()
	s.challenge = shutdownChallenge{request: request, preparedAt: time.Now()}
	s.mu.Unlock()
	var reply otaprobe.Baseline
	if err := s.probe(ctx, u, http.MethodPost, "/v1/prepare-stop", request, &reply); err != nil {
		return Baseline{}, err
	}
	return recordingBaseline(reply, instance.InvocationID)
}

func recordingBaseline(reply otaprobe.Baseline, invocationID string) (Baseline, error) {
	if reply.CapturedAt.IsZero() || len(reply.Streams) > 4096 {
		return Baseline{}, errors.New("the NVR returned an invalid recording baseline")
	}
	baseline := Baseline{CapturedAt: reply.CapturedAt, InvocationID: invocationID}
	seen := make(map[string]bool, len(reply.Streams))
	for _, rec := range reply.Streams {
		if rec.StreamID == "" || seen[rec.StreamID] || rec.EndedAt.IsZero() || rec.SegmentSeconds < 1 ||
			(rec.RecordingID == "" && !rec.EndedAt.Equal(reply.CapturedAt)) {
			return Baseline{}, errors.New("the NVR returned an invalid recording baseline entry")
		}
		seen[rec.StreamID] = true
		baseline.Streams = append(baseline.Streams, Recording{
			StreamID: rec.StreamID, RecordingID: rec.RecordingID,
			EndedAt: rec.EndedAt, SegmentSeconds: rec.SegmentSeconds,
		})
	}
	return baseline, nil
}

func (s *LinuxService) Stop(ctx context.Context, instance Instance, graceful bool) error {
	u, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	if u.down() {
		if graceful {
			return errors.New("the source NVR exited before the updater stopped it")
		}
		return ensureEmptyGroup(u.control)
	}
	if instance.InvocationID != "" && (instance.InvocationID != u.invocation || instance.PID != u.pid) {
		return errors.New("the NVR execution changed before it could be stopped")
	}
	if u.control == "" && (graceful || u.pid > 0) {
		return errors.New("systemd did not report the running unit's control group")
	}
	s.mu.Lock()
	challenge := s.challenge
	s.mu.Unlock()
	if graceful && challenge.request.InvocationID != u.invocation {
		return errors.New("no matching shutdown attestation was established")
	}
	stopCtx, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()
	if _, err := s.run(stopCtx, "stop", "--", s.cfg.Unit); err != nil {
		return err
	}
	after, err := s.snapshot(stopCtx)
	if err != nil {
		return err
	}
	if !after.down() {
		return errors.New("systemd has not stopped the NVR unit")
	}
	if err := ensureEmptyGroup(u.control); err != nil {
		return err
	}
	if after.control != u.control {
		if err := ensureEmptyGroup(after.control); err != nil {
			return err
		}
	}
	if graceful {
		if after.result != "success" || after.exitCode != "1" || after.exitStatus != "0" {
			return errors.New("systemd reported an unclean NVR shutdown")
		}
		if err := s.verifyShutdownReceipt(challenge, u); err != nil {
			return err
		}
	}
	return nil
}

// ConfirmStopped guards system-boot and operator recovery before either may
// open or replace the business database.
func (s *LinuxService) ConfirmStopped(ctx context.Context) error {
	u, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	if !u.down() {
		return errors.New("stop the managed NVR unit before restoring its files")
	}
	return ensureEmptyGroup(u.control)
}

func (s *LinuxService) verifyShutdownReceipt(challenge shutdownChallenge, u unitState) error {
	dir, err := unix.Open(s.cfg.CacheDir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("cannot open the protected NVR cache to verify clean shutdown")
	}
	defer unix.Close(dir)
	fd, err := unix.Openat(dir, otaprobe.ShutdownReceipt, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("the NVR did not publish a shutdown receipt")
	}
	file := os.NewFile(uintptr(fd), "shutdown receipt")
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !fileOwner(info, s.cfg.appUID) {
		return errors.New("the NVR shutdown receipt has invalid permissions")
	}
	var receipt otaprobe.Receipt
	if err := decodeProbeJSON(file, &receipt, 4096); err != nil {
		return errors.New("the NVR shutdown receipt is malformed")
	}
	if receipt.TaskID != challenge.request.TaskID || receipt.InvocationID != u.invocation ||
		receipt.PID != u.pid || receipt.CompletedAt.Before(challenge.preparedAt) || receipt.CompletedAt.After(time.Now()) {
		return errors.New("the NVR shutdown receipt does not match the stopped invocation")
	}
	return nil
}

// Refuse to proceed if the source's cgroup still contains any process, even
// after systemd reports MainPID=0. Removed groups are equivalent to empty.
func ensureEmptyGroup(group string) error {
	if group == "" {
		return nil
	}
	if !cleanAbsolute(group) {
		return errors.New("systemd reported an invalid control group")
	}
	for _, root := range []string{"/sys/fs/cgroup", "/sys/fs/cgroup/systemd", "/sys/fs/cgroup/unified"} {
		if err := checkGroup(filepath.Join(root, strings.TrimPrefix(group, "/"))); err != nil {
			return err
		}
	}
	return nil
}

func checkGroup(path string) error {
	events, err := os.ReadFile(filepath.Join(path, "cgroup.events"))
	if err == nil {
		for _, line := range strings.Split(string(events), "\n") {
			switch strings.TrimSpace(line) {
			case "populated 0":
				return nil
			case "populated 1":
				return errors.New("the NVR control group still contains processes")
			}
		}
		return errors.New("the NVR control group returned an invalid populated state")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return filepath.WalkDir(path, func(child string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Name() != "cgroup.procs" {
			return nil
		}
		data, err := os.ReadFile(child)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(data)) > 0 {
			return errors.New("the NVR control group still contains processes")
		}
		return nil
	})
}

func (s *LinuxService) Start(ctx context.Context) error {
	startCtx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	before, err := s.snapshot(startCtx)
	if err != nil {
		return err
	}
	if before.up() {
		// After boot recovery the restored source may have already been started
		// by systemd. Observe still verifies this process's complete identity.
		s.mu.Lock()
		s.started = before
		s.mu.Unlock()
		return nil
	}
	if !before.down() && before.active != "activating" {
		return errors.New("the NVR unit is not ready to start")
	}
	if _, err := s.run(startCtx, "start", "--", s.cfg.Unit); err != nil {
		return err
	}
	after, err := s.snapshot(startCtx)
	if err != nil {
		return err
	}
	if !after.up() {
		return errors.New("systemd did not report a running NVR invocation")
	}
	s.mu.Lock()
	s.started = after
	s.mu.Unlock()
	return nil
}

func (s *LinuxService) Observe(ctx context.Context, expected Identity, baseline Baseline, trial bool) error {
	return s.observe(ctx, expected, baseline, trial, s.processDigest)
}

func (s *LinuxService) observe(ctx context.Context, expected Identity, baseline Baseline, trial bool,
	executableDigest func(context.Context, unitState) (string, error)) error {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	deadline := 60*time.Second + s.cfg.observationWindow()
	for _, stream := range baseline.Streams {
		window := 60*time.Second + 2*time.Duration(stream.SegmentSeconds)*time.Second + s.cfg.observationWindow()
		if window > deadline {
			deadline = window
		}
	}
	deadline = min(deadline, time.Hour+3*time.Minute)
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var healthySince time.Time
	var recordingsVerified bool
	var lastErr error
	timedOut := func() error {
		if lastErr != nil {
			return fmt.Errorf("NVR verification timed out: %w", lastErr)
		}
		return fmt.Errorf("NVR verification did not complete: %w", ctx.Err())
	}
	for {
		u, err := s.snapshot(ctx)
		if ctx.Err() != nil {
			return timedOut()
		}
		if err != nil {
			lastErr = err
			healthySince = time.Time{}
			recordingsVerified = false
		} else {
			if !u.up() || u.invocation != started.invocation || u.pid != started.pid ||
				u.restarts != started.restarts || u.invocation == baseline.InvocationID {
				return errors.New("the new NVR invocation exited or restarted before verification completed")
			}
			status, err := s.inspectApp(ctx, u)
			if ctx.Err() != nil {
				return timedOut()
			}
			if err == nil && (!status.Ready || !status.StorageWritable || !status.MediaProbeReady) {
				err = errors.New("the NVR did not pass readiness, storage and media checks")
			}
			if err != nil {
				lastErr = err
				healthySince = time.Time{}
				recordingsVerified = false
			} else {
				if !s.matchesExpected(status, expected, trial) {
					return errors.New("the running NVR version, database, configuration, or trial mode is unexpected")
				}
				digest, err := executableDigest(ctx, u)
				if ctx.Err() != nil {
					return timedOut()
				}
				if err != nil {
					return err
				}
				if digest != expected.SHA256 {
					return errors.New("the running NVR executable digest does not match the update")
				}
				if healthySince.IsZero() {
					healthySince = time.Now()
				}
				if time.Since(healthySince) >= s.cfg.observationWindow() {
					if len(baseline.Streams) == 0 || recordingsVerified {
						return nil
					}
					recordingErr := s.observeRecordings(ctx, u, baseline, status.StartedAt, trial)
					if ctx.Err() != nil {
						return timedOut()
					}
					if recordingErr == nil {
						// Decoding many streams can take time. Recheck the invocation
						// and readiness before treating that evidence as success.
						recordingsVerified = true
						lastErr = nil
						continue
					}
					lastErr = recordingErr
				} else {
					lastErr = nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return timedOut()
		case <-ticker.C:
		}
	}
}

func (s *LinuxService) matchesExpected(status otaprobe.Status, expected Identity, trial bool) bool {
	mediaConfig := s.cfg.MediaConfig
	if mediaConfig == "" {
		mediaConfig = filepath.Join(s.cfg.DataDir, "config/lalmax.conf.json")
	}
	return status.Version == expected.Version && status.Commit == expected.Commit && status.Schema == expected.Schema &&
		status.Database == "sqlite" && status.Media == "embedded" &&
		(status.Config == s.cfg.Config || status.Config == filepath.Join(s.cfg.DataDir, "lalmax-nvr.yaml")) &&
		status.DataDir == s.cfg.DataDir && status.MediaConfig == mediaConfig && status.EncryptionKey == s.cfg.EncryptionKey &&
		status.Trial == trial && !status.StartedAt.IsZero()
}

func (s *LinuxService) observeRecordings(ctx context.Context, u unitState, baseline Baseline, after time.Time, trial bool) error {
	byStream := make(map[string]otaprobe.Recording, len(baseline.Streams))
	skipped := make(map[string]bool)
	for start := 0; start < len(baseline.Streams); start += 8 {
		request := otaprobe.VerifyRequest{After: after}
		for _, rec := range baseline.Streams[start:min(start+8, len(baseline.Streams))] {
			request.Streams = append(request.Streams, otaprobe.Recording{
				StreamID: rec.StreamID, RecordingID: rec.RecordingID,
				EndedAt: rec.EndedAt, SegmentSeconds: rec.SegmentSeconds,
			})
		}
		var reply otaprobe.VerifyResult
		if err := s.probe(ctx, u, http.MethodPost, "/v1/verify-recordings", request, &reply); err != nil {
			return err
		}
		if len(reply.Pending) != 0 || len(reply.Recordings)+len(reply.Skipped) != len(request.Streams) {
			return errors.New("waiting for new decodable recording segments")
		}
		for _, rec := range reply.Recordings {
			byStream[rec.StreamID] = rec
		}
		for _, stream := range reply.Skipped {
			skipped[stream] = true
		}
	}
	if len(byStream)+len(skipped) != len(baseline.Streams) {
		return errors.New("the NVR returned inconsistent recording verification results")
	}
	for _, old := range baseline.Streams {
		rec, ok := byStream[old.StreamID]
		if skipped[old.StreamID] && !ok {
			continue
		}
		if !ok || skipped[old.StreamID] || rec.RecordingID == "" || rec.RecordingID == old.RecordingID ||
			!rec.EndedAt.After(old.EndedAt) || !rec.EndedAt.After(after) {
			return errors.New("the recorded media verification did not prove recovery for every source")
		}
		if !rec.StartedAt.IsZero() && (rec.StartedAt.Before(after) || rec.StartedAt.Before(old.EndedAt) ||
			!rec.EndedAt.After(rec.StartedAt)) {
			return errors.New("the verified recording has an inconsistent start time")
		}
	}
	for _, old := range baseline.Streams {
		rec, ok := byStream[old.StreamID]
		if !ok {
			continue
		}
		fields := []any{"stream_id", rec.StreamID, "invocation_id", u.invocation, "trial", trial,
			"segment_ended_at", rec.EndedAt}
		if !rec.StartedAt.IsZero() {
			fields = append(fields, "segment_started_at", rec.StartedAt)
		}
		if old.RecordingID == "" {
			slog.Info("first finalized recording verified after update", fields...)
			continue
		}
		fields = append(fields, "baseline_segment_ended_at", old.EndedAt, "segment_gap", rec.EndedAt.Sub(old.EndedAt))
		if !rec.StartedAt.IsZero() {
			fields = append(fields, "recording_gap", rec.StartedAt.Sub(old.EndedAt))
		}
		slog.Info("recording verified after update", fields...)
	}
	return nil
}

func (s *LinuxService) probe(ctx context.Context, u unitState, method, path string, request, reply any) error {
	timeout := 8 * time.Second
	if path == "/v1/prepare-stop" || path == "/v1/verify-recordings" {
		timeout = 70 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if request != nil {
		data, err := json.Marshal(request)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, method, "http://nvr-probe"+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		httpRequest.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, "unix", s.cfg.ProbeSocket)
				if err != nil {
					return nil, err
				}
				cred, err := peerCredential(conn)
				if err != nil || cred.Uid != s.cfg.appUID || int(cred.Pid) != u.pid {
					conn.Close()
					return nil, errors.New("the NVR private probe did not authenticate as the managed process")
				}
				return conn, nil
			},
		},
	}
	res, err := client.Do(httpRequest)
	if err != nil {
		return fmt.Errorf("the NVR private probe %s failed: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the NVR private probe %s returned HTTP %d", path, res.StatusCode)
	}
	if err := decodeProbeJSON(res.Body, reply, probeLimit); err != nil {
		return fmt.Errorf("the NVR private probe %s returned invalid data: %w", path, err)
	}
	return nil
}

func decodeProbeJSON(body io.Reader, v any, maxBytes int64) error {
	data, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > maxBytes {
		return errors.New("response exceeded the maximum size")
	}
	return json.Unmarshal(data, v)
}

var _ Service = (*LinuxService)(nil)
