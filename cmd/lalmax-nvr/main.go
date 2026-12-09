package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "net/http/pprof"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/lalmax-pro/lalmax-nvr/internal/api"
	coreauth "github.com/lalmax-pro/lalmax-nvr/internal/auth"
	"github.com/lalmax-pro/lalmax-nvr/internal/autodiscover"
	"github.com/lalmax-pro/lalmax-nvr/internal/ban"
	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/cleanup"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/dlna"
	"github.com/lalmax-pro/lalmax-nvr/internal/emby"
	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/ftp"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/health"
	"github.com/lalmax-pro/lalmax-nvr/internal/iptv"
	"github.com/lalmax-pro/lalmax-nvr/internal/jt808"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/metrics"
	authmw "github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware/remotelog"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/mqtt"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/relay"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/streamhistory"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"github.com/lalmax-pro/lalmax-nvr/internal/voip"
	_ "github.com/lalmax-pro/lalmax-nvr/internal/xiaomi"
	lalmaxserver "github.com/q191201771/lalmax/server"
)

var (
	configPath = flag.String("config", "config/lalmax-nvr.yaml", "path to configuration file")
	version    = flag.Bool("version", false, "print version and exit")
)

var appVersion = "0.1.0-dev" // overridden via -ldflags at build time

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
func cloneStringMap(values map[string]string) map[string]string {
	copied := make(map[string]string, len(values))
	for key, value := range values {
		copied[key] = value
	}
	return copied
}

func autoInitConfig(configPath string) *config.Config {
	// Determine data directory
	dataDir := os.Getenv("NVR_DATA_DIR")
	if dataDir == "" {
		// Check if /data exists (Docker container)
		if info, err := os.Stat("/data"); err == nil && info.IsDir() {
			dataDir = "/data"
		} else {
			dataDir = "/var/lib/lalmax-nvr"
		}
	}

	// Check for initial password from env var
	password := os.Getenv("NVR_PASSWORD")

	cfg := &config.Config{
		Server:        config.ServerConfig{Listen: ":9090"},
		Storage:       config.StorageConfig{RootDir: dataDir, SegmentDuration: "30s"},
		Auth:          config.AuthConfig{Username: "admin"},
		Cameras:       []config.CameraConfig{},
		Cleanup:       config.CleanupConfig{RetentionDays: 30, CheckInterval: "1h", DiskThresholdPercent: 95},
		FTP:           config.FTPConfig{Port: 2121, PassivePortRange: "2122-2140"},
		WebDAV:        config.WebDAVConfig{PathPrefix: "/dav"},
		Observability: config.ObservabilityConfig{LogLevel: "info", LogFormat: "text"},
		Version:       "1.0",
	}
	// Apply defaults so all fields (HLS, etc.) are populated before saving
	cfg.ApplyDefaults()

	if password != "" {
		if len(password) < 8 {
			slog.Error("NVR_PASSWORD must be at least 8 characters")
			os.Exit(1)
		}
		cfg.Auth.Password = password
	}
	// Create data directory if needed
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		slog.Warn("failed to create data directory", "dir", dataDir, "error", err)
	}

	// Create config directory if needed
	configDir := filepath.Dir(configPath)
	if configDir != "." && configDir != "/" {
		if err := os.MkdirAll(configDir, 0755); err != nil {
			slog.Warn("failed to create config directory", "dir", configDir, "error", err)
		}
	}

	if err := config.Save(configPath, cfg); err != nil {
		slog.Warn("failed to save auto-generated config", "path", configPath, "error", err)
	} else {
		slog.Info("auto-generated default config", "path", configPath, "data_dir", dataDir)
		if password == "" {
			slog.Warn("no password set — all API requests will return 503 until a password is configured. Set via NVR_PASSWORD env var or edit the config")
		}
	}

	return cfg
}

// dockerStorageDir detects the correct storage directory for Docker environments.
// Returns empty string if not running in Docker or no Docker-specific path found.
func dockerStorageDir() string {
	// Method 1: Explicit env var (set in Dockerfile and docker-compose.yml)
	if dir := os.Getenv("NVR_DATA_DIR"); dir != "" {
		return dir
	}
	// Method 2: /data directory exists (Docker container indicator)
	if info, err := os.Stat("/data"); err == nil && info.IsDir() {
		return "/data"
	}
	// Method 3: Docker marker files
	if _, err := os.Stat("/.dockerenv"); err == nil {
		// Running in Docker but NVR_DATA_DIR not set — check /data
		if info, err := os.Stat("/data"); err == nil && info.IsDir() {
			return "/data"
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// CLI subcommands
// ---------------------------------------------------------------------------

func cmdHealth() {
	addr := ":9090"
	for i := 2; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--addr":
			i++
			if i < len(os.Args) {
				addr = os.Args[i]
			}
		case "--config":
			i++
			if i < len(os.Args) {
				config.SetWebEncryptionKeyFile(os.Args[i] + ".encryption-key")
				cfg, err := config.Load(os.Args[i])
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
					os.Exit(1)
				}
				if cfg.Server.Listen != "" {
					addr = cfg.Server.Listen
				}
			}
		}
	}
	resp, err := http.Get("http://localhost" + addr + "/api/health")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Health check failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "Health check failed: HTTP %d\n", resp.StatusCode)
		os.Exit(1)
	}
	os.Exit(0)
}

