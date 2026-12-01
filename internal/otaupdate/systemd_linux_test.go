package otaupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/otaprobe"
)

func fakeUnitProperties(active, invocation, pid, user, killMode string) []byte {
	return []byte(fmt.Sprintf("LoadState=loaded\nUser=%s\nMainPID=%s\nInvocationID=%s\nControlGroup=/system.slice/nvr.service\nActiveState=%s\nKillMode=%s\nResult=success\nExecMainCode=1\nExecMainStatus=0\nNRestarts=0\n",
		user, pid, invocation, active, killMode))
}

func TestLinuxServiceUsesOnlyConfiguredSystemdUnit(t *testing.T) {
	cfg := LinuxConfig{Unit: "nvr.service", AppUser: "nvr"}
	service := NewLinuxService(cfg)
	expected := strings.Repeat("a", 32)
	var started bool
	var commands []string
	service.run = func(_ context.Context, args ...string) ([]byte, error) {
		commands = append(commands, args[0])
		if args[len(args)-2] != "--" || args[len(args)-1] != cfg.Unit {
			t.Fatalf("systemctl arguments did not limit the command to %s: %q", cfg.Unit, args)
		}
		switch args[0] {
		case "show":
			if started {
				return fakeUnitProperties("active", expected, "42", "nvr", "mixed"), nil
			}
			return fakeUnitProperties("inactive", "", "0", "nvr", "mixed"), nil
		case "start":
			started = true
			return nil, nil
		default:
			t.Fatalf("unexpected systemctl command: %q", args[0])
			return nil, nil
		}
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(commands, []string{"show", "start", "show"}) ||
		service.started.invocation != expected || service.started.pid != 42 {
		t.Fatalf("start did not check the new unit invocation: %s %#v", commands, service.started)
	}
	service.run = func(_ context.Context, _ ...string) ([]byte, error) {
		return fakeUnitProperties("active", strings.Repeat("b", 32), "44", "nvr", "mixed"), nil
	}
	if err := service.Observe(context.Background(), Identity{}, Baseline{}, true); err == nil ||
		!strings.Contains(err.Error(), "restarted") {
		t.Fatalf("observation should reject a restarted invocation: %v", err)
	}
	service.run = func(_ context.Context, _ ...string) ([]byte, error) {
		props := fakeUnitProperties("active", expected, "42", "nvr", "mixed")
		return []byte(strings.ReplaceAll(string(props), "NRestarts=0", "NRestarts=2")), nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := service.Observe(ctx, Identity{}, Baseline{}, true); err == nil || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("observation should reject consecutive restart reports: %v", err)
	}

	service.run = func(_ context.Context, _ ...string) ([]byte, error) {
		return fakeUnitProperties("active", expected, "42", "other", "mixed"), nil
	}
	if _, err := service.snapshot(context.Background()); err == nil {
		t.Fatal("snapshot should reject an unexpected unit account")
	}
}

func TestInspectServingBypassesOnlyInstallGates(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "nvr-ota-serving-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "probe.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	invocation := strings.Repeat("a", 32)
	pid := os.Getpid()
	var decoderReady, maintenance, databaseTransition atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/inspect" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(otaprobe.Status{
			InvocationID: invocation, PID: pid,
			Ready: !databaseTransition.Load(), StorageWritable: !databaseTransition.Load(),
			MediaProbeReady: decoderReady.Load(), Maintenance: maintenance.Load(),
			DatabaseTransition: databaseTransition.Load(),
		})
	})}
	t.Cleanup(func() {
		_ = listener.Close()
		_ = server.Close()
	})
	go func() { _ = server.Serve(listener) }()

	// Missing executable is an identity-check sentinel that does not require
	// the test binary to be installed as a root-owned NVR executable.
	service := NewLinuxService(LinuxConfig{Unit: "nvr.service", AppUser: "nvr", ProbeSocket: socket,
		Executable: filepath.Join(dir, "missing-executable"), appUID: uint32(os.Geteuid())})
	service.run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "show" && strings.Contains(args[1], "MainPID") {
			return fakeUnitProperties("active", invocation, fmt.Sprint(pid), "nvr", "mixed"), nil
		}
		return nil, errors.New("the boot gate is unavailable")
	}
	ctx := t.Context()
	if _, err := service.Inspect(ctx); err == nil || !strings.Contains(err.Error(), "recording decoder") {
		t.Fatalf("preflight should still reject a missing decoder: %v", err)
	}
	if _, err := service.InspectServing(ctx); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("serving inspection should bypass install gates and verify executable identity: %v", err)
	}
	decoderReady.Store(true)
	if _, err := service.Inspect(ctx); err == nil || !strings.Contains(err.Error(), "boot recovery verification") {
		t.Fatalf("preflight should still reject failed boot verification: %v", err)
	}
	maintenance.Store(true)
	if _, err := service.InspectServing(ctx); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("serving inspection should reject source maintenance: %v", err)
	}

	maintenance.Store(false)
	databaseTransition.Store(true)
	if _, err := service.Inspect(ctx); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "database migration") {
		t.Fatalf("preflight should reject a database transition: %v", err)
	}
	if _, err := service.InspectServing(ctx); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("before stop a migrating source still requires executable identity verification: %v", err)
	}
	maintenance.Store(true)
	if _, err := service.InspectServing(ctx); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("database transition must not bypass the maintenance check: %v", err)
	}
}

