package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/ai"
	"github.com/lalmax-pro/lalmax-nvr/internal/ai/webhook"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/emby"
	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/homekit"
	"github.com/lalmax-pro/lalmax-nvr/internal/iptv"
	"github.com/lalmax-pro/lalmax-nvr/internal/jt808"
	"github.com/lalmax-pro/lalmax-nvr/internal/linkage"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/observability"
	"github.com/lalmax-pro/lalmax-nvr/internal/onvif"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/relay"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"github.com/lalmax-pro/lalmax-nvr/internal/voip"
)

var logger = slog.Default().With("component", "api")

var appStartTime = time.Now()

// mediaProxyClient is used for live HLS/FLV/fMP4/WebRTC proxying.
// Timeout is unset so long-lived streams are not killed; header wait is bounded
// on the Transport. DefaultClient is not used because it has no timeouts and
// shares an unbounded connection pool with the rest of the process.
var mediaProxyClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	},
}

// HealthCheck represents the result of a single health check.
type HealthCheck struct {
	Status  string `json:"status"` // "ok" | "warning" | "error"
	Message string `json:"message,omitempty"`
}

// HealthResponse is the authenticated detailed health response.
type HealthResponse struct {
	Status        string                 `json:"status"` // "ok" | "degraded" | "unhealthy"
	Checks        map[string]HealthCheck `json:"checks"`
	Uptime        string                 `json:"uptime"`
	StartTime     time.Time              `json:"start_time"`
	SetupRequired bool                   `json:"setup_required"`
	Cameras       *CameraHealthSummary   `json:"cameras,omitempty"`
}

// CameraHealthSummary provides aggregated camera health details.
type CameraHealthSummary struct {
	Total        int                  `json:"total"`
	Recording    int                  `json:"recording"`
	Reconnecting int                  `json:"reconnecting"`
	Error        int                  `json:"error"`
	Offline      int                  `json:"offline"`
	Stopped      int                  `json:"stopped"`
	Paused       int                  `json:"paused"`
	Unknown      int                  `json:"unknown"`
	Warning      int                  `json:"warning"`
	Details      []CameraHealthDetail `json:"details"`
}

// CameraHealthDetail is a per-camera summary included in authenticated health responses.
type CameraHealthDetail struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// SystemStats is the response from /api/stats/system.
type SystemStats struct {
	CPU       CPUStats     `json:"cpu"`
	Memory    MemoryStats  `json:"memory"`
	Network   NetworkStats `json:"network"`
	System    SystemInfo   `json:"system"`
	Uptime    string       `json:"uptime"`
	Timestamp int64        `json:"timestamp"`
}

type SystemInfo struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	CPUCores int    `json:"cpu_cores"`
}

type CPUStats struct {
	Total uint64 `json:"total"` // cumulative total jiffies
	Idle  uint64 `json:"idle"`  // cumulative idle jiffies
}

type MemoryStats struct {
	Total      uint64 `json:"total"`       // MemTotal bytes
	Available  uint64 `json:"available"`   // MemAvailable bytes
	ProcessRSS uint64 `json:"process_rss"` // NVR process RSS bytes
}

type NetworkStats struct {
	BytesSent uint64 `json:"bytes_sent"`
	BytesRecv uint64 `json:"bytes_recv"`
}

// capabilitiesResponse is the response for GET /api/capabilities.
type capabilitiesResponse struct {
	Ingest ingestCapabilities `json:"ingest"`
}

type ingestCapabilities struct {
	RTMP *protocolCapability `json:"rtmp,omitempty"`
	SRT  *protocolCapability `json:"srt,omitempty"`
}

type protocolCapability struct {
	Enabled bool `json:"enabled"`
	Port    int  `json:"port"`
}
type snapshotCache struct {
	data      []byte
	timestamp time.Time
}

// Handler holds dependencies for the REST API handlers.

type Handler struct {
	homeKit               *homekit.Manager
	sfuBridges            SFUBridgeRegistry
	sfuRooms              SFURoomManager
	sfuSignaling          http.Handler
	sfuTickets            SFUTicketIssuer
	sfuInvites            *sfuinvite.Store
	sfuGuestTickets       SFUGuestTicketIssuer
	sfuWHEPKey            []byte
	isInternalMediaStream func(string) bool
	transcodePlayback     derivedPlaybackProvider
	transcodePlaybackAuth transcodePlaybackAuthorization
	transcodeService      *transcode.Service
	derivedRecorder       *recorder.TaskManager
	transcodeProbe        *transcode.ProbeService
	homeAssistantMu       sync.Mutex
	homeAssistantWHEPKey  []byte
	voipSettingsMu        sync.Mutex
	gbSettingsMu          sync.Mutex
	xiaomiMu              sync.Mutex
	xiaomiAuthMu          sync.Mutex
	xiaomiChallenges      map[string]xiaomiChallenge
	xiaomiMotorDispatch   func(context.Context, string, string, int) error
	voipRestarter         VoIPRestarter
	db                    storage.APIRepository
	store                 *storage.Manager
	authMW                func(http.Handler) http.Handler
	multiUserMW           func(http.Handler) http.Handler
	config                *config.Config
	configWatcher         *config.Watcher
	restartFunc           func()
	restartOnce           sync.Once
	camMgr                *camera.CameraManager
	recPlanner            *recorder.RecordingPlanner
	reconcileRecording    func(context.Context)
	mediaEngine           media.Engine
	mediaProxy            *http.Client
	wsMgr                 media.WS
	groupStreamSource     interface {
		StreamInfo(string) (model.Format, []byte, []byte, []byte, *model.StreamHub, bool)
	}
	configPath             string
	captures               *snapshot.Manager
	snapshotMu             sync.RWMutex
	snapshots              map[string]*snapshotCache // cameraID -> cached snapshot
	mergeMgr               *merge.MergeManager
	healthMgr              HealthManager
	stabilityProvider      StabilityProvider
	cloudProxy             CloudAuthProxy
	streamRegistry         *StreamRegistry
	localVideos            localVideoPlayers
	aiManager              *ai.Manager
	aiDetectionPublisher   webhook.CallbackFunc
	aiDetectionPublisherID string
	onvifDiscover          func(ctx context.Context, timeout time.Duration) *onvif.DiscoveryResult
	onvifProbeDevice       func(ctx context.Context, host string, port int, timeout time.Duration) (*onvif.DiscoveredDevice, error)
	onvifNewClient         func(endpoint, username, password string) onvifDeviceClient
	banMgr                 BanManager
	gb28181Svr             GB28181StreamStatus
	gb28181Restarter       GB28181Restarter
	gb28181Server          *gb28181.Server
	gbLivePlayback         GBLivePlayback
	gbControls             gbplay.Controls
	jt808Server            jt808Signaling
	snapshotMgr            *camera.SnapshotManager
	relayMgr               *relay.Manager
	// readyzDiskUsage overrides disk probing for /api/readyz (tests only).
	readyzDiskUsage func() (total, used int64, err error)
	// goroutineCount is a test seam for the process-wide health metric.
	// A nil callback uses runtime.NumGoroutine, preserving production behavior.
	goroutineCount func() int
	// sysMetrics holds the in-memory ring buffer of periodic system metric samples.
	sysMetrics *sysMetricsHistory
	// streamMetrics holds per-stream ring buffers of periodic live metric samples.
	streamMetrics  *streamMetricsHistory
	trafficHistory *trafficHistory
	// apiObserver records low-cardinality API telemetry for OTel and the local dashboard.
	apiObserver       *observability.HTTPObserver
	autoDiscoverApply func(config.AutoDiscoverConfig)
	eventHub          *event.LiveHub
	linkage           *linkage.Engine
	logRing           *middleware.LogRing
	serviceLogPath    string
	dlnaApply         func(context.Context) error
	localTraceApply   func(bool)
	iptvSvc           *iptv.Service
	embySvc           *emby.Service
}

// GB28181StreamStatus reports active GB28181 play sessions for stream status overlay.
type GB28181StreamStatus interface {
	IsStreamPlaying(streamID string) bool
}

// GB28181Restarter restarts the GB28181 SIP server with new configuration.
type GB28181Restarter interface {
	RestartGB28181(ctx context.Context, cfg *config.GB28181Config) error
}

type VoIPRestarter interface {
	RestartVoIP(context.Context, *voip.Config) error
}

func (h *Handler) SetVoIPRestarter(r VoIPRestarter) { h.voipRestarter = r }

type GB28181ServerProvider interface {
	CurrentGB28181Server() *gb28181.Server
}

func (h *Handler) SetConfigWatcher(w *config.Watcher) {
	h.configWatcher = w
}

// SetServiceLogPath points the service-log page at lalmax-nvr.log.
func (h *Handler) SetServiceLogPath(path string) {
	if h == nil {
		return
	}
	h.serviceLogPath = strings.TrimSpace(path)
}

// SetDLNAApply registers the callback used when the web UI toggles DLNA.
func (h *Handler) SetDLNAApply(fn func(context.Context) error) { h.dlnaApply = fn }
func (h *Handler) SetLocalTraceEnabled(fn func(bool))          { h.localTraceApply = fn }