func cmdInit() {
	var password, dataDir, listenAddr, cfgPath, username string
	var force bool
	for i := 2; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--password":
			i++
			if i < len(os.Args) {
				password = os.Args[i]
			}
		case "--data-dir":
			i++
			if i < len(os.Args) {
				dataDir = os.Args[i]
			}
		case "--listen":
			i++
			if i < len(os.Args) {
				listenAddr = os.Args[i]
			}
		case "--config":
			i++
			if i < len(os.Args) {
				cfgPath = os.Args[i]
			}
		case "--username":
			i++
			if i < len(os.Args) {
				username = os.Args[i]
			}
		case "--force":
			force = true
		}
	}
	if dataDir == "" {
		dataDir = "/var/lib/lalmax-nvr"
	}
	if listenAddr == "" {
		listenAddr = ":9090"
	}
	if cfgPath == "" {
		cfgPath = "lalmax-nvr.yaml"
	}
	if username == "" {
		username = "admin"
	}
	if password == "" {
		stat, _ := os.Stdin.Stat()
		if (stat.Mode() & os.ModeCharDevice) != 0 {
			fmt.Print("Enter password: ")
			scanner := bufio.NewScanner(os.Stdin)
			if scanner.Scan() {
				password = scanner.Text()
			}
		}
		if password == "" {
			fmt.Fprintln(os.Stderr, "Error: password is required (use --password or provide via terminal)")
			os.Exit(1)
		}
	}
	if len(password) < 8 {
		fmt.Fprintln(os.Stderr, "Error: password must be at least 8 characters")
		os.Exit(1)
	}
	if _, err := os.Stat(cfgPath); err == nil && !force {
		fmt.Fprintf(os.Stderr, "Error: config file %s already exists (use --force to overwrite)\n", cfgPath)
		os.Exit(2)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating data directory: %v\n", err)
		os.Exit(1)
	}
	hash, err := authmw.HashPassword(password)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error hashing password: %v\n", err)
		os.Exit(1)
	}
	cfg := config.Config{
		Server:        config.ServerConfig{Listen: listenAddr},
		Storage:       config.StorageConfig{RootDir: dataDir, SegmentDuration: "30s"},
		Auth:          config.AuthConfig{Username: username, PasswordHash: hash},
		Cameras:       []config.CameraConfig{},
		Cleanup:       config.CleanupConfig{RetentionDays: 30, CheckInterval: "1h", DiskThresholdPercent: 95},
		FTP:           config.FTPConfig{Port: 2121, PassivePortRange: "2122-2140"},
		WebDAV:        config.WebDAVConfig{PathPrefix: "/dav"},
		Observability: config.ObservabilityConfig{LogLevel: "info", LogFormat: "text"},
		Version:       "1.0",
	}
	if err := config.Save(cfgPath, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Error saving config: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Configuration saved to %s\n", cfgPath)
	fmt.Printf("Data directory: %s\n", dataDir)
	fmt.Println("\nNext steps:")
	fmt.Printf("  1. Edit %s to add your cameras\n", cfgPath)
	fmt.Printf("  2. Run: ./lalmax-nvr -config %s\n", cfgPath)
	fmt.Printf("  3. Open http://localhost%s in your browser\n", listenAddr)
	os.Exit(0)
}

func cmdHashPassword() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "Usage: lalmax-nvr hash-password <password>")
		os.Exit(1)
	}
	hash, err := authmw.HashPassword(os.Args[2])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(hash)
	os.Exit(0)
}

func cmdEncryptConfig() {
	cfgPath := "lalmax-nvr.yaml"
	for i := 2; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--config":
			i++
			if i < len(os.Args) {
				cfgPath = os.Args[i]
			}
		}
	}
	config.SetWebEncryptionKeyFile(cfgPath + ".encryption-key")
	fields, err := config.EncryptConfigFile(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if len(fields) == 0 {
		fmt.Println("No plaintext sensitive fields found. All fields are already encrypted or empty.")
	} else {
		fmt.Printf("Encrypted %d sensitive field(s) in %s:\n", len(fields), cfgPath)
		for _, f := range fields {
			fmt.Printf("  - %s\n", f)
		}
	}
	os.Exit(0)
}

// resolveConfigPath follows the setup relocation marker written when the
// initial setup selected a data directory. The marker lets existing service
// commands keep using their original -config argument while the canonical
// config lives beside the database and recordings.
func resolveConfigPath(path string) string {
	markerPath := path + ".target"
	b, err := os.ReadFile(markerPath)
	if err != nil {
		return path
	}
	target := strings.TrimSpace(string(b))
	if target == "" {
		return path
	}
	if _, err := os.Stat(target); err != nil {
		return path
	}
	return target
}

// ---------------------------------------------------------------------------
// App — encapsulates all application dependencies and lifecycle
// ---------------------------------------------------------------------------

// App holds all major components of the NVR application.
//
// Initialization order (dependency chain):
//
//  1. Config — loaded/validated before App creation
//  2. Storage (DB) — SQLite, schema migrations
//  3. Metrics — Prometheus registry
//  4. Storage Manager — file operations, temp cleanup, orphan reconciliation
//  5. Auth middleware — bcrypt, auto-hash persistence
//  6. Merge manager — depends on DB, Storage, Config
//  7. Camera manager — depends on Config, Storage, DB, Metrics, Merge
//  8. HLS manager — depends on Config, Metrics
//  9. API handler — depends on DB, Storage, Auth, Config, Camera, HLS, Merge
//  10. WebDAV server — depends on Storage, Auth, DB, Config
//  11. Upload handler — depends on Storage, DB
//  12. Cleanup manager — depends on DB, Storage, Config, Metrics
//  13. MQTT client — depends on Config
//  14. FTP server — depends on Config, Storage, DB
//  15. HTTP server — depends on Router (which depends on all above)
type App struct {
	sfuRuntime       *nvrSFURuntime
	transcodeManager *transcode.Manager
	transcodeService *transcode.Service
	transcodeAdapter *media.TranscodeAdapter
	cfg              *config.Config
	configPath       string
	watcher          *config.Watcher

	// Core infrastructure
	db          *storage.DB
	store       *storage.Manager
	metrics     *metrics.Metrics
	authMW      func(http.Handler) http.Handler
	multiUserMW func(http.Handler) http.Handler

	// Managers
	mergeMgr     *merge.MergeManager
	camMgr       *camera.CameraManager
	media        *media.Runtime
	mediaEngine  media.Engine
	cleanupMgr   *cleanup.CleanupManager
	healthMgr    *health.Manager
	eventBus     *event.EventBus
	eventArchive *event.Archiver
	recSched     *recorder.RecordingScheduler
	recPlanner   *recorder.RecordingPlanner
	recTasks     *recorder.TaskManager
	groupWriter  *recorder.GroupWriter
	eventMgr     *recorder.EventManager
	autoDiscover *autodiscover.Service
	startCtx     context.Context
	apiHandler   *api.Handler

	// Optional network services (nil when disabled)
	mqttClient  *mqtt.Client
	ftpServer   *ftp.Server
	rtmpIngest  *media.IngestHandler
	srtIngest   *media.IngestHandler
	whipIngest  *media.IngestHandler
	gb28181Svr  *gb28181.Server
	gb28181Mu   sync.RWMutex
	gbApplied   config.GB28181Config
	gbWHEPHook  *gbWHEPOnDemandHook
	jt808Svr    *jt808.Server
	voipSvr     *voip.Server
	voipMu      sync.Mutex
	voipApplied voip.Config
	voipStopped bool

	// Stream management
	mediaAuth  *coreauth.MediaAuthorizer
	banMgr     *ban.Manager
	historyMgr *streamhistory.Manager
	relayMgr   *relay.Manager

	// HTTP server
	httpServer *http.Server
	dlna       *dlna.Service
	iptvSvc    *iptv.Service
	embySvc    *emby.Service
	hlsPuller  *media.HLSPullManager

	// Remote log handler (nil when disabled)
	remoteLogHandler *remotelog.Handler
	otelProvider     *observability.Provider

	// Lifecycle
	cancel context.CancelFunc
	lifecycleMu sync.Mutex
	stopping bool
	stopOnce sync.Once
	stopErr error
	previousLogger, installedLogger *slog.Logger
	restartRequest chan struct{}
}

