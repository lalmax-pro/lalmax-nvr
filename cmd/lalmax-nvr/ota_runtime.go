package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/otaprobe"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
)

const stopPreparationLifetime = 2 * time.Minute

var otaTaskID = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,128}$`)

// otaRuntime only exists for the explicitly configured, unprivileged NVR unit.
type otaRuntime struct {
	socket, trialFile, cache, config, dataDir, invocation string
	mediaConfig, encryptionKey, ffmpeg                    string
	configuredDatabase, mediaMode                         string
	startedAt                                             time.Time
	segmentDuration                                       time.Duration
	transcoding                                           transcode.Config
	trial                                                 atomic.Bool
	dependenciesReady                                     atomic.Bool
	maintenanceUntil                                      atomic.Int64

	mu        sync.Mutex
	migrating bool
	migrated  bool

	stopMu   sync.Mutex
	prepared otaprobe.StopRequest
	baseline otaprobe.Baseline
}

func loadOTARuntime(cfg *config.Config, configPath string) (*otaRuntime, error) {
	socket := os.Getenv("NVR_UPDATE_PROBE_SOCKET")
	if socket == "" {
		return nil, nil
	}
	if deploymentMode() != "systemd" || os.Geteuid() <= 0 {
		return nil, errors.New("the OTA probe requires an unprivileged Linux systemd unit")
	}
	trial := os.Getenv("NVR_UPDATE_TRIAL_FILE")
	cache := os.Getenv("NVR_UPDATE_CACHE_DIR")
	if !filepath.IsAbs(socket) || !filepath.IsAbs(trial) || !filepath.IsAbs(cache) {
		return nil, errors.New("OTA probe socket, trial marker and cache paths must be absolute")
	}
	configFile, err := filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	data, err := filepath.Abs(cfg.Storage.RootDir)
	if err != nil {
		return nil, err
	}
	data, err = filepath.EvalSymlinks(data)
	if err != nil {
		return nil, err
	}
	mediaConfig := cfg.Media.LalmaxConfigPath
	if mediaConfig == "" {
		mediaConfig = filepath.Join(data, "config", "lalmax.conf.json")
	}
	mediaConfig, err = filepath.Abs(mediaConfig)
	if err != nil {
		return nil, err
	}
	keyFile := strings.TrimSpace(os.Getenv("NVR_ENCRYPTION_KEY_FILE"))
	if keyFile != "" {
		keyFile, err = filepath.Abs(keyFile)
		if err != nil {
			return nil, err
		}
	}
	path, err := selectOTAFFmpeg(cfg.Transcoding, os.Getenv("NVR_UPDATE_FFMPEG"))
	if err != nil {
		return nil, err
	}

	ota := &otaRuntime{
		socket: socket, trialFile: trial, cache: cache, config: configFile, dataDir: data,
		invocation: os.Getenv("INVOCATION_ID"), mediaConfig: mediaConfig, encryptionKey: keyFile,
		ffmpeg: path, startedAt: time.Now().UTC(), transcoding: cfg.Transcoding,
		configuredDatabase: cfg.Storage.DatabaseDriver, mediaMode: cfg.Media.Mode,
	}
	ota.segmentDuration, err = time.ParseDuration(cfg.Storage.SegmentDuration)
	if err != nil || ota.segmentDuration < time.Second {
		ota.segmentDuration = 30 * time.Second
	}
	if (ota.configuredDatabase == "" || ota.configuredDatabase == "sqlite") && cfg.Storage.DatabaseDSN != "" {
		ota.configuredDatabase = "custom-sqlite"
	}
	if ota.mediaMode == "" {
		ota.mediaMode = "embedded"
	}
	enabled, err := ota.readTrialMarker()
	if err != nil {
		return nil, err
	}
	if enabled && ((ota.configuredDatabase != "" && ota.configuredDatabase != "sqlite") || ota.mediaMode != "embedded") {
		return nil, errors.New("OTA trial requires local SQLite and the embedded media engine")
	}
	ota.trial.Store(enabled)
	return ota, nil
}

func selectOTAFFmpeg(transcoding transcode.Config, override string) (string, error) {
	if override == "" {
		return transcoding.Tools().FFmpeg, nil
	}
	if !filepath.IsAbs(override) {
		return "", errors.New("NVR_UPDATE_FFMPEG must be absolute")
	}
	return override, nil
}

func (o *otaRuntime) readTrialMarker() (bool, error) {
	info, err := os.Lstat(o.trialFile)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read OTA trial marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return false, errors.New("OTA trial marker is not a protected regular file")
	}
	return true, nil
}

func (o *otaRuntime) inTrial() bool { return o != nil && o.trial.Load() }

func (o *otaRuntime) waitForCommit(ctx context.Context) bool {
	if !o.inTrial() {
		return ctx.Err() == nil
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			if active, err := o.readTrialMarker(); err == nil && !active {
				o.trial.Store(false)
				return true
			}
		}
	}
}

func (o *otaRuntime) inMaintenance() bool {
	return o != nil && time.Now().UnixNano() < o.maintenanceUntil.Load()
}

func (a *App) maintenancePending() bool {
	return a.stopping.Load() || a.ota.inMaintenance()
}

func (o *otaRuntime) allowRequest(r *http.Request) bool {
	if !o.inTrial() && !o.inMaintenance() {
		return true
	}
	path := r.URL.Path
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if !strings.HasPrefix(path, "/api/") || path == "/api/upgrade" || strings.HasPrefix(path, "/api/upgrade/") {
			return true
		}
		switch path {
		case "/api/health", "/api/readyz", "/api/settings", "/api/capabilities", "/api/features",
			"/api/stats", "/api/cameras", "/api/users/me":
			return true
		}
	}
	return r.Method == http.MethodPost && path == "/api/auth/login"
}

func (a *App) otaRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/inspect", a.inspectOTA)
	mux.HandleFunc("POST /v1/prepare-stop", a.prepareOTAStop)
	mux.HandleFunc("POST /v1/verify-recordings", a.verifyOTARecordings)
	return mux
}

func (a *App) inspectOTA(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	o := a.ota

	o.mu.Lock()
	status := otaprobe.Status{
		Version: appVersion, Commit: buildCommit(), InvocationID: o.invocation,
		PID: os.Getpid(), Config: o.config, DataDir: o.dataDir,
		Database: "unsupported", Media: o.mediaMode, MediaConfig: o.mediaConfig, EncryptionKey: o.encryptionKey,
		StartedAt: o.startedAt, Maintenance: o.inMaintenance(), Trial: o.inTrial(), MediaProbeReady: o.dependenciesReady.Load(),
		DatabaseTransition: o.migrating || o.migrated,
	}
	if status.DatabaseTransition {
		o.mu.Unlock()
		otaJSON(w, status)
		return
	}
	// A migration must not start and acquire the database lock while these
	// health reads are in progress.
	schema, schemaErr := a.db.UpdateSchemaVersion(ctx)
	status.Ready = schemaErr == nil && !a.stopping.Load() && a.apiHandler != nil && a.apiHandler.IsReady(ctx) &&
		a.mediaEngine != nil && a.mediaEngine.Ready(ctx) == nil
	o.mu.Unlock()

	status.Schema = schema
	if schemaErr == nil {
		status.Database = "sqlite"
	}
	if o.configuredDatabase != "" && o.configuredDatabase != "sqlite" {
		status.Database = o.configuredDatabase
		status.Ready = false
	}
	status.StorageWritable = status.Ready && otaWriteProbe(o.dataDir)
	otaJSON(w, status)
}

func otaWriteProbe(dir string) bool {
	f, err := os.CreateTemp(dir, ".ota-write-probe-*")
	if err != nil {
		return false
	}
	_, err = f.WriteString("NVR")
	syncErr := f.Sync()
	closeErr := f.Close()
	removeErr := os.Remove(f.Name())
	return errors.Join(err, syncErr, closeErr, removeErr) == nil
}

func otaJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(value)
}

func otaDecode(w http.ResponseWriter, r *http.Request, value any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(value) == nil && dec.Decode(new(any)) == io.EOF
}

func (a *App) beginDatabaseMigration() (func(bool), error) {
	o := a.ota
	o.mu.Lock()
	defer o.mu.Unlock()
	if a.stopping.Load() || o.inTrial() || o.inMaintenance() {
		return nil, errors.New("database migration is unavailable during OTA maintenance")
	}
	if o.migrating {
		return nil, errors.New("database migration is already running")
	}
	o.migrating = true
	return func(succeeded bool) {
		o.mu.Lock()
		o.migrating = false
		o.migrated = o.migrated || succeeded
		o.mu.Unlock()
	}, nil
}

func (a *App) beginOTAMaintenance(ctx context.Context) error {
	o := a.ota
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.migrating {
		return errors.New("database migration is already running")
	}
	if o.migrated || (o.configuredDatabase != "" && o.configuredDatabase != "sqlite") {
		return errors.New("OTA requires an initialized local SQLite database")
	}
	schemaCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := a.db.UpdateSchemaVersion(schemaCtx); err != nil {
		return errors.New("OTA requires an initialized local SQLite database")
	}
	o.maintenanceUntil.Store(time.Now().Add(stopPreparationLifetime).UnixNano())
	return nil
}

func (a *App) prepareOTAStop(w http.ResponseWriter, r *http.Request) {
	o := a.ota
	var input otaprobe.StopRequest
	if !otaDecode(w, r, &input, 4096) || input.InvocationID != o.invocation || !otaTaskID.MatchString(input.TaskID) {
		http.Error(w, "invalid stop challenge", http.StatusBadRequest)
		return
	}
	o.stopMu.Lock()
	defer o.stopMu.Unlock()
	if a.stopping.Load() || o.inTrial() {
		http.Error(w, "service is already stopping or validating a trial version", http.StatusConflict)
		return
	}
	if o.inMaintenance() {
		if input != o.prepared {
			http.Error(w, "another upgrade already requested maintenance", http.StatusConflict)
			return
		}
		otaJSON(w, o.baseline)
		return
	}
	if !o.dependenciesReady.Load() {
		http.Error(w, "recording decode or configured transcode dependencies are unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := a.beginOTAMaintenance(ctx); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := a.checkOTADependencies(ctx); err != nil {
		o.dependenciesReady.Store(false)
		o.maintenanceUntil.Store(0)
		slog.Warn("OTA media dependency preflight failed", "error", err)
		http.Error(w, "recording decode or configured transcode dependencies are unavailable", http.StatusServiceUnavailable)
		return
	}
	baseline, err := a.otaBaseline(ctx)
	if err != nil {
		o.maintenanceUntil.Store(0)
		slog.Warn("could not establish pre-upgrade recording baseline", "error", err)
		http.Error(w, "could not establish a pre-upgrade recording baseline", http.StatusServiceUnavailable)
		return
	}
	o.prepared, o.baseline = input, baseline
	otaJSON(w, baseline)
}

// Called after the HTTP server, recorders, subprocesses, and SQLite have
// stopped. A killed or failed process cannot publish a matching receipt.
func (o *otaRuntime) attestStop() error {
	if o == nil {
		return nil
	}
	o.stopMu.Lock()
	defer o.stopMu.Unlock()
	if o.prepared.TaskID == "" || !o.inMaintenance() {
		return nil
	}
	receipt := otaprobe.Receipt{
		TaskID: o.prepared.TaskID, InvocationID: o.invocation, PID: os.Getpid(), CompletedAt: time.Now().UTC(),
	}
	f, err := os.CreateTemp(o.cache, ".shutdown-receipt-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := json.NewEncoder(f).Encode(receipt); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(o.cache, otaprobe.ShutdownReceipt)); err != nil {
		return err
	}
	dir, err := os.Open(o.cache)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (a *App) watchOTADependencies(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		a.ota.dependenciesReady.Store(a.checkOTADependencies(ctx) == nil)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) checkOTADependencies(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 50*time.Second)
	defer cancel()
	for _, requirement := range []struct {
		category string
		names    []string
	}{
		{"decoders", []string{"h264", "hevc"}},
		{"encoders", []string{"wrapped_avframe", "pcm_s16le"}},
		{"muxers", []string{"framecrc"}},
	} {
		output, err := exec.CommandContext(ctx, a.ota.ffmpeg, "-hide_banner", "-"+requirement.category).Output()
		if err != nil {
			return fmt.Errorf("could not check FFmpeg %s: %w", requirement.category, err)
		}
		available := make(map[string]bool)
		for line := range strings.SplitSeq(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 1 {
				available[fields[1]] = true
			}
		}
		for _, name := range requirement.names {
			if !available[name] {
				return fmt.Errorf("OTA recording verification requires %s in FFmpeg %s", name, requirement.category)
			}
		}
	}
	if !a.ota.transcoding.Enabled {
		return nil
	}
	jobs, err := a.db.ListTranscodeJobs(ctx)
	if err != nil {
		return err
	}
	profiles, err := a.db.ListTranscodeProfiles(ctx)
	if err != nil {
		return err
	}
	probes := a.apiHandler.TranscodeProbeService()
	if probes == nil {
		return errors.New("transcode probes are unavailable")
	}
	type profileKey struct {
		id       string
		revision uint64
	}
	available := make(map[profileKey]transcode.Profile, len(profiles))
	for _, p := range profiles {
		available[profileKey{p.ID, p.Revision}] = p
	}
	checked := make(map[profileKey]bool)
	tools := a.ota.transcoding.Tools()
	for _, j := range jobs {
		key := profileKey{j.ProfileID, j.ProfileRevision}
		if !j.Enabled || checked[key] {
			continue
		}
		profile, ok := available[key]
		if !ok {
			return errors.New("an enabled transcode job has no matching profile")
		}
		report, found := probes.CurrentResult(tools, profile)
		if !found || report.Stale {
			report, err = probes.Probe(ctx, tools, profile)
			if err != nil {
				return err
			}
		}
		if !report.CanEnable {
			return errors.New("an enabled transcode profile failed its capability check")
		}
		checked[key] = true
	}
	return nil
}
