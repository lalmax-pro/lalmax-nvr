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
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	_ "net/http/pprof"

	"github.com/lalmax-pro/lalmax-nvr/internal/ai"
	"github.com/lalmax-pro/lalmax-nvr/internal/ai/webhook"
	"github.com/lalmax-pro/lalmax-nvr/internal/api"
	coreauth "github.com/lalmax-pro/lalmax-nvr/internal/auth"
	"github.com/lalmax-pro/lalmax-nvr/internal/autodiscover"
	"github.com/lalmax-pro/lalmax-nvr/internal/ban"
	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/cleanup"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/dlna"
	"github.com/lalmax-pro/lalmax-nvr/internal/docsportal"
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
	ui "github.com/lalmax-pro/lalmax-nvr/internal/ui"
	"github.com/lalmax-pro/lalmax-nvr/internal/upload"
	"github.com/lalmax-pro/lalmax-nvr/internal/voip"
	"github.com/lalmax-pro/lalmax-nvr/internal/webdav"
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
	ota      *otaRuntime
	writers  sync.WaitGroup
	cancel   context.CancelFunc
	stopping atomic.Bool
	stopOnce sync.Once
	stopErr  error
}

// NewApp constructs the application with all dependencies initialized in
// correct order. It opens the database, runs migrations, creates storage
// and all managers but does NOT start any goroutines — call Start() for that.
func NewApp(cfg *config.Config, configPath string) (*App, error) {
	if err := cfg.Media.ValidateRTSPAuth(); err != nil {
		return nil, fmt.Errorf("invalid media config: %w", err)
	}
	a := &App{
		cfg:        cfg,
		configPath: configPath,
	}

	// Step 0: Ensure storage root directory exists
	if err := os.MkdirAll(cfg.Storage.RootDir, 0755); err != nil {
		return nil, fmt.Errorf("create storage dir %s: %w", cfg.Storage.RootDir, err)
	}
	ota, err := loadOTARuntime(cfg, configPath)
	if err != nil {
		return nil, err
	}
	a.ota = ota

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
		db.Close()
		return nil, fmt.Errorf("db init: %w", err)
	}
	if err := camera.SyncCamerasFromStorage(ctx, cfg, db, configPath); err != nil {
		db.Close()
		return nil, fmt.Errorf("sync cameras from storage: %w", err)
	}
	a.eventBus = event.NewEventBus(128)
	a.eventArchive = event.NewArchiver(a.eventBus, db)

	// Step 2: Metrics
	a.metrics = metrics.NewMetrics()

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
		if current := slog.Default(); current.Handler() != nil {
			slog.SetDefault(slog.New(remotelog.MultiHandler(current.Handler(), rh)))
		} else {
			slog.SetDefault(slog.New(rh))
		}
	}

	// Step 3: Storage manager
	store, err := storage.NewManager(cfg.Storage.RootDir, a.metrics)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("storage: %w", err)
	}
	a.store = store

	// A trial boot must retain source and trial media until the transaction
	// commits or the updater rolls back.
	if !a.ota.inTrial() {
		if err := store.CleanupTempFiles(); err != nil {
			slog.Warn("temp cleanup", "error", err)
		}
		if err := db.CleanupIncomplete(ctx); err != nil {
			slog.Warn("incomplete cleanup", "error", err)
		}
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
		db.Close()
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
		db.Close()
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
		db.Close()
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
		db.Close()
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
				db.Close()
				return nil, fmt.Errorf("gb28181 config: %w", err)
			}
			gbCfg.ApplyDefaults()
			gbSvr, err := gb28181.NewServerChecked(gbCfg, engine, db)
			if err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("start GB28181 SIP listeners: %w", err)
			}
			a.gb28181Svr = gbSvr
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
		db.Close()
		return nil, fmt.Errorf("cleanup: %w", err)
	}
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
		db.Close()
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
			_ = db.Close()
			return nil, fmt.Errorf("initialize SFU: %w", err)
		}
	}

	// Step 12: Build HTTP router
	router := a.buildRouter()
	a.httpServer = &http.Server{
		Addr: cfg.Server.Listen,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a.stopping.Load() {
				http.Error(w, "service is stopping", http.StatusServiceUnavailable)
				return
			}
			if !a.ota.allowRequest(r) {
				http.Error(w, "service is in upgrade maintenance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}),
	}

	return a, nil
}

// RestartGB28181 restarts the GB28181 SIP server with new configuration.
func (a *App) RestartGB28181(ctx context.Context, cfg *config.GB28181Config) error {
	a.gb28181Mu.Lock()
	defer a.gb28181Mu.Unlock()
	if a.gbWHEPHook != nil {
		a.gbWHEPHook.SetEnabled(false)
	}
	// Dispose old server
	if a.gb28181Svr != nil {
		a.gb28181Svr.Stop()
		a.gb28181Svr = nil
	}

	// If disabled, just stop
	enabled := cfg.Enabled != nil && *cfg.Enabled
	if !enabled {
		slog.Info("GB28181 disabled")
		return nil
	}

	// Validate config
	if cfg.ID == "" {
		slog.Warn("GB28181 enabled but id is empty, skipping")
		return nil
	}

	// Convert config
	gbCfg := &gb28181.Config{
		Enabled:         enabled,
		Host:            cfg.Host,
		Port:            cfg.Port,
		ID:              cfg.ID,
		Password:        cfg.Password,
		MediaIP:         cfg.MediaIP,
		MediaPort:       cfg.MediaPort,
		StandardVersion: cfg.StandardVersion,
	}
	if err := gbCfg.Validate(); err != nil {
		return fmt.Errorf("gb28181 config: %w", err)
	}
	gbCfg.ApplyDefaults()

	// Create new server
	gbSvr, err := gb28181.NewServerChecked(gbCfg, a.mediaEngine, a.db)
	if err != nil {
		return fmt.Errorf("restart GB28181 SIP listeners: %w", err)
	}
	a.gb28181Svr = gbSvr
	if a.gbWHEPHook != nil {
		a.gbWHEPHook.SetEnabled(cfg.WHEPOnDemandEnabled)
	}

	slog.Info("GB28181 SIP server restarted", "port", cfg.Port, "id", cfg.ID)
	return nil
}

func (a *App) CurrentGB28181Server() *gb28181.Server {
	return a.gb28181Svr
}

// buildRouter constructs the chi router with all routes mounted.
func (a *App) buildRouter() http.Handler {
	cfg := a.cfg

	cloudProxy := api.NewLocalXiaomiAuth(cfg)
	handler := api.NewHandler(a.db, a.store, a.authMW, cfg, a.camMgr, a.configPath, a.mergeMgr, cloudProxy)
	handler.SetUpgradeManager(a.upgradeManager())
	if a.ota != nil {
		handler.SetDatabaseMigrationGuard(a.beginDatabaseMigration)
	}
	if a.sfuRuntime != nil {
		handler.SetSFUBridgeRegistry(a.sfuRuntime.registry)
		handler.SetSFURoomManager(a.sfuRuntime.roomAdmin)
		handler.SetSFUSignaling(a.sfuRuntime.signal)
		handler.SetSFUTicketIssuer(a.sfuRuntime.tickets)
	}
	// Capture runtime configuration at bootstrap; changes to executable paths or
	// media listener settings require a restart before starting new transcodes.
	transcodeCfg := *cfg
	transcodeCfg.RTMP.Enabled = cloneBool(cfg.RTMP.Enabled)
	transcodeCfg.RTMP.StreamKeys = cloneStringMap(cfg.RTMP.StreamKeys)
	transcodeCfg.Auth.PlaybackTokens = make(map[string]string, len(cfg.Auth.PlaybackTokens))
	for id, token := range cfg.Auth.PlaybackTokens {
		transcodeCfg.Auth.PlaybackTokens[id] = token
	}
	// Restore trusted physical identities before requests or publishers can run.
	if ids, err := a.db.ListTranscodeOutputIDs(context.Background()); err != nil {
		slog.Error("load internal output registry failed")
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "internal media registry unavailable", http.StatusServiceUnavailable)
		})
	} else {
		for _, id := range ids {
			a.mediaAuth.RestoreInternalStream(id)
		}
	}
	adapter := &media.TranscodeAdapter{
		Engine: a.mediaEngine, Auth: a.mediaAuth, Config: &transcodeCfg,
		RegisterOutput: a.db.RegisterTranscodeOutput,
		StopDerivedRecording: func(ctx context.Context, outputID string) error {
			if a.recTasks == nil {
				return nil
			}
			return a.recTasks.Stop(ctx, outputID, recorder.ReasonStreamDown)
		},
	}
	a.transcodeAdapter = adapter
	executor := &transcode.BackendExecutor{Adapter: adapter, Config: cfg.Transcoding}
	a.transcodeManager = transcode.NewManager(context.Background(), executor, cfg.Transcoding.MaxConcurrent)
	a.transcodeManager.SetMaintenance(a.maintenancePending)
	a.transcodeService = transcode.NewService(a.db, a.transcodeManager, handler.TranscodeProbeService(), cfg.Transcoding)
	handler.SetTranscodeService(a.transcodeService)
	handler.SetTranscodePlayback(adapter)
	handler.SetTranscodePlaybackAuthorization(a.mediaAuth)
	handler.SetDerivedRecorder(a.recTasks)
	if a.relayMgr != nil {
		a.relayMgr.SetDerivedResolver(func(ctx context.Context, sourceID, jobID string) (string, string, error) {
			source, physicalID, err := a.transcodeService.PlaybackTarget(ctx, sourceID, jobID)
			if err != nil {
				return "", "", err
			}
			play, err := adapter.DerivedPlayURL(ctx, source, physicalID, "rtmp")
			if err != nil || play == nil || play.URL == "" {
				return "", "", fmt.Errorf("derived RTMP endpoint unavailable")
			}
			return physicalID, play.URL, nil
		}, a.mediaAuth.InternalPlaybackRequired)
	}
	if a.mediaAuth != nil {
		handler.SetInternalMediaStreamCheck(a.mediaAuth.InternalPlaybackRequired)
	}
	handler.SetServiceLogPath(authmw.ResolveServiceLogPath())
	if a.dlna != nil {
		handler.SetDLNAApply(a.dlna.Apply)
	}
	if a.iptvSvc == nil {
		var puller media.HLSPuller
		if a.mediaEngine != nil {
			a.hlsPuller = media.NewHLSPullManager(a.mediaEngine)
			a.hlsPuller.SetSessionCallback(a.historyMgr.RecordHLSPullSessionState)
			a.hlsPuller.SetPullErrorCallback(a.historyMgr.RecordHLSPullAttemptError)
			a.hlsPuller.SetMaxTasks(a.cfg.IPTV.MaxConcurrentPulls)
			puller = a.hlsPuller
		}
		a.iptvSvc = iptv.NewService(a.db, puller)
	}
	if a.iptvSvc != nil {
		handler.SetIPTVService(a.iptvSvc)
	}
	if a.embySvc == nil {
		var puller media.HLSPuller
		if a.mediaEngine != nil {
			if a.hlsPuller == nil {
				a.hlsPuller = media.NewHLSPullManager(a.mediaEngine)
				a.hlsPuller.SetSessionCallback(a.historyMgr.RecordHLSPullSessionState)
				a.hlsPuller.SetPullErrorCallback(a.historyMgr.RecordHLSPullAttemptError)
				a.hlsPuller.SetMaxTasks(a.cfg.IPTV.MaxConcurrentPulls)
			}
			puller = a.hlsPuller
		}
		a.embySvc = emby.NewService(a.db, puller)
		if err := a.embySvc.Recover(context.Background()); err != nil {
			slog.Warn("Emby publication recovery failed", "error", err)
		}
	}
	handler.SetEmbyService(a.embySvc)
	a.apiHandler = handler
	handler.SetMultiUserAuthMW(a.multiUserMW)
	handler.SetRestartFunc(func() {
		go a.restartProcess()
	})
	handler.SetLocalTraceEnabled(func(enabled bool) {
		if a.otelProvider != nil {
			a.otelProvider.SetLocalTraceEnabled(enabled)
		}
	})

	// Wire streaming managers
	handler.SetMediaEngine(a.mediaEngine)
	handler.SetRecordingPlanner(a.recPlanner)
	if a.gb28181Svr != nil {
		handler.SetGB28181Server(a.gb28181Svr)
		handler.SetGB28181ServerInstance(a.gb28181Svr)
	}
	if a.jt808Svr != nil {
		handler.SetJT808Server(a.jt808Svr)
	}
	handler.SetGB28181Restarter(a)
	handler.SetVoIPRestarter(a)
	handler.SetWSManager(a.media.WS())
	if a.groupWriter != nil {
		handler.SetGroupStreamSource(a.groupWriter)
	}
	handler.SetHealthManager(a.healthMgr)
	handler.SetStabilityProvider(a.healthMgr)
	handler.SetAutoDiscoverApply(func(cfg config.AutoDiscoverConfig) {
		if a.autoDiscover == nil {
			return
		}
		parent := a.startCtx
		if parent == nil {
			parent = context.Background()
		}
		a.autoDiscover.Apply(parent, cfg)
	})
	if a.banMgr != nil {
		handler.SetBanManager(a.banMgr)
	}
	if a.watcher != nil {
		handler.SetConfigWatcher(a.watcher)
	}

	// Wire AI Manager
	aiMgr := ai.NewManager(cfg.AI)
	handler.SetAIDetectionPublisher(func(result webhook.DetectionResult) {
		detections := make([]event.AIDetectionObject, 0, len(result.Detections))
		for _, detection := range result.Detections {
			detections = append(detections, event.AIDetectionObject{
				Label: detection.Label, Confidence: detection.Confidence, Box: detection.Box,
				TrackID: detection.TrackID, ZoneID: detection.ZoneID,
			})
		}
		a.eventBus.Publish(context.Background(), event.TopicAIDetection, event.AIDetection{
			CameraID: result.CameraID, PTS: result.PTS, Timestamp: result.Timestamp, Detections: detections,
		})
	})
	if a.db != nil {
		aiMgr.SetStore(a.db)
	}
	handler.SetAIManager(aiMgr)
	if a.relayMgr != nil {
		handler.SetRelayManager(a.relayMgr)
	}

	// Create and populate StreamRegistry for protocol discovery
	reg := api.NewStreamRegistry()
	if a.mediaEngine != nil {
		hlsCodecs := []model.Format{model.FormatH264, model.FormatH265}
		if cfg.IsHLSEnabled() {
			reg.Register(&api.StaticStreamHandler{Protocol: "hls", Codecs: hlsCodecs})
			if cfg.HLS.LowLatency {
				reg.Register(&api.StaticStreamHandler{Protocol: "ll-hls", Codecs: hlsCodecs})
			} else {
				reg.Register(&api.ConditionalStaticStreamHandler{
					StaticStreamHandler: api.StaticStreamHandler{Protocol: "ll-hls", Codecs: hlsCodecs},
					Available:           false,
					Reason:              "Enable low-latency HLS in Settings",
				})
			}
		} else {
			reg.Register(&api.ConditionalStaticStreamHandler{
				StaticStreamHandler: api.StaticStreamHandler{Protocol: "hls", Codecs: hlsCodecs},
				Available:           false,
				Reason:              "Enable HLS in Settings",
			})
			reg.Register(&api.ConditionalStaticStreamHandler{
				StaticStreamHandler: api.StaticStreamHandler{Protocol: "ll-hls", Codecs: hlsCodecs},
				Available:           false,
				Reason:              "Enable HLS in Settings",
			})
		}
		reg.Register(&api.StaticStreamHandler{
			Protocol: "webrtc",
			Codecs:   []model.Format{model.FormatH264, model.FormatH265},
		})
		reg.Register(&api.StaticStreamHandler{
			Protocol: "flv",
			Codecs:   []model.Format{model.FormatH264, model.FormatH265},
		})
		reg.Register(&api.StaticStreamHandler{
			Protocol: "ws-flv",
			Codecs:   []model.Format{model.FormatH264, model.FormatH265},
		})
		// HTTP fMP4 stream handler is available when media engine is enabled
		reg.Register(&api.StaticStreamHandler{
			Protocol: "rtsp",
			Codecs:   []model.Format{model.FormatH264, model.FormatH265},
		})
		if cfg.IsWHIPEnabled() {
			reg.Register(&api.StaticStreamHandler{
				Protocol: "whip",
				Codecs:   []model.Format{model.FormatH264, model.FormatH265},
			})
		} else {
			reg.Register(&api.ConditionalStaticStreamHandler{
				StaticStreamHandler: api.StaticStreamHandler{
					Protocol: "whip",
					Codecs:   []model.Format{model.FormatH264, model.FormatH265},
				},
				Available: false,
				Reason:    "Enable WHIP ingest in Settings",
			})
		}
		reg.Register(&api.FMP4StreamHandler{})
	}
	// WebSocket stream handler is always available
	reg.Register(&api.WSStreamHandler{})
	handler.SetStreamRegistry(reg)

	// WebDAV
	var davHandler http.Handler
	if cfg.WebDAV.Enabled != nil && *cfg.WebDAV.Enabled {
		davSrv := webdav.NewServer(a.store, cfg.WebDAV.PathPrefix, a.authMW, a.db, cfg.WebDAV.ReadWrite)
		davHandler = davSrv.Handler()
	}

	// Upload handler
	uploadHandler := upload.NewHandler(a.store, a.db, 100<<20) // 100MB max

	// Register WebDAV methods with chi so it doesn't reject them as 405.
	chi.RegisterMethod("PROPFIND")
	chi.RegisterMethod("MKCOL")
	chi.RegisterMethod("LOCK")
	chi.RegisterMethod("UNLOCK")
	chi.RegisterMethod("COPY")
	chi.RegisterMethod("MOVE")

	r := chi.NewRouter()
	r.Use(authmw.RequestLogger(slog.Default(), "/api/health", "/api/readyz", "/api/observability/api", "/api/service-logs", "/api/service-logs/stream"))
	r.Use(middleware.Recoverer)
	r.Use(authmw.SecurityHeaders)
	r.Use(authmw.COOPHeaders)

	// Use dedicated metrics credentials when configured; otherwise require the
	// same credentials as the NVR API.
	if cfg.MetricsAuth.IsConfigured() {
		metricsAuthMW, _ := authmw.NewAuthMiddleware(authmw.AuthProvider{
			GetUsername: func() string { return cfg.MetricsAuth.Username },
			GetHash:     func() string { return cfg.MetricsAuth.PasswordHash },
		}, cfg.MetricsAuth.Password)
		r.With(metricsAuthMW).Handle("/metrics", promhttp.HandlerFor(a.metrics.Registry, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError}))
	} else {
		r.With(a.authMW).Handle("/metrics", promhttp.HandlerFor(a.metrics.Registry, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError}))
	}

	r.Get("/docs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs/", http.StatusFound)
	})
	r.Handle("/docs/", http.StripPrefix("/docs/", http.FileServer(http.FS(docsportal.FS))))

	r.Mount("/", handler.Routes())

	// WebDAV
	if davHandler != nil {
		r.Mount(cfg.WebDAV.PathPrefix, davHandler)
	}

	// Upload routes (authenticated)
	r.Group(func(r chi.Router) {
		r.Use(a.authMW)
		uploadHandler.RegisterRoutes(r)
	})

	// Static UI — serve from embedded filesystem
	staticContent, err := fs.Sub(ui.StaticFS, "static")
	if err != nil {
		slog.Error("static fs", "error", err)
		os.Exit(1)
	}
	fileServer := http.FileServer(http.FS(staticContent))
	// Static files served without auth — SPA handles login flow client-side.
	// All sensitive data is protected via API endpoints in handler.Routes().
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileServer.ServeHTTP(w, r)
	}))

	return r
}

