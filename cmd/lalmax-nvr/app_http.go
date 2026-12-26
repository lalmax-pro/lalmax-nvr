package main

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/ai"
	"github.com/lalmax-pro/lalmax-nvr/internal/ai/webhook"
	"github.com/lalmax-pro/lalmax-nvr/internal/api"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/docsportal"
	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	authmw "github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	ui "github.com/lalmax-pro/lalmax-nvr/internal/ui"
	"github.com/lalmax-pro/lalmax-nvr/internal/upload"
	"github.com/lalmax-pro/lalmax-nvr/internal/webdav"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// buildRouter constructs the chi router with all routes mounted.
func (a *App) buildRouter() http.Handler {
	cfg := a.cfg

	cloudProxy := api.NewLocalXiaomiAuth(cfg)
	handler := api.NewHandler(a.db, a.store, a.authMW, cfg, a.camMgr, a.configPath, a.mergeMgr, cloudProxy)
	if a.sfuRuntime != nil {
		handler.SetSFUBridgeRegistry(a.sfuRuntime.registry)
		handler.SetSFURoomManager(a.sfuRuntime.roomAdmin)
		handler.SetSFUSignaling(a.sfuRuntime.signal)
		handler.SetSFUTicketIssuer(a.sfuRuntime.tickets)
		handler.SetSFUInvitations(a.sfuRuntime.policy.invites, a.sfuRuntime.tickets)
	}
	if a.transcodeService != nil {
		handler.SetTranscodeProbeService(a.transcodeProbe)
		handler.SetTranscodeService(a.transcodeService)
		handler.SetTranscodePlayback(a.transcodeAdapter)
		handler.SetTranscodePlaybackAuthorization(a.mediaAuth)
		handler.SetDerivedRecorder(a.recTasks)
	}
	if a.mediaAuth != nil {
		handler.SetInternalMediaStreamCheck(a.mediaAuth.InternalPlaybackRequired)
	}
	handler.SetServiceLogPath(authmw.ResolveServiceLogPath())
	if a.dlna != nil {
		handler.SetDLNAApply(a.dlna.Apply)
	}
	handler.SetIPTVService(a.iptvSvc)
	handler.SetEmbyService(a.embySvc)
	a.apiHandler = handler
	handler.SetMultiUserAuthMW(a.multiUserMW)
	handler.SetRestartFunc(func() {
		select {
		case a.restartRequest <- struct{}{}:
		default:
		}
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
	handler.SetGBLivePlayback(gbLiveHTTP{app: a})
	handler.SetGBControls(a.gbControls())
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
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "embedded UI unavailable", http.StatusServiceUnavailable)
		})
	}
	fileServer := http.FileServer(http.FS(staticContent))
	// Static files served without auth — SPA handles login flow client-side.
	// All sensitive data is protected via API endpoints in handler.Routes().
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileServer.ServeHTTP(w, r)
	}))

	return r
}