// NewApp constructs the application with all dependencies initialized in
// dependency order. Some protocol constructors activate resources eagerly;
// construction owns those resources until the complete App is returned.
func NewApp(cfg *config.Config, configPath string) (_ *App, errResult error) {
	if err := cfg.Media.ValidateRTSPAuth(); err != nil {
		return nil, fmt.Errorf("invalid media config: %w", err)
	}
	a := &App{
		cfg:        cfg,
		configPath: configPath,
		restartRequest: make(chan struct{}, 1),
	}
	defer func() {
		if errResult != nil {
			if err := a.Stop(); err != nil {
				errResult = errors.Join(errResult, fmt.Errorf("rollback application initialization: %w", err))
			}
		}
	}()

	// Step 0: Ensure storage root directory exists
	if err := os.MkdirAll(cfg.Storage.RootDir, 0755); err != nil {
		return nil, fmt.Errorf("create storage dir %s: %w", cfg.Storage.RootDir, err)
	}

	// Step 1: Open database
	dbPath := filepath.Join(cfg.Storage.RootDir, "lalmax-nvr.db")
	databaseDriver := storage.DatabaseDriver(cfg.Storage.DatabaseDriver)
	if databaseDriver == "" {
		databaseDriver = storage.DriverSQLite
	}
	databaseDSN := cfg.Storage.DatabaseDSN
	if databaseDSN == "" {
		databaseDSN = dbPath
	}
	db, err := storage.Open(context.Background(), storage.DatabaseOptions{Driver: databaseDriver, DSN: databaseDSN})
	if err != nil {
		return nil, fmt.Errorf("db open: %w", err)
	}
	a.db = db

	ctx := context.Background()
	if err := db.Init(ctx); err != nil {

		return nil, fmt.Errorf("db init: %w", err)
	}
	if err := camera.SyncCamerasFromStorage(ctx, cfg, db, configPath); err != nil {

		return nil, fmt.Errorf("sync cameras from storage: %w", err)
	}
	a.eventBus = event.NewEventBus(128)
	a.eventArchive = event.NewArchiver(a.eventBus, db)

	// Step 2: Metrics
	a.metrics = metrics.NewMetrics()
	a.metrics.Registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name: "lalmax_nvr_event_deliveries_dropped_total",
		Help: "Number of best-effort event deliveries discarded under subscriber backpressure.",
	}, func() float64 { return float64(a.eventBus.Dropped()) }))

	// Step 2.5: Remote log handler (if enabled)
	if cfg.RemoteLog.Enabled {
		var logLevel slog.Level
		switch cfg.Observability.LogLevel {
		case "debug":
			logLevel = slog.LevelDebug
		case "warn":
			logLevel = slog.LevelWarn
		case "error":
			logLevel = slog.LevelError
		default:
			logLevel = slog.LevelInfo
		}
		rh := remotelog.New(cfg.RemoteLog.Endpoint, cfg.RemoteLog.Format, logLevel, a.metrics)
		a.remoteLogHandler = rh
		// Wrap slog.Default() with multi-handler to fan out to both stdout and remote
		a.previousLogger = slog.Default()
		if a.previousLogger.Handler() != nil {
			a.installedLogger = slog.New(remotelog.MultiHandler(a.previousLogger.Handler(), rh))
		} else {
			a.installedLogger = slog.New(rh)
		}
		slog.SetDefault(a.installedLogger)
	}

	// Step 3: Storage manager
	store, err := storage.NewManager(cfg.Storage.RootDir, a.metrics)
	if err != nil {

		return nil, fmt.Errorf("storage: %w", err)
	}
	a.store = store

	// Recover a closed recording before crash cleanup can remove its temp file.
	if count, err := store.RecoverPendingRecordings(ctx, db); err != nil {
		slog.Warn("pending recordings not fully recovered; retaining temp files", "error", err)
	} else {
		if count > 0 { slog.Info("recovered pending recording indexes", "count", count) }
		if err := store.CleanupTempFiles(); err != nil {
			slog.Warn("temp cleanup", "error", err)
		}
	}
	if err := db.CleanupIncomplete(ctx); err != nil {
		slog.Warn("incomplete cleanup", "error", err)
	}

	// Reconcile orphaned recording files (exists on disk but not in DB)
	cameraIDs := make(map[string]bool)
	for _, cam := range cfg.Cameras {
		cameraIDs[cam.ID] = true
	}
	reconciled, err := store.ReconcileOrphanedFiles(ctx, db, cameraIDs)
	if err != nil {
		slog.Error("failed to reconcile orphaned files", "error", err)
	} else if reconciled > 0 {
		slog.Info("reconciled orphaned recording files", "count", reconciled)
	}

	// Step 4: Auth middleware — multi-user with legacy fallback
	authMW, effectiveHash := authmw.NewAuthMiddleware(authmw.AuthProvider{
		GetUsername: func() string { return cfg.Auth.Username },
		GetHash:     func() string { return cfg.Auth.PasswordHash },
	}, cfg.Auth.Password)
	a.authMW = authMW
	if effectiveHash != "" && cfg.Auth.PasswordHash == "" && cfg.Auth.Password != "" {
		slog.Info("persisting auto-hashed password to config", "component", "main")
		cfg.Auth.PasswordHash = effectiveHash
		cfg.Auth.Password = ""
		if err := config.Save(configPath, cfg); err != nil {
			slog.Error("failed to save auto-hash", "error", err)
		}
	}

	// Multi-user auth middleware — wraps the legacy single-user auth.
	// When users exist in the DB, authenticates against the users table.
	// When no users exist yet, falls back to legacy config-based auth.
	multiUserMW := authmw.NewMultiUserAuthMiddleware(authmw.MultiUserProvider{
		GetUserByUsername: func(ctx context.Context, username string) (*model.User, error) {
			return a.db.GetUserByUsername(ctx, username)
		},
		CountUsers: func(ctx context.Context) (int, error) {
			return a.db.CountUsers(ctx)
		},
		GetLegacyUsername: func() string { return cfg.Auth.Username },
	}, authMW)
	a.multiUserMW = multiUserMW

	// Step 5: Merge manager (created before camera manager so ArchiveCamera can use it)
	a.mergeMgr = merge.NewMergeManager(
		db, store,
		func() config.MergeConfig { return cfg.Merge },
		func(cameraID string) *config.MergeConfig {
			for _, c := range cfg.Cameras {
				if c.ID == cameraID {
					return c.Merge
				}
			}
			return nil
		},
		func() []config.CameraConfig { return cfg.Cameras },
	)

	// Step 6: Camera manager
	a.camMgr = camera.NewCameraManager(cfg, store, db, configPath, a.metrics, a.mergeMgr)
	a.camMgr.SetEventBus(a.eventBus)
	// Step 6.5: Health manager (after camera manager, before streaming)
	a.healthMgr = health.NewManager(cfg.Health, db)
	if a.healthMgr != nil {
		a.camMgr.SetHealthManager(a.healthMgr)
	}
	// Wire auto-remediation into health manager
	if a.healthMgr != nil && a.camMgr != nil {
		a.healthMgr.SetRestarter(a.camMgr.RestartRecorder)
		a.healthMgr.SetRediscoverer(a.camMgr.RediscoverAndReconnect)
		a.healthMgr.SetCameraEnabledFn(func(cameraID string) bool {
			cam := a.camMgr.GetCameraConfig(cameraID)
			return cam != nil && cam.Enabled
		})
	}

	a.eventMgr = recorder.NewEventManager(
		cfg.Event.PostRollDuration(),
		cfg.Event.MaxDurationValue(),
		a.camMgr.ResumeRecording,
		a.camMgr.PauseRecording,
		a.camMgr.IsEventRecordingCamera,
	)
	a.camMgr.SetEventManager(a.eventMgr)
	a.autoDiscover = autodiscover.New(cfg.AutoDiscover, a.camMgr, db, a.eventBus, nil)

	// Step 7: media runtime
	a.media = media.NewRuntime(cfg, a.metrics)

	// Create ban manager before media engine (provides IAuthentication)
	a.mediaAuth = coreauth.NewMediaAuthorizer()
	a.mediaAuth.SetPublishTokens("media", cfg.Auth.PublishTokens)
	a.mediaAuth.SetPublishTokens("rtmp", cfg.RTMP.StreamKeys)
	a.mediaAuth.SetPublishTokens("srt", cfg.SRT.StreamKeys)
	a.mediaAuth.SetPublishTokens("whip", cfg.WHIP.PublishTokens)
	a.mediaAuth.SetPlaybackTokens("media", cfg.Auth.PlaybackTokens)
	// Restore historical bridge output identities even when SFU is disabled.
	// Otherwise an old internal stream name could fall back to open playback
	// after restart before the SFU runtime is enabled again.
	bridgeOutputs, err := db.ListSFUBridgeOutputIDs(context.Background())
	if err != nil {

		return nil, fmt.Errorf("load SFU bridge output identities: %w", err)
	}
	for _, id := range bridgeOutputs {
		a.mediaAuth.RestoreInternalStream(id)
	}
	a.banMgr = ban.NewManager(db, a.mediaAuth)
	a.banMgr.SetRTMPPublishAuthEnabled(cfg.RTMP.RTMPPublishAuthEnabled())
	a.banMgr.SetRTSPPublishAuthEnabled(cfg.Media.RTSPPublishTokenAuthEnabled())
	if !cfg.RTMP.RTMPPublishAuthEnabled() {
		slog.Warn("RTMP publish authentication is disabled; restrict RTMP port to trusted senders", "port", cfg.RTMP.Port)
	}
	if !cfg.Media.RTSPAuthEnable && !cfg.Media.RTSPPublishTokenAuthEnabled() {
		slog.Warn("RTSP server and publisher token authentication are disabled; restrict RTSP port to trusted clients", "port", config.DefaultLalRTSPPort)
	}

	internalTokenBytes := make([]byte, 32)
	if _, err := rand.Read(internalTokenBytes); err != nil {

		return nil, fmt.Errorf("generate internal media token: %w", err)
	}
	internalMediaToken := hex.EncodeToString(internalTokenBytes)

	// Create media engine with ban manager's auth for proactive rejection
	engine, err := newMediaEngine(cfg, internalMediaToken,
		lalmaxserver.WithAuthentication(a.banMgr),
		lalmaxserver.WithPublisherAuthorizer(a.banMgr.AuthorizePublish),
		lalmaxserver.WithSubscriberAuthorizer(a.mediaAuth.CheckPlayback),
		lalmaxserver.WithHTTPPlayAuth(mediaHTTPPlaybackAuth(cfg.Media, a.multiUserMW)),
		lalmaxserver.WithHTTPControlAuth(
			newInternalMediaControlAuth(internalMediaToken, a.multiUserMW),
		),
	)
	if err != nil {

		return nil, fmt.Errorf("media engine: %w", err)
	}
	a.mediaEngine = engine
	a.camMgr.SetMediaEngine(engine)

	a.relayMgr = relay.NewManager(db, engine)
	a.relayMgr.SetPlaybackTokenResolver(func(streamID string) string {
		return cfg.Auth.PlaybackTokens[streamID]
	})
	slog.Info("relay manager started")

	// Set kick function on ban manager (deferred to break circular dependency)
	a.banMgr.SetKickFunc(func(ctx context.Context, sessionID string) error {
		return engine.KickSession(ctx, sessionID)
	})

	// Create stream history manager
	a.historyMgr = streamhistory.NewManager(db, engine)
	if err := a.historyMgr.Reconcile(context.Background()); err != nil {

		return nil, fmt.Errorf("reconcile stream history: %w", err)
	}
	if emb, ok := engine.(*media.EmbeddedLalmax); ok {
		if _, err := a.historyMgr.RegisterAsHookPlugin(emb); err != nil {
			slog.Warn("failed to register history hook plugin", "error", err)
		}
	}

	// JT808 signaling is optional; the lalmax JT1078 media receiver is independent.
	if cfg.JT808.Enabled {
		jtCfg := jt808.Config{
			Enabled:      true,
			Port:         cfg.JT808.Port,
			MediaIP:      cfg.JT808.MediaIP,
			AuthCode:     cfg.JT808.AuthCode,
			MediaTCPPort: cfg.JT808.MediaTCPPort,
			MediaUDPPort: cfg.JT808.MediaUDPPort,
			Transport:    cfg.JT808.Transport,
			Timeout:      cfg.JT808.Timeout,
			FTPPort:      cfg.JT808.FTPPort,
			FTPUser:      cfg.JT808.FTPUser,
			FTPPassword:  cfg.JT808.FTPPassword,
		}
		if cfg.FTP.Enabled != nil && *cfg.FTP.Enabled {
			if jtCfg.FTPPort == 0 {
				jtCfg.FTPPort = cfg.FTP.Port
			}
			if jtCfg.FTPUser == "" {
				jtCfg.FTPUser = cfg.Auth.Username
			}
			if jtCfg.FTPPassword == "" {
				jtCfg.FTPPassword = cfg.Auth.Password
			}
		}
		var err error
		a.jt808Svr, err = jt808.NewServer(jtCfg)
		if err != nil {
			return nil, fmt.Errorf("jt808 config: %w", err)
		}
		if emb, ok := a.mediaEngine.(*media.EmbeddedLalmax); ok && emb.Server() != nil {
			emb.SetJT1078Authorizer(a.jt808Svr)
		}
	}

	// Step 7.5: GB28181 SIP server (optional)
	if cfg.GB28181.Enabled != nil && *cfg.GB28181.Enabled {
		// Skip GB28181 if ID is not configured
		if cfg.GB28181.ID == "" {
			slog.Warn("GB28181 enabled but id is empty, skipping. Set gb28181.id in config to enable")
		} else {
			gbCfg := &gb28181.Config{
				Enabled:         true,
				Host:            cfg.GB28181.Host,
				Port:            cfg.GB28181.Port,
				ID:              cfg.GB28181.ID,
				Password:        cfg.GB28181.Password,
				MediaIP:         cfg.GB28181.MediaIP,
				MediaPort:       cfg.GB28181.MediaPort,
				StandardVersion: cfg.GB28181.StandardVersion,
			}
			if err := gbCfg.Validate(); err != nil {

				return nil, fmt.Errorf("gb28181 config: %w", err)
			}
			gbCfg.ApplyDefaults()
			gbSvr, err := gb28181.NewServerChecked(gbCfg, engine, db)
			if err != nil {

				return nil, fmt.Errorf("start GB28181 SIP listeners: %w", err)
			}
			a.gb28181Svr = gbSvr
			a.gbApplied = cfg.GB28181.Clone()
			if cfg.GB28181.MediaPort > 0 {
				slog.Info("GB28181 SIP server started (single port mode)", "port", cfg.GB28181.Port, "media_port", cfg.GB28181.MediaPort, "id", cfg.GB28181.ID)
			} else {
				slog.Info("GB28181 SIP server started (multi port mode)", "port", cfg.GB28181.Port, "id", cfg.GB28181.ID)
			}
		}
	}

	// Register on_stream_not_found even when disabled so GB28181 hot reload can
	// toggle this capability. HTTP requests are authorized by lalmax before
	// producing the hook; the hook itself only admits known online channels.
	if emb, ok := engine.(*media.EmbeddedLalmax); ok {
		hook := newGBWHEPOnDemandHook(a.gbWHEPEligible, a.startGBWHEP)
		hook.SetEnabled(cfg.GB28181.WHEPOnDemandEnabled)
		_, hookErr := emb.RegisterHookPlugin(hook, lalmaxserver.HookPluginOptions{
			Filter: lalmaxserver.NewHookEventFilter("", "", "", []string{lalmaxserver.HookEventStreamNotFound}),
		})
		if hookErr != nil {
			slog.Warn("failed to register GB28181 on-demand hook", "error", hookErr)
		} else {
			a.gbWHEPHook = hook
			if cfg.GB28181.WHEPOnDemandEnabled {
				slog.Warn("GB28181 on-demand enabled: WHEP/RTSP/RTMP playback may trigger SIP INVITE; restrict media access")
			}
		}
	}

	// Step 8: Cleanup manager
	a.cleanupMgr, err = cleanup.NewCleanupManager(db, store, cfg.Cleanup, a.metrics)
	if err != nil {

		return nil, fmt.Errorf("cleanup: %w", err)
	}
	a.cleanupMgr.SetRecordingRecovery(func(ctx context.Context) error {
		count, err := store.RecoverPendingRecordings(ctx, db)
		if count > 0 { slog.Info("recovered pending recording indexes", "count", count) }
		return err
	})
	if cfg.Health.Enabled {
		healthRetention, err := time.ParseDuration(cfg.Health.EventsRetention)
		if err != nil {
			slog.Warn("invalid health events_retention, disabling health cleanup", "error", err)
		} else {
			a.cleanupMgr.SetHealthConfig(true, healthRetention)
		}
	}

	// Wire ffprobe path for zero-duration recording repair
	if path, err := exec.LookPath("ffprobe"); err == nil {
		a.cleanupMgr.SetFFprobePath(path)
	}

	// Step 9: Optional MQTT client
	if cfg.MQTT.Enabled {
		a.mqttClient = mqtt.NewClient(cfg.MQTT.Broker, cfg.MQTT.ClientID, cfg.MQTT.Topic, cfg.MQTT.Username, cfg.MQTT.Password, func(cameraID, action string) {
			a.eventBus.Publish(context.Background(), event.TopicMQTTTrigger, event.MQTTTrigger{
				CameraID: cameraID, Action: action, At: time.Now().UTC(),
			})
			switch strings.ToLower(strings.TrimSpace(action)) {
			case "end", "stop", "off":
				if a.eventMgr != nil {
					a.eventMgr.End(cameraID, "mqtt")
				}
			default:
				a.camMgr.HandleActivity(cameraID, "mqtt")
			}
		})
	}

	// Wire MQTT client into health manager for event publishing
	if a.healthMgr != nil && a.mqttClient != nil {
		a.healthMgr.SetMQTTClient(a.mqttClient)
	}

	// Step 10: Optional FTP server
	if cfg.FTP.Enabled != nil && *cfg.FTP.Enabled {
		ftpAddr := fmt.Sprintf(":%d", cfg.FTP.Port)
		a.ftpServer = ftp.NewServerWithHash(ftpAddr, cfg.FTP.PassivePortRange, cfg.Auth.Username, cfg.Auth.Password, cfg.Auth.PasswordHash, store, db)
	}

	// Step 11.5: OpenTelemetry providers. The local API dashboard works without
	// an exporter; external OTLP/HTTP export is configured only through YAML.
	otlpTimeout, _ := time.ParseDuration(cfg.Observability.OTLP.Timeout)
	otlpMetricsInterval, _ := time.ParseDuration(cfg.Observability.OTLP.MetricsExportInterval)
	otlpLogsInterval, _ := time.ParseDuration(cfg.Observability.OTLP.LogsExportInterval)
	traceRetention, _ := time.ParseDuration(cfg.Observability.TraceRetention)
	a.otelProvider, err = observability.NewProvider(context.Background(), appVersion, observability.ProviderConfig{
		Enabled:               cfg.Observability.OTLP.Enabled,
		Endpoint:              cfg.Observability.OTLP.Endpoint,
		ServiceName:           cfg.Observability.OTLP.ServiceName,
		TracesEnabled:         cfg.Observability.OTLP.ExportTraces(),
		MetricsEnabled:        cfg.Observability.OTLP.ExportMetrics(),
		LogsEnabled:           cfg.Observability.OTLP.ExportLogs(),
		Headers:               cfg.Observability.OTLP.Headers,
		Timeout:               otlpTimeout,
		MetricsExportInterval: otlpMetricsInterval,
		LogsExportInterval:    otlpLogsInterval,
		LocalTraceStore:       db,
		LocalTraceEnabled:     cfg.Observability.LocalTraceEnabled,
		TraceRetention:        traceRetention,
		MaxLocalTraces:        cfg.Observability.MaxLocalTraces,
	})
	if err != nil {

		return nil, fmt.Errorf("observability: %w", err)
	}

	// Recording plans drive recording; create the shared planner before the
	// router so the API can refresh it on edits.
	a.recPlanner = recorder.NewRecordingPlanner(a.db)
	a.wireRecordTasks()

	// Optional DLNA MediaServer shares the NVR HTTP listener but has its own SSDP lifecycle.
	a.dlna = dlna.NewService(cfg, a.db, a.store, a.mediaEngine)

	if cfg.SFU.Enabled {
		a.sfuRuntime, err = newNVRSFURuntime(a)
		if err != nil {

			return nil, fmt.Errorf("initialize SFU: %w", err)
		}
	}

	// Step 12: Build HTTP router
	a.httpServer = &http.Server{
		Addr:    cfg.Server.Listen,
		Handler: a.buildRouter(),
	}

	return a, nil
}

