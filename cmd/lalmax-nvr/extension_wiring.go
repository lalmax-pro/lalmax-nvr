package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/emby"
	"github.com/lalmax-pro/lalmax-nvr/internal/iptv"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
)

// Restore internal identities before the media engine can admit publishers or
// route playback. An unavailable registry must make bootstrap fail closed.
func (a *App) restoreTranscodeOutputs(ctx context.Context) error {
	ids, err := a.db.ListTranscodeOutputIDs(ctx)
	if err != nil {
		return fmt.Errorf("load internal output registry: %w", err)
	}
	for _, id := range ids {
		a.mediaAuth.RestoreInternalStream(id)
	}
	return nil
}

func (a *App) wireTranscode(ctx context.Context) error {
	cfg := a.cfg
	// Capture runtime configuration at bootstrap; changes to executable paths or
	// media listener settings require a restart before starting new transcodes.
	transcodeCfg := *cfg
	transcodeCfg.RTMP.Enabled = cloneBool(cfg.RTMP.Enabled)
	transcodeCfg.RTMP.StreamKeys = cloneStringMap(cfg.RTMP.StreamKeys)
	transcodeCfg.Auth.PlaybackTokens = make(map[string]string, len(cfg.Auth.PlaybackTokens))
	for id, token := range cfg.Auth.PlaybackTokens {
		transcodeCfg.Auth.PlaybackTokens[id] = token
	}
	if err := a.restoreTranscodeOutputs(ctx); err != nil {
		return err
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
	a.transcodeProbe = transcode.NewProbeService(nil)
	a.transcodeService = transcode.NewService(a.db, a.transcodeManager, a.transcodeProbe, cfg.Transcoding)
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
	return nil
}

// IPTV and Emby share one managed HLS puller, independent of router builds.
func (a *App) wireLibrarySources(ctx context.Context) {
	var puller media.HLSPuller
	if a.mediaEngine != nil {
		a.hlsPuller = media.NewHLSPullManager(a.mediaEngine)
		a.hlsPuller.SetSessionCallback(a.historyMgr.RecordHLSPullSessionState)
		a.hlsPuller.SetPullErrorCallback(a.historyMgr.RecordHLSPullAttemptError)
		a.hlsPuller.SetMaxTasks(a.cfg.IPTV.MaxConcurrentPulls)
		puller = a.hlsPuller
	}
	a.iptvSvc = iptv.NewService(a.db, puller)
	a.embySvc = emby.NewService(a.db, puller)
	if err := a.embySvc.Recover(ctx); err != nil {
		slog.Warn("Emby publication recovery failed", "error", err)
	}
}

// rollbackAssembly only closes resources that can be acquired by NewApp.
// The shutdown path owns running workers once Start is reached.
func (a *App) rollbackAssembly() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if a.transcodeManager != nil {
		_ = a.transcodeManager.Close(ctx)
	}
	if a.sfuRuntime != nil {
		_ = a.sfuRuntime.Close(ctx)
	}
	if a.groupWriter != nil {
		a.groupWriter.Close()
	}
	if a.otelProvider != nil {
		_ = a.otelProvider.Shutdown(ctx)
	}
	if a.gb28181Svr != nil {
		a.gb28181Svr.Stop()
	}
	if a.relayMgr != nil {
		a.relayMgr.Stop()
	}
	if a.mediaEngine != nil {
		_ = a.mediaEngine.Shutdown(ctx)
	}
	a.closeRemoteLogger()
	if a.db != nil {
		_ = a.db.Close()
	}
}

func (a *App) closeRemoteLogger() {
	if a.remoteLogHandler == nil {
		return
	}
	if a.installedLogger != nil && slog.Default() == a.installedLogger {
		slog.SetDefault(a.originalLogger)
	}
	a.remoteLogHandler.Close()
}
