package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	authmw "github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
)

var errRestartRequested = errors.New("in-place restart requested")

// Start retains the signal-driven entry point for internal callers.
func (a *App) Start() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return a.Run(ctx)
}

// Run owns application cleanup whether startup succeeds, fails, or is canceled.
func (a *App) Run(parent context.Context) (runErr error) {
	a.lifecycleMu.Lock()
	if a.stopping || a.cancel != nil {
		a.lifecycleMu.Unlock()
		return errors.New("application already running or stopped")
	}
	starting := true
	defer func() {
		if starting {
			a.lifecycleMu.Unlock()
		}
		if stopErr := a.Stop(); stopErr != nil {
			if runErr == errRestartRequested {
				runErr = stopErr
			} else {
				runErr = errors.Join(runErr, stopErr)
			}
		}
	}()
	if parent.Err() != nil {
		return nil
	}
	// Reserve the HTTP listener before launching any runtime workers.
	listener, err := (&net.ListenConfig{}).Listen(parent, "tcp", a.httpServer.Addr)
	if err != nil {
		if parent.Err() != nil {
			return nil
		}
		return fmt.Errorf("listen HTTP: %w", err)
	}
	defer listener.Close()
	if a.apiHandler != nil && a.watcher != nil {
		a.apiHandler.SetConfigWatcher(a.watcher)
	}
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	a.startCtx = ctx
	if a.sfuRuntime != nil {
		a.sfuRuntime.Start(ctx)
	}
	if a.jt808Svr != nil {
		if err := a.jt808Svr.Start(); err != nil {
			return fmt.Errorf("start JT808 signaling: %w", err)
		}
	}

	if a.cfg != nil && a.cfg.VoIP.Enable {
		if err := a.RestartVoIP(ctx, &a.cfg.VoIP); err != nil {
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

	// Start camera manager
	go func() {
		if err := a.camMgr.Start(ctx); err != nil {
			slog.Error("camera manager", "error", err)
		}
	}()

	// Start recording scheduler: any lalmax stream with an active plan gets a record task.
	a.recSched = recorder.NewRecordingScheduler(a.db)
	a.recSched.SetPlanner(a.recPlanner)
	a.recSched.SetTasks(a.recTasks)
	a.recSched.SetEventActive(a.eventActive)
	a.recSched.SetAliveStreams(a.aliveRecordingStreams)
	a.camMgr.SetStreamEventsRestored(a.recSched.ReconcileNow)
	if a.groupWriter != nil {
		a.recSched.SetWriteSwitch(func(streamID string, want bool) bool {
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
		a.recSched.SetSourceReconciler(a.iptvSvc.ReconcileSources)
		a.iptvSvc.StartRefreshLoop(ctx)
	}
	a.recSched.Start(ctx)
	if a.apiHandler != nil {
		a.apiHandler.SetRecordingReconciler(func(context.Context) { a.recSched.ReconcileNow() })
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
		go a.eventArchive.Start(ctx)
	}

	// Start merge manager
	go func() {
		if a.cfg.Merge.Enabled {
			a.mergeMgr.Run(ctx)
			slog.Info("merge-manager stopped")
		}
	}()
	go func() {
		if a.cfg.Merge.IsRollingEnabled() {
			coord := merge.NewRollingCoordinator(a.mergeMgr, func() config.MergeConfig { return a.cfg.Merge }, a.eventBus)
			coord.Start(ctx)
			slog.Info("rolling-merge stopped")
		}
	}()

	// Start cleanup manager
	go a.cleanupMgr.Run(ctx)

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
		go func() {
			if err := a.ftpServer.Start(ctx); err != nil {
				slog.Error("ftp", "error", err)
			}
		}()
	}

	if a.transcodeService != nil {
		go a.transcodeService.Run(ctx)
		if a.apiHandler != nil {
			go a.apiHandler.RunHAPreload(ctx)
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
		// Copy the scheduler before the goroutine. Stop nils the field while
		// this startup path may still be reconciling.
		recSched := a.recSched
		go func() {
			if err := a.mediaEngine.Start(ctx); err != nil {
				slog.Error("media engine", "error", err)
				return
			}
			if a.apiHandler != nil {
				a.apiHandler.RestoreCreatedPulls(ctx)
			}
			if recSched != nil {
				recSched.ReconcileNow()
			}
		}()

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
		go a.camMgr.MonitorStreamEvents(ctx)
	}

	if a.dlna != nil && a.dlna.Enabled() {
		if err := a.dlna.Start(ctx); err != nil {
			slog.Warn("DLNA service failed to start", "error", err)
		}
	}

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("lalmax-nvr listening", "version", appVersion, "addr", listener.Addr().String())
		serveErr <- a.httpServer.Serve(listener)
	}()
	starting = false
	a.lifecycleMu.Unlock()

	select {
	case <-ctx.Done():
		return nil
	case <-a.restartRequest:
		// Allow the settings response to reach the client before draining HTTP.
		timer := time.NewTimer(300 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return errRestartRequested
		}
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve HTTP: %w", err)
	}
}

// Stop is safe to call concurrently and returns a bounded shutdown error.
func (a *App) Stop() error {
	a.stopOnce.Do(func() {
		a.lifecycleMu.Lock()
		a.stopping = true
		if a.cancel != nil {
			a.cancel()
		}
		a.lifecycleMu.Unlock()
		a.stopErr = a.stopServices()
	})
	return a.stopErr
}

func (a *App) stopServices() error {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	done := make(chan error, 1)
	go func() {
		var shutdownErrors []error
		log := authmw.ComponentLogger("server")
		log.Info("shutting down...")
		if a.httpServer != nil {
			if err := a.httpServer.Shutdown(shutdownCtx); err != nil {
				_ = a.httpServer.Close()
				shutdownErrors = append(shutdownErrors, fmt.Errorf("shutdown HTTP: %w", err))
			}
		}
		if a.transcodeManager != nil {
			if err := a.transcodeManager.Close(shutdownCtx); err != nil {
				log.Warn("transcoding shutdown incomplete", "error", err)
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
			if slog.Default() == a.installedLogger {
				slog.SetDefault(a.previousLogger)
			}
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

		// 2. FTP server
		if a.ftpServer != nil {
			log.Info("stopping FTP server")
			a.ftpServer.Close()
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
		if a.recTasks != nil {
			log.Info("stopping record tasks")
			a.recTasks.StopAll()
		}
		if a.groupWriter != nil {
			log.Info("stopping group recorder")
			a.groupWriter.Close()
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
		a.gb28181Mu.Lock()
		if a.gbWHEPHook != nil {
			a.gbWHEPHook.SetEnabled(false)
		}
		if a.gb28181Svr != nil {
			log.Info("stopping GB28181 SIP server")
			a.gb28181Svr.Stop()
			a.gb28181Svr = nil
		}
		a.gb28181Mu.Unlock()
		if a.jt808Svr != nil {
			log.Info("stopping JT808 signaling server")
			a.jt808Svr.Stop()
		}
		a.stopVoIP()

		if a.mediaEngine != nil {
			log.Info("stopping media engine")
			_ = a.mediaEngine.Shutdown(shutdownCtx)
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

		// 7.5. Health manager (before camera manager)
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

		if a.camMgr != nil {
			log.Info("stopping camera manager")
			a.camMgr.StopAllStreamRecordings()
			if err := a.camMgr.Stop(); err != nil {
				shutdownErrors = append(shutdownErrors, fmt.Errorf("stop cameras: %w", err))
			}
		}
		if a.otelProvider != nil {
			log.Info("flushing OpenTelemetry providers")
			if err := a.otelProvider.Shutdown(shutdownCtx); err != nil {
				log.Warn("OpenTelemetry shutdown error", "error", err)
			}
		}

		// 9. Storage (DB)
		log.Info("closing database")
		if a.db != nil {
			if err := a.db.Close(); err != nil {
				shutdownErrors = append(shutdownErrors, fmt.Errorf("close database: %w", err))
			}
		}
		log.Info("shutdown complete")
		log.Info("lalmax-nvr stopped")

		done <- errors.Join(shutdownErrors...)
	}()

	select {
	case err := <-done:
		return err
	case <-shutdownCtx.Done():
		return fmt.Errorf("shutdown application: %w", shutdownCtx.Err())
	}
}