func (a *App) CurrentGB28181Server() *gb28181.Server {
	a.gb28181Mu.RLock()
	defer a.gb28181Mu.RUnlock()
	return a.gb28181Svr
}

// aliveRecordingStreams lists lalmax inputs that can be recorded.
func (a *App) aliveRecordingStreams(ctx context.Context) ([]string, error) {
	if a.mediaEngine == nil {
		return nil, nil
	}
	infos, err := a.mediaEngine.ListStreams(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(infos))
	for _, info := range infos {
		if info.StreamID == "" || media.IsSubStreamID(info.StreamID) {
			continue
		}
		if info.Active || info.VideoCodec != "" {
			ids = append(ids, info.StreamID)
		}
	}
	return ids, nil
}

// eventActive reports whether a stream has an open event-recording window.
func (a *App) eventActive(streamID string) bool {
	if a.eventMgr == nil {
		return false
	}
	if a.eventMgr.IsActive(streamID) {
		return true
	}
	cam := a.camMgr.CameraByStream(streamID)
	return cam != nil && a.eventMgr.IsActive(cam.ID)
}

// wireRecordTasks makes record tasks the writer for lalmax H264/H265 streams.
func (a *App) wireRecordTasks() {
	if a.mediaEngine == nil || a.camMgr == nil {
		return
	}
	segDur, err := time.ParseDuration(a.cfg.Storage.SegmentDuration)
	if err != nil || segDur <= 0 {
		segDur = recorder.DefaultSegmentDur
	}
	if _, ok := a.mediaEngine.(*media.EmbeddedLalmax); ok {
		a.groupWriter = recorder.NewGroupWriter(a.store, a.db, a.eventBus, a.mediaEngine, segDur, a.metrics)
		a.camMgr.SetGroupWriter(a.groupWriter)
	}
	tasks := recorder.NewTaskManager(a.mediaEngine, a.store, a.db, a.metrics, a.eventBus, segDur)
	tasks.SetOwnerFunc(func(streamID string) recorder.StreamOwner {
		if a.transcodeAdapter != nil {
			if source, ok := a.transcodeAdapter.RecordingSource(streamID); ok {
				return recorder.StreamOwner{
					CameraID: source.StreamID, Name: source.StreamID,
					Encoding: "h264", AudioEnabled: true,
				}
			}
		}
		cam := a.camMgr.CameraByStream(streamID)
		if cam == nil {
			return recorder.StreamOwner{CameraID: streamID, Name: streamID, AudioEnabled: true}
		}
		return recorder.StreamOwner{
			CameraID:     cam.ID,
			Name:         cam.Name,
			Encoding:     cam.Encoding,
			AudioEnabled: cam.AudioEnabled,
		}
	})
	tasks.SetSourceTimePolicy(a.sfuRecordingSourceTime)
	tasks.SetPlayURL(func(ctx context.Context, streamID string) string {
		playURL, err := a.mediaEngine.BuildPlayURL(ctx, media.PlayURLRequest{
			StreamID: streamID,
			AppName:  "live",
			Protocol: "rtsp",
		})
		if err != nil || playURL == nil {
			return ""
		}
		return playURL.URL
	})
	tasks.SetPlanMode(a.recPlanner.Mode)
	tasks.SetAdaptiveInterval(func(streamID string) time.Duration {
		cam := a.camMgr.CameraByStream(streamID)
		if cam == nil {
			return 0
		}
		return cam.Adaptive.TimelapseIntervalDuration()
	})
	tasks.SetSkip(func(streamID string) bool {
		// Internal derived streams must never start default/event/plan recording.
		if a.mediaAuth != nil && a.mediaAuth.InternalPlaybackRequired(streamID) {
			return true
		}
		if media.IsSubStreamID(streamID) {
			return true
		}
		cam := a.camMgr.CameraByStream(streamID)
		if cam == nil {
			return false
		}
		switch cam.Protocol {
		case "xiaomi", "timelapse", string(model.ProtoHTTP):
			return true
		}
		switch strings.ToLower(strings.TrimSpace(cam.Encoding)) {
		case string(model.FormatMJPEG), string(model.EncJPEG):
			return true
		}
		if a.groupWriter != nil && a.groupWriter.Covers(*cam) {
			return true
		}
		return false
	})
	tasks.SetShouldRecord(func(streamID string) bool {
		if a.recPlanner != nil {
			if rec, known := a.recPlanner.ShouldRecord(streamID); known && rec {
				return true
			}
		}
		return a.eventActive(streamID)
	})
	tasks.SetLifecycleHooks(a.onRecordTaskStart, a.onRecordTaskStop)
	a.recTasks = tasks
	a.camMgr.SetRecordTasks(tasks)
	if a.eventMgr != nil {
		a.eventMgr.SetControls(a.resumeEventRecording, a.pauseEventRecording)
	}
}