// restartProcess performs a graceful in-place process restart. Using exec
// keeps the PID stable, which is important for scripts/unix/start.sh and
// systemd-style supervisors that track the service by PID.
func (a *App) restartProcess() {
	// Give the setup response time to reach the browser before stopping HTTP.
	time.Sleep(300 * time.Millisecond)
	if err := a.Stop(); err != nil {
		slog.Error("service restart shutdown failed", "error", err)
		os.Exit(1)
	}
	slog.Info("restarting lalmax-nvr after initial setup")
	if err := restartProcessInPlace(os.Args[0], os.Args, os.Environ()); err != nil {
		slog.Error("service restart failed", "error", err)
		os.Exit(1)
	}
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
		a.groupWriter.SetMaintenance(a.maintenancePending)
		a.camMgr.SetGroupWriter(a.groupWriter)
	}
	tasks := recorder.NewTaskManager(a.mediaEngine, a.store, a.db, a.metrics, a.eventBus, segDur)
	tasks.SetMaintenance(a.maintenancePending)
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
func (a *App) Start() error {
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.startCtx = ctx
	if a.sfuRuntime != nil {
		a.sfuRuntime.Start(ctx)
	}
	if a.jt808Svr != nil {
		if err := a.jt808Svr.Start(); err != nil {
			cancel()
			return fmt.Errorf("start JT808 signaling: %w", err)
		}
	}

	if a.cfg != nil && a.cfg.VoIP.Enable {
		if err := a.RestartVoIP(ctx, &a.cfg.VoIP); err != nil {
			cancel()
			if a.jt808Svr != nil {
				a.jt808Svr.Stop()
			}
			return fmt.Errorf("start VoIP signaling: %w", err)
		}
	}

	// Recording plans are the only thing that starts recording. Load them before
	// the camera manager starts so its first decision already sees them.
	if err := a.recPlanner.Refresh(ctx); err != nil {
		slog.Error("failed to load recording plans", "error", err)
	}
	a.camMgr.SetRecordingDecision(a.recPlanner.ShouldRecord)
	a.camMgr.SetRecordingModeSource(a.recPlanner.Mode)
	a.camMgr.SetMaintenance(a.maintenancePending)

	// Start camera manager
	a.runWriter(func() {
		if err := a.camMgr.Start(ctx); err != nil {
			slog.Error("camera manager", "error", err)
		}
	})

	// Start recording scheduler: any lalmax stream with an active plan gets a record task.
	recSched := recorder.NewRecordingScheduler(a.db)
	a.recSched = recSched
	recSched.SetPlanner(a.recPlanner)
	recSched.SetTasks(a.recTasks)
	recSched.SetMaintenance(a.maintenancePending)
	recSched.SetEventActive(a.eventActive)
	recSched.SetAliveStreams(a.aliveRecordingStreams)
	a.camMgr.SetStreamEventsRestored(recSched.ReconcileNow)
	if a.groupWriter != nil {
		recSched.SetWriteSwitch(func(streamID string, want bool) bool {
			cam := a.camMgr.CameraByStream(streamID)
			if cam == nil || !a.groupWriter.Covers(*cam) {
				return false
			}
			a.groupWriter.SetWriting(cam.ID, want)
			a.groupWriter.AttachCamera(*cam)
			return true
		})
		go a.groupWriter.Run(ctx)
	}
	if a.iptvSvc != nil {
		recSched.SetSourceReconciler(a.iptvSvc.ReconcileSources)
		a.iptvSvc.StartRefreshLoop(ctx)
	}
	recSched.Start(ctx)
	if a.apiHandler != nil {
		a.apiHandler.SetRecordingReconciler(func(context.Context) { recSched.ReconcileNow() })
	}

	if a.autoDiscover != nil {
		go func() {
			if err := a.autoDiscover.Start(ctx); err != nil {
				slog.Error("auto-discover", "error", err)
			}
		}()
	}

	// Start health manager (optional, after camera manager)
	if a.healthMgr != nil {
		if err := a.healthMgr.Start(ctx); err != nil {
			slog.Error("health manager", "error", err)
		}
	}

	if a.eventArchive != nil {
		a.runWriter(func() { a.eventArchive.Start(ctx) })
	}

	// Start merge manager
	a.runWriter(func() {
		if a.ota.waitForCommit(ctx) && a.cfg.Merge.Enabled {
			a.mergeMgr.Run(ctx)
			slog.Info("merge-manager stopped")
		}
	})
	a.runWriter(func() {
		if a.ota.waitForCommit(ctx) && a.cfg.Merge.IsRollingEnabled() {
			coord := merge.NewRollingCoordinator(a.mergeMgr, func() config.MergeConfig { return a.cfg.Merge }, a.eventBus)
			coord.Start(ctx)
			slog.Info("rolling-merge stopped")
		}
	})

	// Start cleanup manager
	a.runWriter(func() {
		if a.ota.waitForCommit(ctx) {
			a.cleanupMgr.Run(ctx)
		}
	})

	// Start MQTT client (optional)
	if a.mqttClient != nil {
		go func() {
			if err := a.mqttClient.Start(ctx); err != nil {
				slog.Error("mqtt", "error", err)
			}
		}()
	}

	// Start FTP server (optional)
	if a.ftpServer != nil {
		a.ftpServer.SetMaintenance(a.maintenancePending)
		go func() {
			if !a.ota.waitForCommit(ctx) {
				return
			}
			if err := a.ftpServer.Start(ctx); err != nil {
				slog.Error("ftp", "error", err)
			}
		}()
	}

	if a.transcodeService != nil {
		a.runWriter(func() { a.transcodeService.Run(ctx) })
		if a.apiHandler != nil {
			a.runWriter(func() { a.apiHandler.RunHAPreload(ctx) })
		}
	}

	// Start media runtime (optional protocols live behind this boundary)
	if a.media != nil {
		go func() {
			if err := a.media.Start(ctx); err != nil {
				slog.Error("media runtime", "error", err)
			}
		}()
	}
	// Reconcile history from the previous process before starting the media
	// engine, which may restore publishers immediately during startup.
	if a.historyMgr != nil {
		if err := a.historyMgr.Start(ctx); err != nil {
			slog.Error("stream history manager", "error", err)
		}
	}
	if a.mediaEngine != nil {
		a.runWriter(func() {
			if err := a.mediaEngine.Start(ctx); err != nil {
				slog.Error("media engine", "error", err)
				return
			}
			if ctx.Err() == nil && a.apiHandler != nil {
				a.apiHandler.RestoreCreatedPulls(ctx)
			}
			recSched.ReconcileNow()
		})

		// Wire RTMP ingest via lalmax
		if a.cfg.RTMP.Enabled != nil && *a.cfg.RTMP.Enabled {
			resolver := func(streamName string) (string, bool) {
				return streamName, true
			}

			a.rtmpIngest = media.NewRTMPIngestHandler(a.mediaEngine, resolver, nil, nil)
			if err := a.rtmpIngest.Start(ctx); err != nil {
				slog.Warn("rtmp ingest handler failed to start", "error", err)
			}
		}

		// Wire SRT ingest via lalmax
		if a.cfg.SRT.Enabled != nil && *a.cfg.SRT.Enabled {
			srtResolver := func(streamName string) (string, bool) {
				streamName = media.SRTStreamName(streamName)
				for _, cam := range a.cfg.Cameras {
					if cam.ID == streamName || config.IngestStreamID(cam) == streamName {
						return cam.ID, true
					}
				}
				return "", false
			}

			a.srtIngest = media.NewSRTIngestHandler(a.mediaEngine, srtResolver, nil, nil)
			if err := a.srtIngest.Start(ctx); err != nil {
				slog.Warn("srt ingest handler failed to start", "error", err)
			}
		}

		if a.cfg.IsWHIPEnabled() {
			keyToCamera := media.BuildReverseMap(a.cfg.WHIP.StreamKeys)
			whipResolver := func(streamName string) (string, bool) {
				if camID, ok := keyToCamera[streamName]; ok {
					return camID, true
				}
				for _, cam := range a.cfg.Cameras {
					if cam.ID == streamName {
						return cam.ID, true
					}
				}
				return "", false
			}
			a.whipIngest = media.NewWHIPIngestHandler(a.mediaEngine, whipResolver, nil, nil)
			if err := a.whipIngest.Start(ctx); err != nil {
				slog.Warn("whip ingest handler failed to start", "error", err)
			}
		}

		// Start stream event monitoring (stops/starts recorders based on lalmax stream status)
		a.runWriter(func() { a.camMgr.MonitorStreamEvents(ctx) })
	}

	if a.dlna != nil && a.dlna.Enabled() {
		if err := a.dlna.Start(ctx); err != nil {
			slog.Warn("DLNA service failed to start", "error", err)
		}
	}

	// Register before the listener accepts connections. A SIGTERM that arrives
	// in the gap after Listen succeeds and before Notify is installed kills
	// the process instead of running graceful shutdown.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	listener, err := net.Listen("tcp", a.httpServer.Addr)
	if err != nil {
		return errors.Join(fmt.Errorf("start HTTP server: %w", err), a.Stop())
	}
	defer listener.Close()
	// Cancel long-lived viewers and event streams before the graceful HTTP
	// drain waits for them. The dedicated OTA probe has its own server.
	a.httpServer.BaseContext = func(net.Listener) context.Context { return ctx }
	if a.ota != nil {
		closeProbe, err := serveOTAProbe(a.ota.socket, a.otaRoutes())
		if err != nil {
			return errors.Join(fmt.Errorf("start local OTA probe: %w", err), a.Stop())
		}
		defer closeProbe()
		a.runWriter(func() { a.watchOTADependencies(ctx) })
	}

	// Start HTTP server
	serveErr := make(chan error, 1)
	go func() {
		slog.Info("lalmax-nvr listening", "version", appVersion, "addr", a.cfg.Server.Listen)
		if err := a.httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case sig := <-sigCh:
		slog.Info("received signal, shutting down", "signal", sig.String())
		return a.Stop()
	case err := <-serveErr:
		return errors.Join(fmt.Errorf("serve HTTP: %w", err), a.Stop())
	}
}

