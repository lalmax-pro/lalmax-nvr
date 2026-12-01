package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/lalmax-pro/lalmax-nvr/internal/otaprobe"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"github.com/stretchr/testify/require"
)

func TestSelectOTAFFmpeg(t *testing.T) {
	configured := filepath.Join(t.TempDir(), "ffmpeg-configured")
	override := filepath.Join(t.TempDir(), "ffmpeg-override")
	for _, tc := range []struct {
		name, configured, override, want string
	}{
		{"default tool", "", "", "ffmpeg"},
		{"configured path", configured, "", configured},
		{"configured name", "ffmpeg-next", "", "ffmpeg-next"},
		{"configured relative path", "tools/ffmpeg", "", "tools/ffmpeg"},
		{"OTA override", configured, override, override},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectOTAFFmpeg(transcode.Config{FFmpegPath: tc.configured}, tc.override)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	_, err := selectOTAFFmpeg(transcode.Config{FFmpegPath: configured}, "tools/ffmpeg")
	require.ErrorContains(t, err, "NVR_UPDATE_FFMPEG must be absolute")
}

func TestOTATrialRestrictsWritesUntilCommit(t *testing.T) {
	trial := filepath.Join(t.TempDir(), "trial")
	require.NoError(t, os.WriteFile(trial, []byte("pending"), 0644))
	runtime := &otaRuntime{trialFile: trial}
	active, err := runtime.readTrialMarker()
	require.NoError(t, err)
	require.True(t, active)
	runtime.trial.Store(active)

	request := httptest.NewRequest(http.MethodPost, "/api/cameras", nil)
	require.False(t, runtime.allowRequest(request))
	require.False(t, runtime.allowRequest(httptest.NewRequest(http.MethodDelete, "/dav/old.mp4", nil)))
	require.True(t, runtime.allowRequest(httptest.NewRequest(http.MethodGet, "/api/upgrade/install/tasks/an-id", nil)))
	require.True(t, runtime.allowRequest(httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, os.Remove(trial))
	require.True(t, runtime.waitForCommit(ctx))
	require.True(t, runtime.allowRequest(request))
}

func TestOTAShutdownReceiptMatchesLiveChallenge(t *testing.T) {
	cache := t.TempDir()
	runtime := &otaRuntime{cache: cache, invocation: "invocation-1"}
	receiptPath := filepath.Join(cache, otaprobe.ShutdownReceipt)
	require.NoError(t, runtime.attestStop())
	require.NoFileExists(t, receiptPath)
	runtime.prepared = otaprobe.StopRequest{InvocationID: runtime.invocation, TaskID: "this-is-a-test-stop-nonce"}
	runtime.maintenanceUntil.Store(time.Now().Add(time.Minute).UnixNano())
	require.NoError(t, runtime.attestStop())
	bytes, err := os.ReadFile(receiptPath)
	require.NoError(t, err)
	var receipt otaprobe.Receipt
	require.NoError(t, json.Unmarshal(bytes, &receipt))
	require.Equal(t, runtime.prepared.TaskID, receipt.TaskID)
	require.Equal(t, runtime.invocation, receipt.InvocationID)
	require.Equal(t, os.Getpid(), receipt.PID)
	require.False(t, receipt.CompletedAt.IsZero())
	runtime.maintenanceUntil.Store(time.Now().Add(-time.Second).UnixNano())
	require.NoError(t, os.Remove(receiptPath))
	require.NoError(t, runtime.attestStop())
	require.NoFileExists(t, receiptPath)
}

func TestOTARecordingProbeRequiresDecodedFrame(t *testing.T) {
	o, path := otaTestClip(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.True(t, o.playable(ctx, model.Recording{FilePath: path, Format: model.FormatH264}))
	invalid := filepath.Join(o.dataDir, "truncated.mp4")
	require.NoError(t, os.WriteFile(invalid, []byte("broken file"), 0600))
	require.False(t, o.playable(ctx, model.Recording{FilePath: invalid, Format: model.FormatH264}))
	linked := filepath.Join(o.dataDir, "linked.mp4")
	require.NoError(t, os.Symlink(path, linked))
	require.False(t, o.playable(ctx, model.Recording{FilePath: linked, Format: model.FormatH264}))
}

func TestOTARecordingProbeDecodesAudioOnlyOpus(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(root, "recording.mp4")
	mp4 := muxer.NewMP4Muxer(path)
	track, err := mp4.AddAudioTrack(string(model.AudioOpus), nil)
	require.NoError(t, err)
	for i := range 20 {
		require.NoError(t, mp4.WriteAudioSample(track, []byte{0xf8, 0xff, 0xfe}, time.Duration(i)*20*time.Millisecond, 20*time.Millisecond))
	}
	require.NoError(t, mp4.Close())

	probe := &otaRuntime{dataDir: root, ffmpeg: ffmpeg}
	require.True(t, probe.playable(t.Context(), model.Recording{FilePath: path, Format: model.FormatOpus}))
	require.False(t, probe.playable(t.Context(), model.Recording{FilePath: path, Format: model.FormatH264}))
}

func otaTestClip(t *testing.T) (*otaRuntime, string) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(root, "recording.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=s=96x64:d=0.25",
		"-c:v", "mpeg4", "-y", path)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return &otaRuntime{dataDir: root, ffmpeg: ffmpeg, segmentDuration: 30 * time.Second}, path
}

type otaRecordingEngine struct{ listStreamsEngine }

func (e otaRecordingEngine) GetStream(context.Context, string) (*media.StreamInfo, error) {
	return &e.streams[0], nil
}

func (otaRecordingEngine) SubscribeFrames(context.Context, media.SubscribeFramesRequest) (media.FrameSubscription, error) {
	return otaRecordingSubscription{}, nil
}

type otaRecordingSubscription struct{}

func (otaRecordingSubscription) Frames() <-chan media.MediaFrame { return nil }
func (otaRecordingSubscription) Err() <-chan error               { return nil }
func (otaRecordingSubscription) Close() error                    { return nil }

type blockedRecordingEngine struct {
	otaRecordingEngine
	subscribed   chan struct{}
	subscription *blockedRecordingSubscription
}

func (e blockedRecordingEngine) SubscribeFrames(context.Context, media.SubscribeFramesRequest) (media.FrameSubscription, error) {
	close(e.subscribed)
	return e.subscription, nil
}

type blockedRecordingSubscription struct {
	otaRecordingSubscription
	closing     chan struct{}
	release     chan struct{}
	closeSignal sync.Once
}

func (s *blockedRecordingSubscription) Close() error {
	s.closeSignal.Do(func() { close(s.closing) })
	<-s.release
	return nil
}

func TestOTARecorderDrainTimeoutDoesNotPublishShutdownReceipt(t *testing.T) {
	cfg, cfgPath := testConfig(t)
	useHTTPMedia(cfg)
	app, err := NewApp(cfg, cfgPath)
	require.NoError(t, err)
	startedStop := false
	t.Cleanup(func() {
		if !startedStop {
			_ = app.Stop()
		}
	})
	subscription := &blockedRecordingSubscription{closing: make(chan struct{}), release: make(chan struct{})}
	var released sync.Once
	unblock := func() { released.Do(func() { close(subscription.release) }) }
	t.Cleanup(unblock)
	engine := blockedRecordingEngine{
		otaRecordingEngine: otaRecordingEngine{listStreamsEngine{
			Engine: app.mediaEngine, streams: []media.StreamInfo{{StreamID: "online", Active: true, VideoCodec: "h264"}},
		}},
		subscribed: make(chan struct{}), subscription: subscription,
	}
	app.recTasks = recorder.NewTaskManager(engine, app.store, app.db, nil, nil, 30*time.Second)
	require.NoError(t, app.recTasks.Ensure(t.Context(), "online"))
	select {
	case <-engine.subscribed:
	case <-time.After(5 * time.Second):
		t.Fatal("recorder never subscribed to the test stream")
	}
	app.ota = &otaRuntime{cache: t.TempDir(), invocation: "test-invocation",
		prepared: otaprobe.StopRequest{InvocationID: "test-invocation", TaskID: "test-task"}}
	app.ota.maintenanceUntil.Store(time.Now().Add(time.Minute).UnixNano())
	receipt := filepath.Join(app.ota.cache, otaprobe.ShutdownReceipt)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	shutdown := make(chan error, 1)
	startedStop = true
	go func() { shutdown <- app.stop(ctx) }()
	select {
	case <-subscription.closing:
	case <-ctx.Done():
		t.Fatal("application shutdown did not get to the recorder drain")
	}
	require.ErrorIs(t, <-shutdown, context.DeadlineExceeded)
	require.NoFileExists(t, receipt)
	unblock()
	require.Eventually(t, func() bool { return app.db.Ping(t.Context()) != nil }, 5*time.Second, 10*time.Millisecond)
	require.NoFileExists(t, receipt)
}

func TestOTARecordingWithoutFinalizedBaselineStillRequiresNewClip(t *testing.T) {
	ctx := context.Background()
	app := main3RecordingApp(t)
	runtime, clip := otaTestClip(t)
	app.ota = runtime
	engine := otaRecordingEngine{listStreamsEngine{
		Engine:  app.mediaEngine,
		streams: []media.StreamInfo{{StreamID: "online", Active: true, VideoCodec: "h264"}},
	}}
	app.mediaEngine = engine
	app.recTasks = recorder.NewTaskManager(engine, app.store, app.db, nil, nil, runtime.segmentDuration)
	for _, stream := range []string{"online", "offline"} {
		require.NoError(t, app.db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{
			ID: storage.NewRecordingPlanID(), StreamID: stream, Mode: storage.RecordingModeContinuous, Enabled: true,
		}))
	}
	require.NoError(t, app.recTasks.Ensure(ctx, "online"))
	baseline, err := app.otaBaseline(ctx)
	require.NoError(t, err)
	require.Equal(t, []otaprobe.Recording{
		{StreamID: "online", EndedAt: baseline.CapturedAt, SegmentSeconds: 30},
	}, baseline.Streams)

	runtime.startedAt = baseline.CapturedAt.Add(time.Second)
	verify := func() otaprobe.VerifyResult {
		t.Helper()
		payload, err := json.Marshal(otaprobe.VerifyRequest{After: runtime.startedAt, Streams: baseline.Streams})
		require.NoError(t, err)
		response := httptest.NewRecorder()
		app.verifyOTARecordings(response, httptest.NewRequest(http.MethodPost, "/v1/verify-recordings", bytes.NewReader(payload)))
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var result otaprobe.VerifyResult
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
		return result
	}
	require.Equal(t, []string{"online"}, verify().Pending)
	require.NoError(t, app.db.InsertRecording(ctx, &model.Recording{
		ID: "new-clip", CameraID: "adapt-cam", StreamID: "online", FilePath: clip,
		Format: model.FormatH264, StartedAt: runtime.startedAt.Add(time.Second),
		EndedAt: runtime.startedAt.Add(2 * time.Second), FileSize: 1,
	}))
	result := verify()
	require.Empty(t, result.Pending)
	require.Len(t, result.Recordings, 1)
	require.Equal(t, "new-clip", result.Recordings[0].RecordingID)
}

func TestOTARecordingProbeFindsEarliestDecodableClipAcrossPages(t *testing.T) {
	ctx := context.Background()
	app := main3RecordingApp(t)
	runtime, clip := otaTestClip(t)
	app.ota = runtime
	start := time.Now().UTC()
	for i := range 20 {
		path := clip
		if i < 9 {
			path = filepath.Join(runtime.dataDir, "missing.mp4")
		}
		at := start.Add(time.Duration(i) * time.Second)
		require.NoError(t, app.db.InsertRecording(ctx, &model.Recording{
			ID: fmt.Sprintf("clip-%02d", i), StreamID: "adapt-cam", CameraID: "adapt-cam", FilePath: path,
			Format: model.FormatH264, StartedAt: at, EndedAt: at.Add(time.Second), FileSize: 1,
		}))
	}
	first, err := app.findOTARecording(ctx, "adapt-cam", "adapt-cam", start, start)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.Equal(t, "clip-09", first.ID)
	last, err := app.findOTARecording(ctx, "adapt-cam", "adapt-cam", start, time.Time{})
	require.NoError(t, err)
	require.NotNil(t, last)
	require.Equal(t, "clip-19", last.ID)
}