func (a *App) onRecordTaskStart(streamID string, rec model.Recorder) {
	if a.healthMgr == nil {
		return
	}
	cam := a.camMgr.CameraByStream(streamID)
	if cam == nil {
		return
	}
	var overrides *config.ResolvedHealthOverrides
	if a.cfg.Health.Enabled {
		resolved := config.ResolveHealthOverrides(a.cfg.Health, cam.HealthOverrides)
		overrides = &resolved
	}
	a.healthMgr.OnCameraAdded(cam.ID, rec, overrides)
}

func (a *App) onRecordTaskStop(streamID string, rec model.Recorder) {
	if a.healthMgr == nil {
		return
	}
	cam := a.camMgr.CameraByStream(streamID)
	if cam == nil {
		return
	}
	a.healthMgr.OnCameraRemoved(cam.ID, rec)
}

func (a *App) resumeEventRecording(ctx context.Context, cameraID string) error {
	cam := a.camMgr.GetCameraConfig(cameraID)
	if cam != nil && a.recTasks != nil && a.camMgr.RecordsViaTask(*cam) {
		return a.recTasks.Ensure(ctx, config.IngestStreamID(*cam))
	}
	return a.camMgr.ResumeRecording(ctx, cameraID)
}

func (a *App) pauseEventRecording(ctx context.Context, cameraID string) error {
	cam := a.camMgr.GetCameraConfig(cameraID)
	if cam != nil && a.recTasks != nil && a.camMgr.RecordsViaTask(*cam) {
		return a.recTasks.Stop(ctx, config.IngestStreamID(*cam), recorder.ReasonPlanInactive)
	}
	return a.camMgr.PauseRecording(ctx, cameraID)
}