func (a *App) runWriter(run func()) {
	a.writers.Add(1)
	go func() {
		defer a.writers.Done()
		run()
	}()
}

// Stop gracefully shuts down all components in reverse dependency order
// with a 30-second timeout. Shutdown order:
//
//  1. HTTP server — stop accepting new requests
//  2. FTP server — close listener
//  3. MQTT client — disconnect from broker
//  4. WebDAV — handled via HTTP server shutdown
//  5. Cleanup manager — stopped via context cancellation
//  6. Merge manager — stopped via context cancellation
//  7. HLS manager — stop all active streams
//  8. Camera manager — stop all recorders
//  9. Storage (DB) — close connection
func (a *App) Stop() error {
	a.stopOnce.Do(func() {
		a.stopping.Store(true)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		a.stopErr = a.stop(ctx)
	})
	return a.stopErr
}

func (a *App) stop(shutdownCtx context.Context) error {
	done := make(chan error, 1)
	go func() {
		var shutdownErr error
		// Cancel context to signal all goroutines (FTP, cleanup, merge, MQTT)
		if a.cancel != nil {
			a.cancel()
		}

		log := authmw.ComponentLogger("server")
		log.Info("shutting down...")
		if a.transcodeManager != nil {
			if err := a.transcodeManager.Close(shutdownCtx); err != nil {
				log.Warn("transcoding shutdown incomplete", "error", err)
				shutdownErr = errors.Join(shutdownErr, fmt.Errorf("stop transcoding: %w", err))
			}
		}
		if a.sfuRuntime != nil {
			if err := a.sfuRuntime.Close(shutdownCtx); err != nil {
				log.Warn("SFU shutdown incomplete", "error", err)
			}
		}

		// 0. Remote log handler — flush remaining logs
		if a.remoteLogHandler != nil {
			log.Info("flushing remote log handler")
			a.remoteLogHandler.Close()
		}

		// Stop SSDP before the shared HTTP server.
		if a.dlna != nil {
			log.Info("stopping DLNA service")
			_ = a.dlna.Stop(shutdownCtx)
		}
		if a.iptvSvc != nil {
			log.Info("stopping IPTV module")
			a.iptvSvc.Stop()
		}
		if a.embySvc != nil {
			log.Info("stopping Emby module")
			a.embySvc.Stop()
		}

		// 1. HTTP server — stop accepting new requests
		log.Info("stopping HTTP server")
		if err := a.httpServer.Shutdown(shutdownCtx); err != nil {
			log.Warn("HTTP server shutdown error", "error", err)
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("drain HTTP: %w", err))
		}

		// 2. FTP server
		if a.ftpServer != nil {
			log.Info("stopping FTP server")
			if err := a.ftpServer.Drain(shutdownCtx); err != nil {
				shutdownErr = errors.Join(shutdownErr, fmt.Errorf("drain FTP: %w", err))
			}
		}

		if a.media != nil {
			log.Info("stopping media runtime")
			_ = a.media.Stop()
		}
		if a.historyMgr != nil {
			log.Info("stopping stream history manager")
			a.historyMgr.Stop()
		}
		if a.relayMgr != nil {
			log.Info("stopping relay manager")
			a.relayMgr.Stop()
		}
		if a.recSched != nil {
			log.Info("stopping recording scheduler")
			a.recSched.Stop()
			a.recSched = nil
		}
		if a.healthMgr != nil {
			log.Info("stopping health manager")
			a.healthMgr.Stop()
		}
		if a.eventMgr != nil {
			log.Info("stopping event recording manager")
			a.eventMgr.Stop()
		}
		if a.autoDiscover != nil {
			log.Info("stopping auto-discover")
			a.autoDiscover.Stop()
		}
		// Startup and stream callbacks may still add or close recorders while
		// consuming the last events. Wait before enumerating recorders to drain.
		a.writers.Wait()
		if a.apiHandler != nil {
			if err := a.apiHandler.DrainLocalVideoPlayers(shutdownCtx); err != nil {
				shutdownErr = errors.Join(shutdownErr, fmt.Errorf("stop local video publishers: %w", err))
			}
		}
		if a.recTasks != nil {
			log.Info("stopping record tasks")
			shutdownErr = errors.Join(shutdownErr, a.recTasks.Drain())
		}
		if a.groupWriter != nil {
			log.Info("stopping group recorder")
			shutdownErr = errors.Join(shutdownErr, a.groupWriter.Drain())
		}
		if a.rtmpIngest != nil {
			log.Info("stopping RTMP ingest handler")
			a.rtmpIngest.Stop()
		}
		if a.srtIngest != nil {
			log.Info("stopping SRT ingest handler")
			a.srtIngest.Stop()
		}
		if a.whipIngest != nil {
			log.Info("stopping WHIP ingest handler")
			a.whipIngest.Stop()
		}
		if a.gb28181Svr != nil {
			log.Info("stopping GB28181 SIP server")
			a.gb28181Svr.Stop()
		}
		if a.jt808Svr != nil {
			log.Info("stopping JT808 signaling server")
			a.jt808Svr.Stop()
		}
		a.stopVoIP()

		if a.mediaEngine != nil {
			log.Info("stopping media engine")
			if err := a.mediaEngine.Shutdown(shutdownCtx); err != nil {
				shutdownErr = errors.Join(shutdownErr, fmt.Errorf("stop media engine: %w", err))
			}
		}

		// 6. MQTT client
		if a.mqttClient != nil {
			log.Info("stopping MQTT client")
			if err := a.mqttClient.Stop(); err != nil {
				log.Warn("MQTT stop error", "error", err)
			}
		}

		// 4. WebDAV — no explicit stop needed (handler served by HTTP server)

		// 5. Cleanup manager — stopped via context cancellation above
		log.Info("cleanup manager stopped")

		// 6. Merge manager — stopped via context cancellation above
		log.Info("merge manager stopped")

		log.Info("stopping camera manager")
		shutdownErr = errors.Join(shutdownErr, a.camMgr.DrainStreamRecordings())
		if err := a.camMgr.Stop(); err != nil {
			log.Warn("camera manager stop error", "error", err)
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("stop camera manager: %w", err))
		}
		if a.otelProvider != nil {
			log.Info("flushing OpenTelemetry providers")
			if err := a.otelProvider.Shutdown(shutdownCtx); err != nil {
				log.Warn("OpenTelemetry shutdown error", "error", err)
			}
		}

		// 9. Storage (DB)
		log.Info("closing database")
		if err := a.db.Close(); err != nil {
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("close database: %w", err))
		}
		shutdownErr = errors.Join(shutdownErr, shutdownCtx.Err())
		if shutdownErr == nil {
			if err := a.ota.attestStop(); err != nil {
				shutdownErr = fmt.Errorf("record OTA shutdown receipt: %w", err)
			}
		}
		if shutdownErr == nil {
			log.Info("shutdown complete")
			log.Info("lalmax-nvr stopped")
		}

		done <- shutdownErr
	}()

	select {
	case err := <-done:
		return err
	case <-shutdownCtx.Done():
		authmw.ComponentLogger("server").Warn("shutdown timed out, forcing exit")
		return fmt.Errorf("graceful shutdown: %w", shutdownCtx.Err())
	}
}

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
	if len(os.Args) == 2 && os.Args[1] == transcode.IsolatedWorkerArg {
		if err := transcode.RunIsolatedWorker(os.Stdin); err != nil {
			os.Exit(78)
		}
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

	if err := app.Start(); err != nil {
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