func TestLinuxObservationRechecksAfterRecordingVerification(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "nvr-ota-observe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	for _, tc := range []struct {
		name      string
		wantError string
	}{
		{name: "healthy"},
		{name: "legacy-without-start-time"},
		{name: "invalid-recording-start", wantError: "the verified recording has an inconsistent start time"},
		{name: "storage-lost", wantError: "did not pass readiness, storage and media checks"},
		{name: "unit-exited", wantError: "exited or restarted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const invocation = "11111111111111111111111111111111"
			const sourceInvocation = "22222222222222222222222222222222"
			pid := os.Getpid()
			startedAt := time.Now().UTC().Add(-2 * time.Second)
			recordingStart := startedAt.Add(250 * time.Millisecond)
			switch tc.name {
			case "legacy-without-start-time":
				recordingStart = time.Time{}
			case "invalid-recording-start":
				recordingStart = startedAt.Add(-250 * time.Millisecond)
			}
			logFile, err := os.Create(filepath.Join(dir, tc.name+".log"))
			if err != nil {
				t.Fatal(err)
			}
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(logFile, nil)))
			t.Cleanup(func() {
				slog.SetDefault(previousLogger)
				_ = logFile.Close()
			})
			cfg := LinuxConfig{
				Unit: "nvr.service", AppUser: "nvr", ProbeSocket: filepath.Join(dir, tc.name+".sock"),
				Config: "/fixture/config.yaml", DataDir: "/fixture/data", appUID: uint32(os.Geteuid()),
			}
			expected := Identity{Version: "v1.2.10", Commit: "target", SHA256: "target-binary", Schema: 35}
			baseline := Baseline{InvocationID: sourceInvocation, Streams: []Recording{
				{StreamID: "camera", RecordingID: "old", EndedAt: startedAt.Add(-time.Second), SegmentSeconds: 5},
			}}
			var recordingsVerified atomic.Bool
			var inspections atomic.Int32
			var snapshots int
			listener, err := net.Listen("unix", cfg.ProbeSocket)
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/inspect":
					inspections.Add(1)
					writable := tc.name != "storage-lost" || !recordingsVerified.Load()
					_ = json.NewEncoder(w).Encode(otaprobe.Status{
						InvocationID: invocation, PID: pid, StartedAt: startedAt,
						Version: expected.Version, Commit: expected.Commit, Schema: expected.Schema,
						Config: cfg.Config, DataDir: cfg.DataDir, MediaConfig: filepath.Join(cfg.DataDir, "config/lalmax.conf.json"),
						Ready: true, StorageWritable: writable, MediaProbeReady: true, Trial: true,
						Database: "sqlite", Media: "embedded",
					})
				case "/v1/verify-recordings":
					recordingsVerified.Store(true)
					_ = json.NewEncoder(w).Encode(otaprobe.VerifyResult{Recordings: []otaprobe.Recording{
						{StreamID: "camera", RecordingID: "new", StartedAt: recordingStart, EndedAt: startedAt.Add(time.Second)},
					}})
				default:
					http.NotFound(w, r)
				}
			})}
			t.Cleanup(func() {
				_ = server.Close()
				_ = listener.Close()
			})
			go func() { _ = server.Serve(listener) }()

			service := NewLinuxService(cfg)
			service.started = unitState{pid: pid, invocation: invocation, restarts: "0"}
			service.run = func(_ context.Context, _ ...string) ([]byte, error) {
				snapshots++
				if tc.name == "unit-exited" && recordingsVerified.Load() {
					return fakeUnitProperties("inactive", "", "0", cfg.AppUser, "mixed"), nil
				}
				return fakeUnitProperties("active", invocation, fmt.Sprint(pid), cfg.AppUser, "mixed"), nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
			defer cancel()
			err = service.observe(ctx, expected, baseline, true, func(context.Context, unitState) (string, error) {
				return expected.SHA256, nil
			})
			if !recordingsVerified.Load() || snapshots < 2 {
				t.Fatalf("expected a second unit snapshot after verifying recordings, got %d, error %v", snapshots, err)
			}
			if tc.name != "unit-exited" && inspections.Load() < 2 {
				t.Fatalf("expected a second readiness probe after verifying recordings, got %d", inspections.Load())
			}
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("healthy recording verification: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("observation should report %q, got %v", tc.wantError, err)
			}
			body, err := os.ReadFile(logFile.Name())
			if err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "healthy":
				if !strings.Contains(string(body), "recording_gap=1.25s") || !strings.Contains(string(body), "segment_gap=2s") {
					t.Fatalf("expected distinct gap and finalization timings: %s", body)
				}
			case "legacy-without-start-time":
				if strings.Contains(string(body), "recording_gap=") || !strings.Contains(string(body), "segment_gap=2s") {
					t.Fatalf("expected only finalization timing from the legacy probe: %s", body)
				}
			case "invalid-recording-start":
				if strings.Contains(string(body), "recording verified after update") {
					t.Fatalf("incorrectly logged successful verification: %s", body)
				}
			}
		})
	}
}