// Start launches all service goroutines and blocks until a shutdown signal
// is received or the context is cancelled.
// mediaHTTPPlaybackAuth retains account authentication unless the operator
// explicitly disables it for embedded lalmax's direct HTTP playback routes.
// NVR API authentication, internal media controls, and publishing credentials
// are configured separately and remain unchanged.
func mediaHTTPPlaybackAuth(
	cfg config.MediaConfig,
	userAuth func(http.Handler) http.Handler,
) func(http.Handler) http.Handler {
	if cfg.HTTPPlayAuthEnabled != nil && !*cfg.HTTPPlayAuthEnabled {
		return nil
	}
	return userAuth
}

func newInternalMediaControlAuth(
	token string,
	userAuth func(http.Handler) http.Handler,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			supplied := r.Header.Get("X-Lalmax-Internal-Token")

			host, _, err := net.SplitHostPort(r.RemoteAddr)
			remoteIP := net.ParseIP(host)

			if err == nil &&
				remoteIP != nil &&
				remoteIP.IsLoopback() &&
				supplied != "" &&
				subtle.ConstantTimeCompare(
					[]byte(supplied),
					[]byte(token),
				) == 1 {
				next.ServeHTTP(w, r)
				return
			}

			userAuth(next).ServeHTTP(w, r)
		})
	}
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------