// SetIPTVService attaches the independent IPTV module.
func (h *Handler) SetIPTVService(svc *iptv.Service) { h.iptvSvc = svc }

// SetEmbyService attaches Emby library ingestion and publication.
func (h *Handler) SetEmbyService(svc *emby.Service) { h.embySvc = svc }

// SetRestartFunc registers the process restart callback used by first-time
// setup after it has moved the canonical configuration into the data folder.
func (h *Handler) SetRestartFunc(fn func()) {
	h.restartFunc = fn
}

func (h *Handler) requestRestart() {
	if h.restartFunc != nil {
		h.restartOnce.Do(h.restartFunc)
	}
}

func NewHandler(db storage.APIRepository, store *storage.Manager, authMW func(http.Handler) http.Handler, cfg *config.Config, camMgr *camera.CameraManager, configPath string, mergeMgr *merge.MergeManager, cloudProxy CloudAuthProxy) *Handler {
	h := &Handler{
		db:               db,
		store:            store,
		authMW:           authMW,
		config:           cfg,
		camMgr:           camMgr,
		configPath:       configPath,
		captures:         snapshot.New(2),
		snapshots:        make(map[string]*snapshotCache),
		mergeMgr:         mergeMgr,
		cloudProxy:       cloudProxy,
		sysMetrics:       newSysMetricsHistory(),
		streamMetrics:    newStreamMetricsHistory(),
		trafficHistory:   &trafficHistory{},
		apiObserver:      observability.NewHTTPObserver(observability.NewAggregator()),
		onvifDiscover:    onvif.Discover,
		onvifProbeDevice: onvif.ProbeDevice,
		onvifNewClient: func(endpoint, username, password string) onvifDeviceClient {
			return onvif.NewClient(endpoint, username, password)
		},
		transcodeProbe:       transcode.NewProbeService(nil),
		homeAssistantWHEPKey: []byte(rand.Text()),
		sfuWHEPKey:           []byte(rand.Text()),
		eventHub:             event.NewLiveHub(),
		logRing:              middleware.DefaultLogRing(),
	}
	if db != nil {
		hub := h.eventHub
		eng := linkage.New(db, camMgr, ptzPresetAdapter{cm: camMgr})
		h.linkage = eng
		db.SetEventNotifier(func(ev model.Event) {
			hub.Publish(ev)
			go eng.Dispatch(ev)
		})
	}
	// Default multi-user auth: wraps authMW and injects a super_admin user
	// so RequireOperatePermission works without explicit SetMultiUserAuthMW.
	h.SetMultiUserAuthMW(func(next http.Handler) http.Handler {
		return authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, _, _ := r.BasicAuth()
			if user == "" {
				if tok := r.URL.Query().Get("token"); tok != "" {
					if decoded, err := base64.StdEncoding.DecodeString(tok); err == nil {
						if parts := strings.SplitN(string(decoded), ":", 2); len(parts) == 2 {
							user = parts[0]
						}
					}
				}
			}
			if user == "" {
				user = "admin"
			}
			ctx := context.WithValue(r.Context(), middleware.UserContextKey, &model.User{
				ID:       1,
				Username: user,
				Role:     model.RoleSuperAdmin,
				Enabled:  true,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		}))
	})
	return h
}

func (h *Handler) SetMultiUserAuthMW(mw func(http.Handler) http.Handler) {
	h.multiUserMW = mw
}

// SetAIDetectionPublisher registers the event-bus publisher across AI manager
// replacements. Changing the callback first removes the previous registration.
func (h *Handler) SetAIDetectionPublisher(callback webhook.CallbackFunc) {
	if h.aiManager != nil && h.aiDetectionPublisherID != "" {
		h.aiManager.UnregisterCallback(h.aiDetectionPublisherID)
	}
	h.aiDetectionPublisher = callback
	h.aiDetectionPublisherID = ""
	if h.aiManager != nil && callback != nil {
		h.aiDetectionPublisherID = h.aiManager.OnDetection(callback)
	}
}

// SetAIManager installs the current manager and rebinds its event-bus callback.
// The old registration is removed so a manager replacement never duplicates
// event publication; repeated installation of the same manager is a no-op.
func (h *Handler) SetAIManager(mgr *ai.Manager) {
	if h.aiManager == mgr {
		return
	}
	if h.aiManager != nil && h.aiDetectionPublisherID != "" {
		h.aiManager.UnregisterCallback(h.aiDetectionPublisherID)
	}
	h.aiManager = mgr
	h.aiDetectionPublisherID = ""
	if mgr != nil {
		if h.db != nil {
			mgr.SetStore(h.db)
		}
		if h.aiDetectionPublisher != nil {
			h.aiDetectionPublisherID = mgr.OnDetection(h.aiDetectionPublisher)
		}
	}
}

// SetRelayManager sets the Relay Manager on the handler.
func (h *Handler) SetRelayManager(mgr *relay.Manager) {
	h.relayMgr = mgr
}