func TestShutdownRequiresPerInvocationReceipt(t *testing.T) {
	cfg := LinuxConfig{CacheDir: t.TempDir(), appUID: uint32(os.Geteuid())}
	service := NewLinuxService(cfg)
	u := unitState{pid: 42, invocation: strings.Repeat("a", 32)}
	challenge := shutdownChallenge{
		request:    otaprobe.StopRequest{InvocationID: u.invocation, TaskID: "challenge"},
		preparedAt: time.Now().Add(-2 * time.Second),
	}
	receipt := otaprobe.Receipt{
		TaskID: challenge.request.TaskID, InvocationID: u.invocation,
		PID: u.pid, CompletedAt: time.Now().Add(-time.Second),
	}
	receiptPath := filepath.Join(cfg.CacheDir, otaprobe.ShutdownReceipt)
	writeReceipt := func() {
		t.Helper()
		body, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(receiptPath, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeReceipt()
	if err := service.verifyShutdownReceipt(challenge, u); err != nil {
		t.Fatalf("valid receipt: %v", err)
	}
	receipt.PID--
	writeReceipt()
	if err := service.verifyShutdownReceipt(challenge, u); err == nil {
		t.Fatal("receipt with wrong PID passed")
	}
	target := filepath.Join(cfg.CacheDir, "stale.json")
	if err := os.Rename(receiptPath, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, receiptPath); err != nil {
		t.Fatal(err)
	}
	if err := service.verifyShutdownReceipt(challenge, u); err == nil {
		t.Fatal("symlinked receipt passed")
	}
}

func TestRecordingBaselineRetainsActiveStreamWithoutOldClip(t *testing.T) {
	captured := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	reply := otaprobe.Baseline{CapturedAt: captured, Streams: []otaprobe.Recording{
		{StreamID: "first", EndedAt: captured, SegmentSeconds: 30},
		{StreamID: "second", RecordingID: "old", EndedAt: captured.Add(-time.Second), SegmentSeconds: 20},
	}}
	baseline, err := recordingBaseline(reply, "invocation")
	if err != nil || baseline.InvocationID != "invocation" || len(baseline.Streams) != 2 ||
		baseline.Streams[0].RecordingID != "" || !baseline.Streams[0].EndedAt.Equal(captured) {
		t.Fatalf("unfinalized recording source must remain in verification baseline: %#v, %v", baseline, err)
	}
	reply.Streams[0].EndedAt = captured.Add(-time.Second)
	if _, err := recordingBaseline(reply, "invocation"); err == nil {
		t.Fatal("baseline accepted an empty recording ID with an ambiguous end time")
	}
}

func TestRecoveryStopsQueuedSystemdRestart(t *testing.T) {
	service := NewLinuxService(LinuxConfig{Unit: "nvr.service", AppUser: "nvr"})
	var stopped bool
	service.run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "show":
			state := "activating"
			if stopped {
				state = "inactive"
			}
			return []byte(strings.ReplaceAll(
				string(fakeUnitProperties(state, "", "0", "nvr", "mixed")),
				"ControlGroup=/system.slice/nvr.service", "ControlGroup=")), nil
		case "stop":
			stopped = true
			return nil, nil
		default:
			t.Fatalf("unexpected systemctl call: %q", args)
			return nil, nil
		}
	}
	if err := service.Stop(context.Background(), Instance{}, false); err != nil || !stopped {
		t.Fatalf("cancel pending restart: stopped=%v err=%v", stopped, err)
	}
}

func TestRecoveryJoinsPendingSystemdStartWithAssignedInvocation(t *testing.T) {
	service := NewLinuxService(LinuxConfig{Unit: "nvr.service", AppUser: "nvr"})
	invocation := strings.Repeat("b", 32)
	var started bool
	service.run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "show":
			if started {
				return fakeUnitProperties("active", invocation, "42", "nvr", "mixed"), nil
			}
			return fakeUnitProperties("activating", invocation, "0", "nvr", "mixed"), nil
		case "start":
			started = true
			return nil, nil
		default:
			t.Fatalf("unexpected systemctl call: %q", args)
			return nil, nil
		}
	}
	if err := service.Start(context.Background()); err != nil || service.started.invocation != invocation {
		t.Fatalf("join upcoming start: start=%#v, err=%v", service.started, err)
	}
}

func TestCgroupContainmentRequiresNoChildren(t *testing.T) {
	group := t.TempDir()
	events := filepath.Join(group, "cgroup.events")
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkGroup(group); err == nil {
		t.Fatal("populated cgroup reported cleared")
	}
	if err := os.WriteFile(events, []byte("populated 0\nfrozen 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkGroup(group); err != nil {
		t.Fatalf("empty cgroup rejected: %v", err)
	}
	if err := os.Remove(events); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(group, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "cgroup.procs"), []byte("23\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkGroup(group); err == nil {
		t.Fatal("nested cgroup process reported cleared")
	}
}