func main() {
	// A strictly one-shot authenticated worker reads a private pipe and never
	// loads the NVR configuration or starts HTTP/media management services.
	if len(os.Args)==2 && os.Args[1]==transcode.IsolatedWorkerArg {
		if err:=transcode.RunIsolatedWorker(os.Stdin);err!=nil {os.Exit(78)}
		return
	}
	// Dispatch CLI subcommands before flag parsing
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "health":
			cmdHealth()
		case "init":
			cmdInit()
		case "hash-password":
			cmdHashPassword()
		case "encrypt-config":
			cmdEncryptConfig()
		}
	}

	// Setup initial logger before config load
	logger := authmw.SetupLogger("info", "text")
	slog.SetDefault(logger)

	flag.Parse()

	if *version {
		fmt.Printf("lalmax-nvr version %s\n", appVersion)
		os.Exit(0)
	}

	// Load and validate config. A setup relocation marker may point this
	// process at the canonical config inside the selected data directory.
	effectiveConfigPath := resolveConfigPath(*configPath)
	config.SetWebEncryptionKeyFile(effectiveConfigPath + ".encryption-key")
	cfg, err := config.Load(effectiveConfigPath)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Error("config", "error", err)
			os.Exit(1)
		}
		// Auto-initialize: config file not found, generate defaults
		slog.Info("config file not found, auto-initializing with defaults", "path", effectiveConfigPath)
		cfg = autoInitConfig(effectiveConfigPath)
	}
	// Fix Docker storage path mismatch: if running in Docker but config has
	// the non-Docker default /var/lib/lalmax-nvr, auto-fix to /data.
	if dockerDir := dockerStorageDir(); dockerDir != "" {
		if cfg.Storage.RootDir == "/var/lib/lalmax-nvr" || cfg.Storage.RootDir == "" {
			slog.Warn("auto-fixing storage.root_dir for Docker environment",
				"old", cfg.Storage.RootDir, "new", dockerDir)
			cfg.Storage.RootDir = dockerDir
			if err := config.Save(effectiveConfigPath, cfg); err != nil {
				slog.Warn("failed to save auto-fixed config", "error", err)
			}
		}
	}

	if err := config.Validate(cfg); err != nil {
		slog.Error("config validation", "error", err)
		os.Exit(1)
	}

	// Reconfigure logger with user settings after config load
	logger = authmw.SetupLogger(cfg.Observability.LogLevel, cfg.Observability.LogFormat)
	slog.SetDefault(logger)

	// Create config watcher for external change detection and hot-reload
	watcher, err := config.NewWatcher(cfg, effectiveConfigPath)
	if err != nil {
		slog.Warn("failed to create config watcher", "error", err)
	}

	app, err := NewApp(cfg, effectiveConfigPath)
	if err != nil {
		slog.Error("init", "error", err)
		os.Exit(1)
	}
	app.watcher = watcher

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx); err == errRestartRequested {
		slog.Info("restarting lalmax-nvr after initial setup")
		if err := restartProcessInPlace(os.Args[0], os.Args, os.Environ()); err != nil {
			slog.Error("service restart failed", "error", err)
			os.Exit(1)
		}
	} else if err != nil {
		slog.Error("run", "error", err)
		os.Exit(1)
	}
}