// Routes returns a chi.Router with all routes registered.
// It also starts the background system-metrics sampler (once per handler instance).
func (h *Handler) Routes() http.Handler {
	h.startMetricsSampler(context.Background())
	h.startStreamMetricsSampler(context.Background())
	r := chi.NewRouter()
	r.Use(h.apiObserver.Middleware)

	// Public routes with rate limiting on health/readyz
	r.Group(func(r chi.Router) {
		rl := middleware.NewRateLimiter(middleware.RateLimiterConfig{
			MaxRequests: 60,
			Window:      time.Minute,
		})
		r.Use(rl)
		r.Get("/api/health", h.handleHealth)
		r.Get("/api/health/cameras", h.handleHealthCameras)
		r.Get("/api/readyz", h.handleReadyz)
		r.Get("/api/capabilities", h.handleCapabilities)
		// ONNX models are public, immutable runtime assets; auth headers are not
		// available to Web Workers when they fetch a model URL.
		r.Get("/models/{filename}", h.handleServeAIModel)
	})
	r.Post("/api/auth/login", h.handleLogin)
	r.Post("/api/ai/alarms", h.handleAIAlarm)
	r.Post("/api/setup", h.handleSetup)
	r.Get("/api/setup/directories", h.handleSetupDirectories)
	// Authentication for this WebSocket is a short-lived, single-use ticket;
	// the signaling handler validates both the ticket and its Origin.
	r.Get("/api/sfu/ws", h.handleSFUSignaling)
	r.Get("/sfu-meet", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/sfu-meet/", http.StatusTemporaryRedirect)
	})
	r.Get("/sfu-meet/", h.serveSFUMeet)
	r.Get("/sfu-meet/media.js", h.serveSFUMeet)
	r.Get("/sfu-meet/center.js", h.serveSFUMeet)
	r.Get("/sfu-meet/diagnostics.js", h.serveSFUMeet)
	r.Get("/sfu-meet/replay.js", h.serveSFUMeet)
	r.Get("/sfu-meet/replay-worker.js", h.serveSFUMeet)
	r.Get("/sfu-meet/app.js", h.serveSFUMeet)
	r.Get("/sfu-meet/style.css", h.serveSFUMeet)

	// Protected routes
	r.Group(func(r chi.Router) {
		if h.multiUserMW != nil {
			r.Use(h.multiUserMW)
		} else {
			r.Use(h.authMW)
		}
		// Account-level UI preferences are private to the authenticated user.
		r.Get("/api/users/me/preferences/{namespace}", h.userPreference)
		r.Put("/api/users/me/preferences/{namespace}", h.userPreference)

		r.Route("/api/sfu/invites", func(r chi.Router) {
			r.Use(middleware.RequireOperatePermission())
			r.Post("/issue", h.issueSFUInvite)
			r.Post("/queue", h.listSFUApplications)
			r.Post("/decide", h.decideSFUApplication)
			r.Post("/moderate", h.moderateSFUParticipant)
			r.Post("/revoke", h.revokeSFUInvite)
			r.Post("/qr", h.renderSFUInviteQR)
		})
		r.Route("/api/sfu/admission", func(r chi.Router) {
			r.Use(middleware.RequireReadPermission())
			r.Post("/preview", h.previewSFUInvite)
			r.Post("/apply", h.applySFUInvite)
			r.Post("/status", h.getSFUApplication)
			r.Post("/assist", h.assistSFUMeeting)
			r.Post("/hand", h.raiseSFUHand)
			r.Post("/cancel", h.cancelSFUApplication)
			r.Post("/ticket", h.createSFUGuestTicket)
		})
		r.Route("/api/sfu/bridges", func(r chi.Router) {
			r.Use(middleware.RequireOperatePermission())
			r.Get("/", h.listSFUBridges)
			r.Post("/", h.createSFUBridge)
			r.Get("/{id}", h.getSFUBridge)
			r.Get("/{id}/playback", h.getSFUBridgePlayback)
			r.Post("/{id}/whep", h.createSFUBridgeWHEP)
			r.Delete("/{id}/whep/{session}", h.deleteSFUBridgeWHEP)
			r.Post("/{id}/stop", h.stopSFUBridge)
			r.Delete("/{id}", h.removeSFUBridge)
		})
		r.With(middleware.RequireOperatePermission()).Post("/api/sfu/ticket", h.createSFUTicket)
		r.With(middleware.RequireOperatePermission()).Get("/api/sfu/bridge-requests", h.getSFUBridgeRequest)
		r.With(middleware.RequireOperatePermission()).Get("/api/sfu/diagnostics", h.sfuDiagnostics)
		r.With(middleware.RequireOperatePermission()).Get("/api/sfu/history", h.listMeetHistory)
		r.With(middleware.RequireOperatePermission()).Delete("/api/sfu/history/{id}", h.deleteMeetHistory)
		r.Route("/api/sfu/rooms", func(r chi.Router) {
			r.Use(middleware.RequireOperatePermission())
			r.Get("/", h.listSFURooms)
			r.Post("/", h.createSFURoom)
			r.Delete("/{id}", h.closeSFURoom)
		})
		r.Post("/api/auth/logout", h.handleLogout)
		r.Get("/api/health/details", h.handleHealthDetails)
		r.Route("/api/recordings", func(r chi.Router) {
			r.Get("/", h.handleListRecordings)
			r.Get("/timeline", h.handleRecordingsTimeline)
			r.Get("/sources", h.handleListRecordingSources)
			r.With(middleware.RequireOperatePermission()).Post("/batch-delete", h.handleBatchDeleteRecordings)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.handleGetRecording)
				r.With(middleware.RequireOperatePermission()).Delete("/", h.handleDeleteRecording)
				r.With(middleware.RequireOperatePermission()).Post("/lock", h.handleLockRecording)
				r.With(middleware.RequireOperatePermission()).Post("/unlock", h.handleUnlockRecording)
				r.Get("/download", h.handleDownloadRecording)
				r.Get("/frames", h.handleListFrames)
			})
		})
		r.Route("/api/events", func(r chi.Router) {
			r.Get("/", h.handleListEvents)
			r.Get("/stream", h.handleEventsStream)
			r.Get("/rules", h.handleListAlarmRules)
			r.With(middleware.RequireOperatePermission()).Post("/rules", h.handleCreateAlarmRule)
			r.With(middleware.RequireOperatePermission()).Delete("/rules/{ruleID}", h.handleDeleteAlarmRule)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.handleGetEvent)
				r.Get("/snapshot", h.handleEventSnapshot)
				r.With(middleware.RequireOperatePermission()).Delete("/", h.handleDeleteEvent)
				r.With(middleware.RequireOperatePermission()).Post("/ack", h.handleAcknowledgeEvent)
			})
		})
		r.With(middleware.RequireOperatePermission()).Get("/api/operation-logs", h.handleListOperationLogs)
		r.With(middleware.RequireOperatePermission()).Get("/api/service-logs", h.handleListServiceLogs)
		r.With(middleware.RequireOperatePermission()).Get("/api/service-logs/stream", h.handleServiceLogsStream)
		r.Route("/api/cameras", func(r chi.Router) {
			r.Get("/", h.handleListCameras)
			r.With(middleware.RequireOperatePermission()).Post("/", h.handleCreateCamera)
			r.With(middleware.RequireOperatePermission()).Post("/batch", h.handleBatchCameras)
			r.With(middleware.RequireOperatePermission()).Post("/test-connection", h.handleTestConnection)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.handleGetCamera)
				r.With(middleware.RequireOperatePermission()).Put("/", h.handleUpdateCamera)
				r.With(middleware.RequireOperatePermission()).Delete("/", h.handleDeleteCamera)
				r.With(middleware.RequireOperatePermission()).Delete("/permanent", h.handlePermanentDeleteCamera)
				// WebSocket stream (must be before HLS catch-all /stream/*)
				r.Get("/stream/ws", h.handleStreamWS)
				// HTTP fMP4 stream (must be before HLS catch-all /stream/*)
				r.Get("/stream.m4s", h.handleFMP4Stream)
				r.Get("/stream/sub/*", h.handleSubHLSStream)
				r.Get("/stream/*", h.handleHLSStream)
				r.Delete("/stream", h.handleStopHLSStream)
				// WebRTC WHEP endpoints
				r.Post("/stream/webrtc", h.handleCreateWHEPSession)
				r.Delete("/stream/webrtc/{session}", h.handleDeleteWHEPSession)
				// HTTP-FLV stream
				r.Get("/stream.flv", h.handleFLVStream)
				// Per-camera protocols
				r.Get("/flow", h.handleCameraFlow)
				r.Get("/playback/playlist.m3u8", h.handleVODPlaylist)
				r.Get("/playback/export.m3u8", h.handleVODExport)
				r.Get("/playback/{recId}/init.mp4", h.handleVODInit)
				r.Get("/playback/{recId}/{fragment}", h.handleVODFragment)
				r.Get("/protocols", h.handleCameraProtocols)
				r.Get("/onvif/profiles", h.handleONVIFCameraProfiles)
				r.Get("/onvif/capabilities", h.handleONVIFCapabilities)
				r.Get("/ptz/capabilities", h.handleXiaomiPTZCapabilities)
				r.Post("/ptz/move", h.handlePTZMove)
				r.Post("/ptz/stop", h.handlePTZStop)
				r.Get("/ptz/status", h.handlePTZStatus)
				r.Get("/sd-recordings", h.handleXiaomiSDRecordings)
				r.Get("/sd-recordings/{start}/playback", h.handleXiaomiSDRecordingPlayback)
				r.Get("/ptz/presets", h.handlePTZGetPresets)
				r.With(middleware.RequireOperatePermission()).Post("/ptz/presets", h.handlePTZCreatePreset)
				r.With(middleware.RequireOperatePermission()).Post("/ptz/presets/{token}/goto", h.handlePTZGoToPreset)
				r.With(middleware.RequireOperatePermission()).Delete("/ptz/presets/{token}", h.handlePTZDeletePreset)
				r.Get("/snapshot/uri", h.handleSnapshotGetUri)
				r.Get("/imaging/settings", h.handleImagingGetSettings)
				r.With(middleware.RequireOperatePermission()).Put("/imaging/settings", h.handleImagingSetSettings)
				r.Get("/imaging/options", h.handleImagingGetOptions)
				// Device management
				r.With(middleware.RequireOperatePermission()).Post("/onvif/reboot", h.handleONVIFReboot)
				r.Get("/onvif/network", h.handleONVIFGetNetwork)
				r.With(middleware.RequireOperatePermission()).Put("/onvif/network", h.handleONVIFSetNetwork)
				r.Get("/onvif/users", h.handleONVIFGetUsers)
				r.With(middleware.RequireOperatePermission()).Post("/onvif/users", h.handleONVIFCreateUsers)
				r.With(middleware.RequireOperatePermission()).Delete("/onvif/users", h.handleONVIFDeleteUsers)
				r.With(middleware.RequireOperatePermission()).Put("/onvif/users/{username}", h.handleONVIFSetUser)
				// ONVIF Recording
				r.Get("/onvif/recordings", h.handleGetONVIFRecordings)
				r.Get("/onvif/recordings/{token}", h.handleGetONVIFRecordingInformation)
				r.Get("/onvif/recordings/search", h.handleSearchONVIFRecordings)
				r.Get("/onvif/replay/{token}", h.handleGetONVIFReplayURI)
				r.Get("/snapshot", h.handleSnapshot)
				r.Get("/merge-config", h.handleGetCameraMergeConfig)
				r.With(middleware.RequireOperatePermission()).Put("/merge-config", h.handleUpdateCameraMergeConfig)
				r.With(middleware.RequireOperatePermission()).Delete("/merge-config", h.handleDeleteCameraMergeConfig)
				r.Get("/stats", h.handleCameraRecordingStats)
				r.Get("/recordings/days", h.handleCameraRecordingDays)
				// Per-camera timelapse configuration
				r.Get("/timelapse", h.handleGetCameraTimelapse)
				r.With(middleware.RequireOperatePermission()).Put("/timelapse", h.handlePutCameraTimelapse)
				r.With(middleware.RequireOperatePermission()).Post("/start", h.handleStartCamera)
				r.With(middleware.RequireOperatePermission()).Post("/stop", h.handleStopCamera)
				r.With(middleware.RequireOperatePermission()).Post("/pause-recording", h.handlePauseRecording)
				r.With(middleware.RequireOperatePermission()).Post("/resume-recording", h.handleResumeRecording)
				r.With(middleware.RequireOperatePermission()).Post("/activate", h.handleActivateCamera)
				r.With(middleware.RequireOperatePermission()).Post("/rediscover", h.handleRediscoverCamera)
			})
		})
		r.Get("/api/map/tiles/{z}/{x}/{y}.png", h.handleMapTile)
		r.Get("/api/stats", h.handleStats)
		r.Get("/api/stats/system", h.handleSystemStats)
		r.Get("/api/stats/trends", h.handleStatsTrends)
		r.Get("/api/stats/system/history", h.handleSystemHistory)
		r.Get("/api/stats/hourly", h.handleHourlyStats)
		r.Get("/api/stats/camera-uptime", h.handleCameraUptimeStats)
		r.Get("/api/observability/api", h.handleAPIObservability)
		r.Get("/api/observability/traces", h.handleListObservabilityTraces)
		r.Get("/api/observability/traces/{traceID}", h.handleGetObservabilityTrace)
		r.Get("/api/network", h.handleGetNetworkInterfaces)
		r.Get("/api/recording-plans", h.handleListRecordingPlans)
		r.With(middleware.RequireOperatePermission()).Post("/api/recording-plans", h.handleCreateRecordingPlan)
		r.Get("/api/recording-plans/{id}", h.handleGetRecordingPlan)
		r.With(middleware.RequireOperatePermission()).Put("/api/recording-plans/{id}", h.handleUpdateRecordingPlan)
		r.With(middleware.RequireOperatePermission()).Delete("/api/recording-plans/{id}", h.handleDeleteRecordingPlan)
		r.Get("/api/streams", h.handleListStreams)
		r.Get("/api/metrics/traffic/history", h.handleTrafficHistory)
		r.Get("/api/metrics/traffic/current", h.handleTrafficCurrent)
		r.With(middleware.RequireOperatePermission()).Get("/api/transcoding/capabilities", h.handleTranscodeCapabilities)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/capabilities/probe", h.handleTranscodeProbe)
		r.With(middleware.RequireOperatePermission()).Get("/api/transcoding/profiles", h.handleTranscodeProfiles)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/profiles", h.handleSaveTranscodeProfile)
		r.With(middleware.RequireOperatePermission()).Patch("/api/transcoding/profiles/{id}", h.handleSaveTranscodeProfile)
		r.With(middleware.RequireOperatePermission()).Delete("/api/transcoding/profiles/{id}", h.handleDeleteTranscodeProfile)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/profiles/{id}/probe", h.handleProbeTranscodeProfile)
		r.With(middleware.RequireOperatePermission()).Get("/api/transcoding/jobs", h.handleTranscodeJobs)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs", h.handleSaveTranscodeJob)
		r.With(middleware.RequireOperatePermission()).Patch("/api/transcoding/jobs/{id}", h.handleSaveTranscodeJob)
		r.With(middleware.RequireOperatePermission()).Delete("/api/transcoding/jobs/{id}", h.handleDeleteTranscodeJob)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs/{id}/start", h.handleStartTranscodeJob)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs/{id}/resume", h.handleRearmTranscodeJob)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs/{id}/record/start", h.handleStartDerivedRecording)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs/{id}/record/stop", h.handleStopDerivedRecording)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs/{id}/leases", h.handleAcquireTranscodeDemandLease)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/leases/renew", h.handleRenewTranscodeDemandLease)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/leases/release", h.handleReleaseTranscodeDemandLease)
		r.With(middleware.RequireOperatePermission()).Post("/api/transcoding/jobs/{id}/stop", h.handleStopTranscodeJob)
		r.With(middleware.RequireReadPermission()).Get("/api/streams/{stream_id}/variants", h.handleTranscodeVariants)
		r.With(middleware.RequireReadPermission()).Get("/api/streams/{stream_id}/variants/{job_id}/play", h.handleTranscodePlayURL)
		r.With(middleware.RequireReadPermission()).Get("/api/streams/{stream_id}/variants/{job_id}/stream.flv", h.handleTranscodeFLV)
		r.With(middleware.RequireReadPermission()).Post("/api/streams/{stream_id}/variants/{job_id}/leases", h.handleAcquireSourceTranscodeLease)
		r.With(middleware.RequireReadPermission()).Post("/api/streams/{stream_id}/variants/leases/renew", h.handleRenewSourceTranscodeLease)
		r.With(middleware.RequireReadPermission()).Post("/api/streams/{stream_id}/variants/leases/release", h.handleReleaseSourceTranscodeLease)
		r.Route("/api/settings/homekit", func(r chi.Router) {
			r.Use(middleware.RequireOperatePermission())
			r.Get("/", h.handleHomeKitList)
			r.Put("/", h.handleHomeKitSave)
			r.Put("/bridge", h.handleHomeKitBridge)
			r.Get("/setup", h.handleHomeKitSetup)
			r.Post("/setup", h.handleHomeKitSetup)
			r.Delete("/setup", h.handleHomeKitClosePairing)
			r.Get("/audit", h.handleHomeKitAudit)
			r.Delete("/controllers/{id}", h.handleHomeKitRevoke)
			r.Get("/{id}/snapshot", h.handleHomeKitPreview)
			r.Post("/reset", h.handleHomeKitReset)
			r.Delete("/{id}", h.handleHomeKitDelete)
		})
		r.With(middleware.RequireOperatePermission()).Get("/api/settings/home-assistant", h.handleGetHomeAssistantSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/home-assistant", h.handleUpdateHomeAssistantSettings)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant", h.handleHomeAssistantCatalog)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/events", h.handleHomeAssistantEvents)
		r.With(middleware.RequireOperatePermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/talk", h.handleHomeAssistantTalk)
		r.With(middleware.RequireReadPermission()).Post("/api/integrations/home-assistant/streams/{stream_id}/webrtc", h.handleHomeAssistantWHEP)
		r.With(middleware.RequireReadPermission()).Delete("/api/integrations/home-assistant/streams/{stream_id}/webrtc/{session}", h.handleHomeAssistantCloseWHEP)
		r.With(middleware.RequireReadPermission(), h.requireHomeAssistantPTZ).Post("/api/integrations/home-assistant/streams/{stream_id}/ptz", h.handleHomeAssistantPTZ)
		r.With(middleware.RequireReadPermission(), h.requireHomeAssistantPTZ).Get("/api/integrations/home-assistant/streams/{stream_id}/ptz/presets", h.handleHomeAssistantPTZPresets)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/events/{id}/snapshot", h.handleHomeAssistantEventSnapshot)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/events/{id}/recording", h.handleHomeAssistantEventRecording)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/timeline", h.handleHomeAssistantTimeline)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/recordings", h.handleHomeAssistantRecordings)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/recordings/{recording_id}", h.handleHomeAssistantRecording)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/recordings/{recording_id}/file", h.handleHomeAssistantRecordingFile)
		r.With(middleware.RequireReadPermission()).Head("/api/integrations/home-assistant/streams/{stream_id}/recordings/{recording_id}/file", h.handleHomeAssistantRecordingFile)
		r.With(middleware.RequireOperatePermission()).Post("/api/integrations/home-assistant/streams/{stream_id}/recording", h.handleHomeAssistantRecordingControl)
		r.With(middleware.RequireOperatePermission()).Put("/api/integrations/home-assistant/streams/{stream_id}", h.handleHomeAssistantPublication)
		r.With(middleware.RequireReadPermission()).Get("/api/integrations/home-assistant/streams/{stream_id}/snapshot", h.handleHomeAssistantSnapshot)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams", h.handleCreateStream)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams/local-video", h.handleCreateLocalVideo)
		r.Get("/api/streams/{stream_id}", h.handleGetStream)
		r.Get("/api/streams/{stream_id}/flow", h.handleStreamFlow)
		r.With(middleware.RequireOperatePermission()).Put("/api/streams/{stream_id}", h.handleUpdateStream)
		r.Get("/api/streams/{stream_id}/stream/ws", h.handleStreamWS)
		r.Get("/api/streams/{stream_id}/stream.m4s", h.handleFMP4Stream)
		r.Get("/api/streams/{stream_id}/stream/*", h.handleHLSStream)
		r.Post("/api/streams/{stream_id}/stream/webrtc", h.handleCreateWHEPSession)
		r.Delete("/api/streams/{stream_id}/stream/webrtc/{session}", h.handleDeleteWHEPSession)
		r.Get("/api/streams/{stream_id}/stream.flv", h.handleFLVStream)
		r.Get("/api/streams/{stream_id}/metrics/history", h.handleStreamMetricsHistory)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams/{stream_id}/bind-camera", h.handleBindCamera)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams/{stream_id}/unbind-camera", h.handleUnbindCamera)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams/{stream_id}/promote", h.handlePromoteStream)
		r.With(middleware.RequireOperatePermission()).Delete("/api/streams/{stream_id}", h.handleDeleteStream)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams/{stream_id}/kick-publisher", h.handleKickPublisher)
		r.With(middleware.RequireOperatePermission()).Post("/api/streams/{stream_id}/ban", h.handleBanStream)
		r.With(middleware.RequireOperatePermission()).Delete("/api/streams/{stream_id}/ban", h.handleUnbanStream)
		r.Get("/api/streams/bans", h.handleListBans)
		r.Get("/api/streams/history", h.handleListStreamHistory)
		r.Delete("/api/streams/history/{stream_id}", h.handleDeleteStreamHistory)
		r.Route("/api/iptv", func(r chi.Router) {
			r.With(middleware.RequireOperatePermission()).Post("/imports", h.handleIPTVCreateImport)
			r.Get("/imports/{id}", h.handleIPTVGetImport)
			r.Get("/imports/{id}/items", h.handleIPTVListImportItems)
			r.With(middleware.RequireOperatePermission()).Post("/imports/{id}/items/{item_id}/probe", h.handleIPTVProbeImportItem)
			r.With(middleware.RequireOperatePermission()).Post("/imports/{id}/commit", h.handleIPTVCommitImport)
			r.Get("/sources", h.handleIPTVListSources)
			r.With(middleware.RequireOperatePermission()).Post("/sources/{id}/refresh", h.handleIPTVRefreshSource)
			r.With(middleware.RequireOperatePermission()).Put("/sources/{id}", h.handleIPTVUpdateSource)
			r.With(middleware.RequireOperatePermission()).Delete("/sources/{id}", h.handleIPTVDeleteSource)
			r.Get("/groups", h.handleIPTVListGroups)
			r.Get("/channels", h.handleIPTVListChannels)
			r.Get("/channels/{id}/hls", h.handleIPTVHLSProxy)
			r.Get("/channels/{id}", h.handleIPTVGetChannel)
			r.With(middleware.RequireOperatePermission()).Post("/channels/{id}/check", h.handleIPTVCheckChannel)
			r.Get("/channels/{id}/playback", h.handleIPTVGetPlayback)
			r.With(middleware.RequireOperatePermission()).Put("/channels/{id}", h.handleIPTVUpdateChannel)
			r.With(middleware.RequireOperatePermission()).Delete("/channels/{id}", h.handleIPTVDeleteChannel)
		})
		r.Route("/api/emby", func(r chi.Router) {
			r.Get("/config", h.handleEmbyGetConfig)
			r.With(middleware.RequireOperatePermission()).Put("/config", h.handleEmbySaveConfig)
			r.Get("/library", h.handleEmbyBrowse)
			r.Get("/items", h.handleEmbyListItems)
			r.With(middleware.RequireOperatePermission()).Post("/items", h.handleEmbyAddItem)
			r.With(middleware.RequireOperatePermission()).Put("/items/{id}", h.handleEmbyUpdateItem)
			r.With(middleware.RequireOperatePermission()).Delete("/items/{id}", h.handleEmbyDeleteItem)
		})
		r.Get("/api/settings", h.handleGetSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings", h.handleUpdateSettings)
		r.Get("/api/settings/encryption-key", h.handleGetEncryptionKeySettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/encryption-key", h.handleSetEncryptionKey)
		r.Get("/api/settings/database-migration", h.handleGetDatabaseMigrationSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/database-migration", h.handleUpdateDatabaseMigrationSettings)
		r.With(middleware.RequireOperatePermission()).Post("/api/settings/database-migration/test", h.handleTestDatabaseMigrationTarget)
		r.With(middleware.RequireOperatePermission()).Post("/api/settings/database-migration/run", h.handleRunDatabaseMigration)
		r.Get("/api/settings/merge", h.handleGetMergeSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/merge", h.handleUpdateMergeSettings)
		r.Get("/api/settings/streaming", h.handleGetStreamingSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/streaming", h.handleUpdateStreamingSettings)
		r.Get("/api/settings/auto-discover", h.handleGetAutoDiscoverSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/auto-discover", h.handleUpdateAutoDiscoverSettings)
		r.Get("/api/voip/status", h.handleVoIPStatus)
		r.Get("/api/voip/calls/history", h.handleVoIPCallHistory)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls", h.handleVoIPDial)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/talk-token", h.handleVoIPTalkToken)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/talk", h.handleVoIPTalk)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/talk/detach", h.handleVoIPTalkDetach)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/dtmf", h.handleVoIPDTMF)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/keepalive", h.handleVoIPTalkKeepalive)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/hangup", h.handleVoIPHangup)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/answer", h.handleVoIPAnswer)
		r.With(middleware.RequireOperatePermission()).Post("/api/voip/calls/{call_id}/reject", h.handleVoIPReject)
		r.Get("/api/settings/voip", h.handleGetVoIPSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/voip", h.handleUpdateVoIPSettings)
		r.Get("/api/settings/gb28181", h.handleGetGB28181Settings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/gb28181", h.handleUpdateGB28181Settings)
		r.Get("/api/settings/hls", h.handleGetHLSSettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/hls", h.handleUpdateHLSSettings)
		r.Get("/api/settings/ai", h.handleGetAISettings)
		r.With(middleware.RequireOperatePermission()).Put("/api/settings/ai", h.handleUpdateAISettings)
		r.With(middleware.RequireOperatePermission()).Post("/api/settings/lalmax/regenerate", h.handleRegenerateLalmaxConfig)
		r.With(middleware.RequireOperatePermission()).Post("/api/config/reload", h.handleReloadConfig)
		r.Get("/api/config/check", h.handleCheckConfigChange)
		r.With(middleware.RequireOperatePermission()).Post("/api/backup", h.handleBackup)
		r.Get("/api/backups", h.handleListBackups)
		r.Post("/api/onvif/discover", h.handleONVIFDiscover)
		r.Get("/api/onvif/discover/{ip}", h.handleONVIFDeviceDetail)
		r.Post("/api/onvif/probe", h.handleONVIFProbe)
		r.Get("/api/flow/streams", h.handleFlowStreams)
		r.Get("/api/merge/status", h.handleMergeStatus)
		r.Get("/api/merge/pending", h.handleMergePending)
		r.Get("/api/protocols", h.handleProtocols)
		r.Get("/api/features", h.handleGetFeatures)
		r.With(middleware.RequireOperatePermission()).Put("/api/features", h.handleUpdateFeatures)
		// User management (super_admin only)
		r.Route("/api/users", func(r chi.Router) {
			r.Use(middleware.RequireOperatePermission())
			r.Get("/", h.handleListUsers)
			r.Post("/", h.handleCreateUser)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.handleGetUser)
				r.Put("/", h.handleUpdateUser)
				r.Delete("/", h.handleDeleteUser)
			})
		})
		// Archive endpoints
		r.Route("/api/archives", func(r chi.Router) {
			r.Get("/", h.handleListArchives)
			r.With(middleware.RequireOperatePermission()).Post("/{cameraID}/restore", h.handleRestoreArchiveGroup)
			r.Get("/{cameraID}/recordings", h.handleListArchiveRecordings)
			r.With(middleware.RequireOperatePermission()).Delete("/{cameraID}", h.handleDeleteArchiveGroup)
			r.With(middleware.RequireOperatePermission()).Delete("/{cameraID}/recordings/{recordingID}", h.handleDeleteArchiveRecording)
			r.With(middleware.RequireOperatePermission()).Put("/{cameraID}/retention", h.handleSetArchiveRetention)
		})
		// Xiaomi cloud auth and device discovery
		r.Route("/api/xiaomi", func(r chi.Router) {
			r.Get("/status", h.handleXiaomiStatus)
			r.With(middleware.RequireOperatePermission()).Post("/logout", h.handleXiaomiLogout)

			r.Get("/accounts", h.handleXiaomiAccounts)
			r.Post("/auth", h.handleXiaomiAuth)
			r.Post("/captcha", h.handleXiaomiCaptcha)
			r.Post("/verify", h.handleXiaomiVerify)
			r.Get("/devices", h.handleXiaomiDevices)
			r.Post("/sync", h.handleXiaomiSync)
			r.Get("/check-vendor", h.handleCheckVendor)
			r.Get("/talk/ws", h.handleXiaomiTalkWS)
		})
		// Health monitoring endpoints
		r.Get("/api/health/status", h.handleGetHealthStatus)
		r.Get("/api/health/events", h.handleGetHealthEvents)
		r.Get("/api/health/stability", h.handleGetStability)
		r.Get("/api/health/stability/{camera_id}", h.handleGetCameraStability)
		r.Get("/api/cameras/{id}/health", h.handleGetCameraHealth)
		// AI Detection routes (Webhook mode only - external ai-detector pushes results)
		r.Route("/api/ai", func(r chi.Router) {
			r.Get("/status", h.handleGetAIStatus)
			r.Get("/events", h.handleAIEvents)
			r.Get("/detections", h.handleListAIDetections)
			r.Get("/analyses", h.handleListAIAnalyses)
			r.Post("/webhook", h.handleAIWebhook)
			// Multimodal analysis routes
			r.Get("/multimodal/status", h.handleAIMultimodalStatus)
			r.Get("/multimodal/events", h.handleAIMultimodalEvents)
		})
		// Snapshot endpoints
		r.Route("/api/snapshots", func(r chi.Router) {
			r.Get("/{camera_id}", h.handleGetSnapshot)
			r.Get("/{camera_id}/latest", h.handleGetLatestSnapshot)
			r.Post("/{camera_id}/take", h.handleTakeSnapshot)
		})
		// Telemetry
		r.With(telemetryRateLimiter()).Post("/api/telemetry", h.HandleTelemetry)
		// Device Groups
		r.Route("/api/groups", func(r chi.Router) {
			r.Get("/", h.handleListGroups)
			r.Post("/", h.handleCreateGroup)
			r.Get("/tree", h.handleGetGroupTree)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.handleGetGroup)
				r.Put("/", h.handleUpdateGroup)
				r.Delete("/", h.handleDeleteGroup)
				r.Get("/channels", h.handleListGroupChannels)
				r.Post("/channels", h.handleAddGroupChannel)
				r.Delete("/channels", h.handleRemoveGroupChannel)
			})
		})
		// GB28181 API routes
		r.Route("/api/jt808", func(r chi.Router) {
			r.Get("/terminals", h.handleJT808ListTerminals)
			r.Get("/av", h.handleJT808QueryAV)
			r.With(middleware.RequireOperatePermission()).Post("/play", h.handleJT808Play)
			r.With(middleware.RequireOperatePermission()).Post("/stop", h.handleJT808StopPlay)
			r.With(middleware.RequireOperatePermission()).Post("/control", h.handleJT808Control)
			r.With(middleware.RequireOperatePermission()).Post("/loss", h.handleJT808Loss)
			r.With(middleware.RequireOperatePermission()).Post("/playback", h.handleJT808Playback)
			r.With(middleware.RequireOperatePermission()).Post("/playback/control", h.handleJT808PlaybackControl)
			r.With(middleware.RequireOperatePermission()).Post("/resources", h.handleJT808Resources)
			r.With(middleware.RequireOperatePermission()).Post("/upload", h.handleJT808Upload)
			r.With(middleware.RequireOperatePermission()).Post("/upload/control", h.handleJT808UploadControl)
			r.With(middleware.RequireOperatePermission()).Post("/ptz", h.handleJT808PTZ)
			r.With(middleware.RequireOperatePermission()).Post("/downlink", h.handleJT808Downlink)
		})
		r.Route("/api/gb28181", func(r chi.Router) {
			r.Get("/devices", h.handleGB28181ListDevices)
			r.With(middleware.RequireOperatePermission()).Delete("/devices/{deviceID}", h.handleGB28181DeleteDevice)
			r.With(middleware.RequireOperatePermission()).Post("/play", h.handleGB28181Play)
			r.With(middleware.RequireOperatePermission()).Post("/stop", h.handleGB28181StopPlay)
			r.Post("/record_info", h.handleGB28181RecordInfo)
			r.With(middleware.RequireOperatePermission()).Post("/playback", h.handleGB28181Playback)
			r.With(middleware.RequireOperatePermission()).Post("/playback/speed", h.handleGB28181PlaySpeed)
			r.With(middleware.RequireOperatePermission()).Post("/playback/seek", h.handleGB28181PlaySeek)
			r.With(middleware.RequireOperatePermission()).Post("/playback/pause", h.handleGB28181PlayPause)
			r.With(middleware.RequireOperatePermission()).Post("/playback/resume", h.handleGB28181PlayResume)
			r.Get("/platforms", h.handleGB28181ListPlatforms)
			r.With(middleware.RequireOperatePermission()).Post("/platforms", h.handleGB28181AddPlatform)
			r.With(middleware.RequireOperatePermission()).Delete("/platforms", h.handleGB28181DeletePlatform)
			r.With(middleware.RequireOperatePermission()).Post("/broadcast/start", h.handleGB28181StartBroadcast)
			r.With(middleware.RequireOperatePermission()).Post("/broadcast/stop", h.handleGB28181StopBroadcast)
			r.With(middleware.RequireOperatePermission()).Get("/talk/ws", h.handleGB28181TalkWS)
			r.With(middleware.RequireOperatePermission()).Post("/talk/start", h.handleGB28181StartTalkWhip)
			r.With(middleware.RequireOperatePermission()).Post("/talk/stop", h.handleGB28181StopTalkWhip)
			r.Get("/alarms", h.handleGB28181ListAlarms)
			r.Get("/platform/events", h.handleGB28181ListPlatformEvents)
			r.Get("/platform/status", h.handleGB28181GetPlatformStatus)
			r.With(middleware.RequireOperatePermission()).Post("/download/start", h.handleGB28181StartDownload)
			r.With(middleware.RequireOperatePermission()).Post("/download/batch", h.handleGB28181BatchDownload)
			r.With(middleware.RequireOperatePermission()).Post("/download/stop", h.handleGB28181StopDownload)
			r.Get("/downloads", h.handleGB28181ListDownloads)

			// 国标目录: 行政区划 / 业务分组
			r.Get("/regions/tree", h.handleGBRegionTree)
			r.Get("/regions/candidates", h.handleGBCivilCodeCandidates)
			r.Get("/regions/description", h.handleGBCivilCodeDescription)
			r.With(middleware.RequireOperatePermission()).Post("/regions", h.handleGBRegionCreate)
			r.With(middleware.RequireOperatePermission()).Put("/regions/{id}", h.handleGBRegionUpdate)
			r.With(middleware.RequireOperatePermission()).Delete("/regions/{id}", h.handleGBRegionDelete)
			r.With(middleware.RequireOperatePermission()).Post("/regions/sync", h.handleGBRegionSync)
			r.With(middleware.RequireOperatePermission()).Post("/regions/by-civil-code", h.handleGBRegionAddByCivilCode)

			r.Get("/groups/tree", h.handleGBGroupTree)
			r.With(middleware.RequireOperatePermission()).Post("/groups", h.handleGBGroupCreate)
			r.With(middleware.RequireOperatePermission()).Put("/groups/{id}", h.handleGBGroupUpdate)
			r.With(middleware.RequireOperatePermission()).Delete("/groups/{id}", h.handleGBGroupDelete)

			r.Get("/catalog/channels", h.handleGBCatalogChannels)
			r.With(middleware.RequireOperatePermission()).Post("/channels/region", h.handleGBChannelAttachRegion)
			r.With(middleware.RequireOperatePermission()).Delete("/channels/region", h.handleGBChannelDetachRegion)
			r.With(middleware.RequireOperatePermission()).Post("/channels/group", h.handleGBChannelAttachGroup)
			r.With(middleware.RequireOperatePermission()).Delete("/channels/group", h.handleGBChannelDetachGroup)
			r.Route("/devices/{deviceID}/channels/{channelID}", func(r chi.Router) {
				// PTZ控制
				r.With(middleware.RequireOperatePermission()).Post("/ptz", h.handleGB28181PTZControl)
				r.With(middleware.RequireOperatePermission()).Post("/ptz/position", h.handleGB28181PTZPositionControl)
				r.Get("/ptz/position", h.handleGB28181PTZQueryPosition)

				// 预置位管理
				r.With(middleware.RequireOperatePermission()).Post("/preset/{presetID}", h.handleGB28181PresetSet)
				r.With(middleware.RequireOperatePermission()).Post("/preset/{presetID}/call", h.handleGB28181PresetCall)
				r.With(middleware.RequireOperatePermission()).Delete("/preset/{presetID}", h.handleGB28181PresetDelete)

				// 巡航控制
				r.With(middleware.RequireOperatePermission()).Post("/cruise/point", h.handleGB28181CruiseAddPoint)
				r.With(middleware.RequireOperatePermission()).Delete("/cruise/point", h.handleGB28181CruiseDeletePoint)
				r.With(middleware.RequireOperatePermission()).Post("/cruise/{cruiseID}/start", h.handleGB28181CruiseStart)
				r.With(middleware.RequireOperatePermission()).Post("/cruise/{cruiseID}/stop", h.handleGB28181CruiseStop)

				// 图像抓拍
				r.With(middleware.RequireOperatePermission()).Post("/snapshot", h.handleGB28181Snapshot)

				// 设备控制
				r.With(middleware.RequireOperatePermission()).Post("/reset", h.handleGB28181DeviceReset)
				r.With(middleware.RequireOperatePermission()).Post("/record", h.handleGB28181RecordControl)
				r.With(middleware.RequireOperatePermission()).Post("/home-position", h.handleGB28181HomePosition)

				// 设备查询
				r.Get("/info", h.handleGB28181DeviceInfoQuery)
				r.Get("/status", h.handleGB28181DeviceStatusQuery)
				r.Get("/config", h.handleGB28181DeviceConfigQuery)
			})
		})
		// Relay push API routes
		r.Route("/api/relay", func(r chi.Router) {
			r.Get("/tasks", h.handleListRelayTasks)
			r.With(middleware.RequireOperatePermission()).Post("/tasks", h.handleCreateRelayTask)
			r.Route("/tasks/{id}", func(r chi.Router) {
				r.Get("/", h.handleGetRelayTask)
				r.With(middleware.RequireOperatePermission()).Delete("/", h.handleDeleteRelayTask)
				r.With(middleware.RequireOperatePermission()).Post("/start", h.handleStartRelayTask)
				r.With(middleware.RequireOperatePermission()).Post("/stop", h.handleStopRelayTask)
				r.Get("/stats", h.handleGetRelayTaskStats)
				r.Get("/stats/history", h.handleGetRelayTaskStatsHistory)
			})
		})
	})

	return r
}

