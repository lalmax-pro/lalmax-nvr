package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/lalmax-pro/lalmax-nvr/internal/api"
	"github.com/lalmax-pro/lalmax-nvr/internal/emby"
	"github.com/lalmax-pro/lalmax-nvr/internal/iptv"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
)

// wireTranscoding restores media identity and assembles the transcoding service
// before the router can expose playback or write endpoints.
func (a *App) wireTranscoding(handler *api.Handler) error {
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
	// Restore trusted physical identities before requests or publishers can run.
	if ids, err := a.db.ListTranscodeOutputIDs(context.Background()); err != nil {
		return fmt.Errorf("load internal output registry: %w", err)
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
	return nil
}

// wirePlaybackIntegrations keeps the HLS puller shared by IPTV and Emby.
func (a *App) wirePlaybackIntegrations(handler *api.Handler) {
	var puller media.HLSPuller
	if (a.iptvSvc == nil || a.embySvc == nil) && a.mediaEngine != nil {
		if a.hlsPuller == nil {
			a.hlsPuller = media.NewHLSPullManager(a.mediaEngine)
			a.hlsPuller.SetSessionCallback(a.historyMgr.RecordHLSPullSessionState)
			a.hlsPuller.SetPullErrorCallback(a.historyMgr.RecordHLSPullAttemptError)
			a.hlsPuller.SetMaxTasks(a.cfg.IPTV.MaxConcurrentPulls)
		}
		puller = a.hlsPuller
	}
	if a.iptvSvc == nil {
		a.iptvSvc = iptv.NewService(a.db, puller)
	}
	if a.embySvc == nil {
		a.embySvc = emby.NewService(a.db, puller)
		if err := a.embySvc.Recover(context.Background()); err != nil {
			slog.Warn("Emby publication recovery failed", "error", err)
		}
	}
	handler.SetIPTVService(a.iptvSvc)
	handler.SetEmbyService(a.embySvc)
}
