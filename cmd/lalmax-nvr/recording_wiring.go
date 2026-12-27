package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/recording"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
)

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
	if a.eventMgr == nil || a.camMgr == nil {
		return false
	}
	// Event windows are keyed by device. A stream can be named after
	// another device that has since moved to a different binding.
	cam := a.camMgr.CameraByStream(streamID)
	return cam != nil && a.deviceEventActive(streamID, cam.ID)
}

func (a *App) deviceEventActive(streamID, cameraID string) bool {
	if allowed, loaded := a.recPlanner.EventAllowed(streamID); loaded && !allowed {
		return false
	}
	return a.eventMgr != nil && a.eventMgr.IsActive(cameraID)
}

func (a *App) plannedSFURecording(streamID string) bool {
	_, temporary := a.meetRecordings.Load(streamID)
	if enabled, _ := a.recPlanner.PlanEnabled(streamID); !enabled && !temporary {
		return false
	}
	if wanted, _ := a.recPlanner.ShouldRecord(streamID); !wanted || !a.mediaAuth.ActiveInternalPublisher(streamID) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	registered, err := a.sfuRecordingSourceTime(ctx, streamID)
	return err == nil && registered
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
		a.groupWriter.SetG726Sources(a.cfg.Media.G726Sources)
		a.groupWriter.RequireAudio(a.cfg.Media.RecordingAudio != "allow_video_only")
		a.camMgr.SetGroupWriter(a.groupWriter)
	}
	tasks := recorder.NewTaskManager(a.mediaEngine, a.store, a.db, a.metrics, a.eventBus, segDur)
	tasks.SetRecordingProfiles(a.cfg.Media.RecordingProfiles)
	tasks.SetRecordingRoute(a.cfg.Media.RecordingEngine, a.cfg.Media.RecordingRoute, a.cfg.Media.RecordingAudio == "allow_video_only")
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
		return recorder.StreamOwner{BindingRevision: cam.BindingRevision,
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
		if a.mediaAuth.InternalPlaybackRequired(streamID) && !a.plannedSFURecording(streamID) {
			return true
		}
		if media.IsSubStreamID(streamID) {
			return true
		}
		cam := a.camMgr.CameraByStream(streamID)
		if cam == nil {
			return false
		}
		if a.camMgr.RecordingPaused(cam.ID) {
			return true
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
		planActive := false
		if a.recPlanner != nil {
			planActive, _ = a.recPlanner.ShouldRecord(streamID)
		}
		return recording.Wanted(planActive, a.eventActive(streamID))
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
	if cam != nil && a.recSched != nil && a.camMgr.UsesScheduledRecording(*cam) {
		a.recSched.ReconcileNow()
		return nil
	}
	if cam != nil && a.recTasks != nil && a.camMgr.RecordsViaTask(*cam) {
		return a.recTasks.Ensure(ctx, config.IngestStreamID(*cam))
	}
	return a.camMgr.ResumeRecording(ctx, cameraID)
}

func (a *App) pauseEventRecording(ctx context.Context, cameraID string) error {
	cam := a.camMgr.GetCameraConfig(cameraID)
	if cam != nil && a.recSched != nil && a.camMgr.UsesScheduledRecording(*cam) {
		a.recSched.ReconcileNow()
		return nil
	}
	if cam != nil && a.recTasks != nil && a.camMgr.RecordsViaTask(*cam) {
		return a.recTasks.Stop(ctx, config.IngestStreamID(*cam), recorder.ReasonPlanInactive)
	}
	return a.camMgr.PauseRecording(ctx, cameraID)
}

func (a *App) startRecording(ctx context.Context) {
	// Recording plans are the only thing that starts recording. Load them before
	// the camera manager starts so its first decision already sees them.
	if err := a.recPlanner.Refresh(ctx); err != nil {
		slog.Error("failed to load recording plans", "error", err)
	}
	a.camMgr.SetRecordingDecision(a.recPlanner.ShouldRecord)
	a.camMgr.SetRecordingModeSource(a.recPlanner.Mode)

	// Start recording scheduler: any lalmax stream with an active plan gets a record task.
	a.recSched = recorder.NewRecordingScheduler(a.db)
	a.recSched.SetPlanner(a.recPlanner)
	a.recSched.SetTasks(a.recTasks)
	a.recSched.SetEventActive(a.eventActive)
	a.recSched.SetDeviceEventActive(func(streamID, cameraID string) bool {
		cam := a.camMgr.CameraByStream(streamID)
		return cam != nil && cam.ID == cameraID && a.deviceEventActive(streamID, cameraID)
	})
	a.recSched.SetAliveStreams(a.aliveRecordingStreams)
	a.camMgr.SetRecordingReconciler(a.recSched.ReconcileNow)
	a.recSched.SetWriteSwitch(a.camMgr.ReconcilePlannedWriter)
	if a.groupWriter != nil {
		go a.groupWriter.Run(ctx)
	}
	if a.iptvSvc != nil {
		a.recSched.SetSourceReconciler(a.iptvSvc.ReconcileSources)
		a.iptvSvc.StartRefreshLoop(ctx)
	}
	a.recSched.Start(ctx)
	sched := a.recSched
	if a.apiHandler != nil {
		a.apiHandler.SetRecordingReconciler(func(context.Context) { sched.ReconcileNow() })
	}

	// Join the initial camera pass before tearing down recorder dependencies.
	a.cameraStartDone = make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		if err := a.camMgr.Start(ctx); err != nil {
			slog.Error("camera manager", "error", err)
		}
	}(a.cameraStartDone)

	a.gbRecordingDone = make(chan struct{})
	go func() {
		defer close(a.gbRecordingDone)
		a.runGBRecording(ctx)
	}()
	a.bindingReconcileDone = make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		a.camMgr.RunBindingReconciler(ctx)
	}(a.bindingReconcileDone)
}