// --- Helpers ---

func decodeSettingsObject(w http.ResponseWriter, r *http.Request, dst any) error {
	// Reject null/arrays rather than silently treating null as a disabling update.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return fmt.Errorf("expected a JSON object")
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeAPIError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error(), "code": model.ErrorCode(err)})
}

// isImageFile checks if a filename has an image extension (jpg/jpeg/png).
func isImageFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".png")
}

// validateURL checks that a URL has a valid scheme and non-empty host.
// This is a basic sanity check — specific protocol validation is handled separately.
func validateURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return false
	}
	return true
}

// validateIP checks that a string is a valid IPv4 or IPv6 address, supporting ip:port format.
func validateIP(ip string) bool {
	// Support ip:port format (e.g., "192.168.63.162:8080")
	if host, _, err := net.SplitHostPort(ip); err == nil {
		return net.ParseIP(host) != nil
	}
	return net.ParseIP(ip) != nil
}

// noopAuthMW is a middleware that passes all requests through (no auth).
func noopAuthMW() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return next
	}
}

// noopHandler is a helper for creating a Handler without real auth.
func noopHandler(db storage.APIRepository, store *storage.Manager) *Handler {
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.readyzDiskUsage = func() (int64, int64, error) {
		return 1_000_000_000_000, 100_000_000_000, nil
	}
	// Inject a super_admin user so RequireOperatePermission works in tests
	h.SetMultiUserAuthMW(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), middleware.UserContextKey, &model.User{
				ID:       1,
				Username: "admin",
				Role:     model.RoleSuperAdmin,
				Enabled:  true,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	return h
}

// --- Test helper exported for handler_test.go ---

// TestHandler creates a Handler with a no-op auth middleware for testing.
func TestHandler(db storage.APIRepository, store *storage.Manager) *Handler {
	return noopHandler(db, store)
}

// TestHandlerWithAuth creates a Handler with real auth middleware for testing.
func TestHandlerWithAuth(db storage.APIRepository, store *storage.Manager, username, passwordHash string) *Handler {
	authMW, _ := middleware.NewAuthMiddleware(middleware.AuthProvider{
		GetUsername: func() string { return username },
		GetHash:     func() string { return passwordHash },
	}, "")
	h := NewHandler(db, store, authMW, nil, nil, "", nil, nil)
	// Set up multi-user middleware that injects a super_admin user after auth succeeds
	h.SetMultiUserAuthMW(func(next http.Handler) http.Handler {
		return authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Auth already passed (middleware returned 200), inject super_admin user
			ctx := context.WithValue(r.Context(), middleware.UserContextKey, &model.User{
				ID:       1,
				Username: username,
				Role:     model.RoleSuperAdmin,
				Enabled:  true,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		}))
	})
	return h
}