func newMediaEngine(cfg *config.Config, internalToken string, opts ...interface{}) (media.Engine, error) {
	if cfg.Media.Mode == "http" {
		return media.NewLalmaxHTTP(media.LalmaxHTTPConfig{
			BaseURL:   cfg.Media.LalmaxHTTPAddr,
			PublicURL: cfg.Media.LalmaxPublicURL,
			RTMPPort:  cfg.Media.RTMPPort,
			RTSPPort:  cfg.Media.RTSPPort,
			HTTPPort:  cfg.Media.HTTPPort,
		})
	}

	// Extract lalmax server options from variadic args
	var svrOpts []interface{}
	for _, o := range opts {
		svrOpts = append(svrOpts, o)
	}

	emb, err := media.NewEmbeddedLalmax(media.EmbeddedLalmaxConfig{
		HTTPAddr:              cfg.Media.LalmaxHTTPAddr,
		PublicURL:             cfg.Media.LalmaxPublicURL,
		ConfigPath:            cfg.Media.LalmaxConfigPath,
		InternalAuthToken:     internalToken,
		RTMPPort:              cfg.RTMP.Port,
		RTMPListenAddr:        cfg.Media.RTMPListenAddr,
		RTSPPort:              cfg.Media.RTSPPort,
		HTTPPort:              cfg.Media.HTTPPort,
		RTMPEnabled:           cfg.RTMP.Enabled != nil && *cfg.RTMP.Enabled,
		SRTPort:               cfg.SRT.Port,
		SRTEnabled:            cfg.SRT.Enabled != nil && *cfg.SRT.Enabled,
		HLSEnabled:            cfg.IsHLSEnabled(),
		DLNAEnabled:           cfg.DLNA.Enabled != nil && *cfg.DLNA.Enabled,
		HLSOnDemand:           cfg.IsHLSOnDemand(),
		HLSIdleTimeoutMs:      int(cfg.HLSIdleTimeout() / time.Millisecond),
		LalFragmentDurationMs: cfg.HLS.LalFragmentDurationMs,
		LalFragmentNum:        cfg.HLS.LalFragmentNum,
		LalCleanupMode:        cfg.HLS.LalCleanupMode,
		LalUseMemory:          cfg.HLS.LalUseMemory,
		LalmaxSegmentCount:    cfg.HLS.SegmentCount,
		LalmaxSegmentDuration: cfg.HLS.LalmaxSegmentDuration,
		LalmaxPartDuration:    cfg.HLS.LalmaxPartDuration,
		RTSPAuthEnable:        cfg.Media.RTSPAuthEnable,
		RTSPDisableNativeAuth: !cfg.Media.RTSPPublishTokenAuthEnabled() && !cfg.Media.RTSPAuthEnable,
		RTSPAuthMethod:        cfg.Media.RTSPAuthMethod,
		RTSPUsername:          cfg.Media.RTSPUsername,
		RTSPPassword:          cfg.Media.RTSPPassword,
		LalLogLevel:           cfg.Observability.LogLevel,
		HTTPTSGOPNum:          cfg.DLNA.GopCache,
	}, toLalMaxOpts(svrOpts)...)
	if err != nil {
		return nil, err
	}
	return emb, nil
}

func toLalMaxOpts(opts []interface{}) []lalmaxserver.LalMaxServerOption {
	var result []lalmaxserver.LalMaxServerOption
	for _, o := range opts {
		if opt, ok := o.(lalmaxserver.LalMaxServerOption); ok {
			result = append(result, opt)
		}
	}
	return result
}