// extractDIDFromURL parses the DID from a xiaomi:// URL.
func extractDIDFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// strPtr returns a pointer to the given string.
func strPtr(s string) *string {
	return &s
}

// SetWSManager sets the WebSocket stream manager on the handler.
func (h *Handler) SetWSManager(mgr media.WS) {
	h.wsMgr = mgr
}

// SetGroupStreamSource provides live frames from lalmax group subscribers.
func (h *Handler) SetGroupStreamSource(source interface {
	StreamInfo(string) (model.Format, []byte, []byte, []byte, *model.StreamHub, bool)
}) {
	h.groupStreamSource = source
}

// SetMediaEngine sets the lal/lalmax-backed media engine on the handler.
func (h *Handler) SetMediaEngine(engine media.Engine) {
	h.mediaEngine = engine
	h.mediaProxy = mediaProxyClient
	if p, ok := engine.(media.PlayHandlerProvider); ok && p.PlayHTTPHandler() != nil {
		h.mediaProxy = &http.Client{
			Transport: media.NewInProcessPlayTransport(p, mediaProxyClient.Transport),
		}
	}
}

func (h *Handler) playProxyClient() *http.Client {
	if h != nil && h.mediaProxy != nil {
		return h.mediaProxy
	}
	return mediaProxyClient
}

// SetHealthManager sets the health manager on the handler.
func (h *Handler) SetHealthManager(mgr HealthManager) {
	h.healthMgr = mgr
}

// SetStabilityProvider sets the stability data provider on the handler.
func (h *Handler) SetStabilityProvider(p StabilityProvider) {
	h.stabilityProvider = p
}

// BanManager provides stream ban operations.
type BanManager interface {
	Ban(ctx context.Context, streamID, reason string, expiresAt *time.Time) error
	Unban(ctx context.Context, streamID string) error
	ListBans(ctx context.Context) ([]storage.StreamBan, error)
}

// Runtime lookups use a synchronized provider when GB can be hot-reloaded.
// Tests and standalone handlers may install a fixed instance instead.
func (h *Handler) gbServerSnapshot() *gb28181.Server {
	if provider, ok := h.gb28181Restarter.(GB28181ServerProvider); ok {
		return provider.CurrentGB28181Server()
	}
	return h.gb28181Server
}

func (h *Handler) gbStatusSnapshot() GB28181StreamStatus {
	if provider, ok := h.gb28181Restarter.(GB28181ServerProvider); ok {
		if server := provider.CurrentGB28181Server(); server != nil {
			return server
		}
		return nil
	}
	return h.gb28181Svr
}

func (h *Handler) SetGB28181Server(svr GB28181StreamStatus) {
	h.gb28181Svr = svr
}

func (h *Handler) SetGB28181ServerInstance(svr *gb28181.Server) {
	h.gb28181Server = svr
}

// jt808Signaling separates API dispatch from the terminal TCP implementation.
type jt808Signaling interface {
	ListTerminals() []jt808.Terminal
	Play(jt808.PlayInput) (string, error)
	StopPlay(jt808.StopPlayInput) error
	LiveControl(jt808.LiveControlInput) error
	ReportLoss(jt808.LossInput) error
	QueryAV(key string) (jt808.AVProperties, error)
	Playback(jt808.PlaybackInput) (string, error)
	PlaybackControl(jt808.PlaybackControlInput) error
	QueryResources(jt808.ResourceQuery) ([]jt808.Resource, error)
	Upload(jt808.UploadInput) (uint16, error)
	UploadControl(jt808.UploadControlInput) error
	PTZ(jt808.PTZInput) error
}

func (h *Handler) SetJT808Server(svr jt808Signaling) {
	h.jt808Server = svr
}

func (h *Handler) SetGB28181Restarter(r GB28181Restarter) {
	h.gb28181Restarter = r
}

func (h *Handler) SetSnapshotManager(mgr *camera.SnapshotManager) {
	h.snapshotMgr = mgr
}

func (h *Handler) SetBanManager(mgr BanManager) {
	h.banMgr = mgr
}

// --- Per-camera streaming protocols endpoint ---

// cameraProtocolsResponse is the response for GET /api/cameras/{id}/protocols.
type cameraProtocolsResponse struct {
	Protocols    []ProtocolDetail    `json:"protocols"`
	Encoding     string              `json:"encoding"`
	Default      string              `json:"default"`
	StreamStatus *cameraStreamStatus `json:"stream_status,omitempty"`
}

type cameraStreamStatus struct {
	Engine      string                `json:"engine"`
	StreamID    string                `json:"stream_id"`
	AppName     string                `json:"app_name,omitempty"`
	Active      bool                  `json:"active"`
	Publisher   *cameraSessionStatus  `json:"publisher,omitempty"`
	Subscribers []cameraSessionStatus `json:"subscribers,omitempty"`
	VideoCodec  string                `json:"video_codec,omitempty"`
	AudioCodec  string                `json:"audio_codec,omitempty"`
	InFPS       float64               `json:"in_fps,omitempty"`
	LastError   string                `json:"last_error,omitempty"`
}

type cameraSessionStatus struct {
	SessionID         string `json:"session_id"`
	Protocol          string `json:"protocol"`
	Remote            string `json:"remote,omitempty"`
	BitrateKbits      int    `json:"bitrate_kbits,omitempty"`
	ReadBitrateKbits  int    `json:"read_bitrate_kbits,omitempty"`
	WriteBitrateKbits int    `json:"write_bitrate_kbits,omitempty"`
}

// getCameraID returns the URL-decoded camera ID from the request.
// This handles IDs with colons (e.g., GB28181 device:channel) that get encoded as %3A.
func getCameraID(r *http.Request) string {
	id := chi.URLParam(r, "id")
	if decoded, err := url.PathUnescape(id); err == nil {
		return decoded
	}
	return id
}

func (h *Handler) mediaPlayURL(ctx context.Context, cameraID, protocol string) (*url.URL, error) {
	if h.mediaEngine == nil {
		return nil, nil
	}
	playURL, err := h.mediaEngine.BuildPlayURL(ctx, media.PlayURLRequest{
		StreamID: cameraID,
		AppName:  "live",
		Protocol: protocol,
	})
	if err != nil || playURL == nil || playURL.URL == "" {
		return nil, err
	}
	u, err := url.Parse(playURL.URL)
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (h *Handler) mediaHLSResourceURL(ctx context.Context, cameraID, tail string, rawQuery string) (*url.URL, error) {
	isLLHLS := isLLHLSResource(tail, rawQuery)

	var baseURL *url.URL
	var err error
	if isLLHLS {
		// LL-HLS → lalmax (port 12090)
		baseURL, err = h.mediaPlayURL(ctx, cameraID, "ll-hls")
	} else {
		// Regular HLS → lal (port 8080)
		baseURL, err = h.mediaPlayURL(ctx, cameraID, "hls")
	}
	if err != nil || baseURL == nil {
		return baseURL, err
	}

	resource := *baseURL
	cleanTail := strings.TrimPrefix(tail, "/")
	if cleanTail != "" && cleanTail != "index.m3u8" {
		resource.Path = path.Join(path.Dir(baseURL.Path), cleanTail)
	}
	if rawQuery != "" {
		if resource.RawQuery == "" {
			resource.RawQuery = rawQuery
		} else {
			resource.RawQuery = resource.RawQuery + "&" + rawQuery
		}
	}
	return &resource, nil
}

func isLLHLSResource(tail string, rawQuery string) bool {
	if strings.Contains(rawQuery, "ll-hls=1") {
		return true
	}
	cleanTail := strings.TrimPrefix(tail, "/")
	ext := strings.ToLower(path.Ext(cleanTail))
	if ext == ".m3u8" && cleanTail != "" && cleanTail != "index.m3u8" {
		return true
	}
	return ext == ".mp4" || ext == ".m4s" || ext == ".cmfv" || ext == ".cmfa"
}

func (h *Handler) proxyMediaRequest(w http.ResponseWriter, r *http.Request, upstream *url.URL) error {
	if upstream == nil {
		return fmt.Errorf("upstream URL is nil")
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream.String(), r.Body)
	if err != nil {
		return err
	}
	req.Header = r.Header.Clone()
	resp, err := h.playProxyClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	copyHeaderFiltered(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	return copyBodyFlush(w, resp.Body)
}

func copyBodyFlush(dst http.ResponseWriter, src io.Reader) error {
	buf := make([]byte, 32*1024)
	flusher, _ := dst.(http.Flusher)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func copyHeaderFiltered(dst, src http.Header) {
	for k := range dst {
		dst.Del(k)
	}
	for k, values := range src {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range values {
			dst.Add(k, v)
		}
	}
}

func isHopByHopHeader(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade", "content-length":
		return true
	default:
		return false
	}
}

func encodeUpstreamSessionLocation(raw string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeUpstreamSessionLocation(token string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (h *Handler) applyHLSAvailability(protocols []ProtocolDetail) []ProtocolDetail {
	if h.config == nil || h.config.IsHLSEnabled() {
		return protocols
	}
	for i := range protocols {
		switch protocols[i].Protocol {
		case "hls", "ll-hls":
			protocols[i].Available = false
			protocols[i].Reason = "Enable HLS in Settings"
			protocols[i].PlayURL = ""
			protocols[i].Backend = ""
		}
	}
	return protocols
}

// handleCameraProtocols handles GET /api/cameras/{id}/protocols.
// It returns the available streaming protocols for a specific camera
// based on its encoding and the registered stream handlers.
func (h *Handler) handleCameraProtocols(w http.ResponseWriter, r *http.Request) {
	id := getCameraID(r)

	cam, err := h.db.GetCamera(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get camera")
		return
	}
	if cam == nil {
		writeError(w, http.StatusNotFound, "camera not found")
		return
	}

	encoding := cam.Encoding
	if encoding == "" {
		encoding = cam.StreamEncoding
	}

	// If encoding still unknown (e.g. ONVIF auto-detect), probe the running recorder
	if encoding == "" && h.camMgr != nil {
		if rec := h.camMgr.GetRecorder(id); rec != nil {
			codec, _, _, _ := getCodecParams(rec)
			if codec != "" {
				encoding = string(codec)
			}
		}
	}

	var protocols []ProtocolDetail
	if h.streamRegistry != nil {
		if encoding != "" {
			protocols = h.streamRegistry.ProtocolsDetailForCodec(model.Format(encoding))
		} else {
			// Encoding unknown — show all protocols as potentially available
			protocols = h.streamRegistry.ProtocolsDetailForCodec(model.FormatH264)
		}
	}
	if protocols == nil {
		protocols = []ProtocolDetail{}
	}
	protocols = h.applyHLSAvailability(protocols)

	// Determine default protocol: prefer user-configured default, then fallback order
	defaultProto := ""
	if h.config != nil && h.config.Streaming.DefaultProtocol != "" {
		for _, p := range protocols {
			if p.Protocol == h.config.Streaming.DefaultProtocol && p.Available {
				defaultProto = h.config.Streaming.DefaultProtocol
				break
			}
		}
	}
	if defaultProto == "" {
		for _, preferred := range []string{"webrtc", "flv", "ll-hls", "hls"} {
			for _, p := range protocols {
				if p.Protocol == preferred && p.Available {
					defaultProto = preferred
					break
				}
			}
			if defaultProto != "" {
				break
			}
		}
	}

	streamID, quality := h.resolvePlayStreamID(r, id)
	w.Header().Set("X-Stream-Quality", quality)
	protocols = h.attachMediaPlayURLs(r.Context(), streamID, protocols)
	for i := range protocols {
		if protocols[i].Protocol == "wasm" && protocols[i].Available {
			protocols[i].PlayURL = "/api/cameras/" + id + "/stream/ws"
			protocols[i].Backend = "builtin-ws"
		}
	}
	if quality == "sub" {
		for i := range protocols {
			switch protocols[i].Protocol {
			case "wasm":
				protocols[i].PlayURL = "/api/cameras/" + id + "/stream/ws"
			case "hls", "ll-hls":
				if protocols[i].Available {
					protocols[i].PlayURL = "/api/cameras/" + id + "/stream/sub/index.m3u8"
					if protocols[i].Protocol == "ll-hls" {
						protocols[i].PlayURL += "?ll-hls=1"
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, cameraProtocolsResponse{
		Protocols:    protocols,
		Encoding:     encoding,
		Default:      defaultProto,
		StreamStatus: h.getCameraStreamStatus(r.Context(), id),
	})
}

func (h *Handler) attachMediaPlayURLs(ctx context.Context, cameraID string, protocols []ProtocolDetail) []ProtocolDetail {
	if len(protocols) == 0 {
		return protocols
	}
	for i := range protocols {
		if !protocols[i].Available {
			continue
		}
		if playURL, backend, ok := h.protocolPlayURL(ctx, cameraID, protocols[i].Protocol); ok {
			protocols[i].PlayURL = playURL
			protocols[i].Backend = backend
			continue
		}
	}
	return protocols
}

func (h *Handler) protocolPlayURL(ctx context.Context, cameraID, protocol string) (string, string, bool) {
	switch protocol {
	case "wasm":
		if h.wsMgr == nil {
			return "", "", false
		}
		return "/api/cameras/" + cameraID + "/stream/ws", "builtin-ws", true
	case "hls", "ll-hls", "webrtc", "flv", "ws-flv", "fmp4", "rtsp", "rtmp", "whip":
		if h.mediaEngine != nil {
			playURL, err := h.mediaEngine.BuildPlayURL(ctx, media.PlayURLRequest{
				StreamID: cameraID,
				AppName:  "live",
				Protocol: protocol,
			})
			if err == nil && playURL != nil && playURL.URL != "" {
				return playURL.URL, "lalmax", true
			}
		}
	}

	return "", "", false
}

func (h *Handler) getCameraStreamStatus(ctx context.Context, cameraID string) *cameraStreamStatus {
	if h.mediaEngine == nil {
		return nil
	}
	streamID := h.cameraIngestStreamID(ctx, cameraID)
	if streamID == "" {
		return &cameraStreamStatus{Engine: "lalmax"}
	}
	info, err := h.mediaEngine.GetStream(ctx, streamID)
	if err != nil {
		return &cameraStreamStatus{
			Engine:    "lalmax",
			StreamID:  streamID,
			LastError: err.Error(),
		}
	}
	if info == nil {
		return &cameraStreamStatus{
			Engine:   "lalmax",
			StreamID: streamID,
		}
	}

	status := &cameraStreamStatus{
		Engine:     "lalmax",
		StreamID:   info.StreamID,
		AppName:    info.AppName,
		Active:     info.Active,
		VideoCodec: info.VideoCodec,
		AudioCodec: info.AudioCodec,
		InFPS:      info.InFPS,
	}
	if info.Publisher != nil {
		status.Publisher = &cameraSessionStatus{
			SessionID:         info.Publisher.SessionID,
			Protocol:          info.Publisher.Protocol,
			Remote:            info.Publisher.Remote,
			BitrateKbits:      info.Publisher.BitrateKbits,
			ReadBitrateKbits:  info.Publisher.ReadBitrateKbits,
			WriteBitrateKbits: info.Publisher.WriteBitrateKbits,
		}
	}
	status.Subscribers = sessionStatusesFromInfo(info.Subscribers)
	return status
}

// handleCapabilities handles GET /api/capabilities.
// It returns the server's ingest capabilities (RTMP, SRT).
func (h *Handler) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	resp := capabilitiesResponse{}

	if h.config.RTMP.Enabled != nil && *h.config.RTMP.Enabled {
		resp.Ingest.RTMP = &protocolCapability{
			Enabled: true,
			Port:    1935, // lalmax default RTMP port
		}
	} else {
		resp.Ingest.RTMP = &protocolCapability{
			Enabled: false,
			Port:    1935,
		}
	}

	if h.config.SRT.Enabled != nil && *h.config.SRT.Enabled {
		resp.Ingest.SRT = &protocolCapability{
			Enabled: true,
			Port:    9000, // lalmax default SRT port
		}
	} else {
		resp.Ingest.SRT = &protocolCapability{
			Enabled: false,
			Port:    9000,
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

type ptzPresetAdapter struct {
	cm *camera.CameraManager
}

func (a ptzPresetAdapter) GoToPreset(ctx context.Context, cameraID, token string) error {
	if a.cm == nil {
		return nil
	}
	ptz, err := a.cm.GetONVIFPTZController(ctx, cameraID)
	if err != nil {
		return err
	}
	return ptz.GoToPreset(ctx, token)
}
