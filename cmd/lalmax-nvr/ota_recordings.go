package main

import (
	"context"
	"errors"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/otaprobe"
)

const (
	maxOTABaselineStreams = 512
	maxOTAVerifyStreams   = 64
)

func (a *App) otaBaseline(ctx context.Context) (otaprobe.Baseline, error) {
	baseline := otaprobe.Baseline{CapturedAt: time.Now().UTC(), Streams: []otaprobe.Recording{}}
	desired, err := a.db.DesiredRecordingStreams(ctx)
	if err != nil {
		return baseline, err
	}
	if len(desired) == 0 {
		return baseline, nil
	}
	streams, err := a.mediaEngine.ListStreams(ctx)
	if err != nil {
		return baseline, err
	}
	online := make(map[string]bool, len(streams))
	for _, stream := range streams {
		online[stream.StreamID] = stream.Active || stream.Publisher != nil
	}
	cameras := a.camMgr.ListCameraConfigs()
	status := a.camMgr.Status()
	byStream := make(map[string]string, len(cameras))
	for _, cam := range cameras {
		if !cam.Enabled || status[cam.ID] != model.StatusRecording {
			continue
		}
		if a.groupWriter != nil && a.groupWriter.Covers(cam) {
			if _, writing := a.groupWriter.State(cam.ID); !writing {
				continue
			}
		}
		byStream[config.IngestStreamID(cam)] = cam.ID
	}
	running := a.recTasks.Status()
	var active []string
	for id, want := range desired {
		if want && (byStream[id] != "" || (online[id] && running[id] == model.StatusRecording) ||
			(online[id] && a.camMgr.StreamRecordingActive(id))) {
			active = append(active, id)
		}
	}
	if len(active) > maxOTABaselineStreams {
		return baseline, errors.New("active recordings exceed the updater observation capacity")
	}
	sort.Strings(active)
	segment := a.ota.segmentDuration
	after := baseline.CapturedAt.Add(-max(90*time.Second, 3*segment))
	for _, id := range active {
		if err := ctx.Err(); err != nil {
			return baseline, err
		}
		recording, err := a.findOTARecording(ctx, id, byStream[id], after, time.Time{})
		if err != nil {
			return baseline, err
		}
		entry := otaprobe.Recording{
			StreamID: id, EndedAt: baseline.CapturedAt, SegmentSeconds: int(segment / time.Second),
		}
		if recording != nil {
			entry.RecordingID, entry.EndedAt = recording.ID, recording.EndedAt
		}
		baseline.Streams = append(baseline.Streams, entry)
	}
	return baseline, nil
}

func (a *App) verifyOTARecordings(w http.ResponseWriter, r *http.Request) {
	var req otaprobe.VerifyRequest
	if !otaDecode(w, r, &req, 64<<10) || req.After.IsZero() || len(req.Streams) > maxOTAVerifyStreams {
		http.Error(w, "invalid recording verification request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	desired, err := a.db.DesiredRecordingStreams(ctx)
	if err != nil {
		http.Error(w, "could not read recording plans", http.StatusServiceUnavailable)
		return
	}
	result := otaprobe.VerifyResult{Recordings: []otaprobe.Recording{}, Pending: []string{}, Skipped: []string{}}
	cameraByStream := make(map[string]string)
	for _, cam := range a.camMgr.ListCameraConfigs() {
		cameraByStream[config.IngestStreamID(cam)] = cam.ID
	}
	for _, source := range req.Streams {
		if source.StreamID == "" || len(source.StreamID) > 1024 || source.EndedAt.IsZero() {
			http.Error(w, "invalid recording baseline", http.StatusBadRequest)
			return
		}
		if !desired[source.StreamID] {
			result.Skipped = append(result.Skipped, source.StreamID)
			continue
		}
		after := req.After
		if source.EndedAt.After(after) {
			after = source.EndedAt
		}
		if a.ota.startedAt.After(after) {
			after = a.ota.startedAt
		}
		recording, err := a.findOTARecording(ctx, source.StreamID, cameraByStream[source.StreamID], after, after)
		if err != nil {
			http.Error(w, "could not verify new recordings", http.StatusServiceUnavailable)
			return
		}
		if recording == nil || recording.ID == source.RecordingID {
			result.Pending = append(result.Pending, source.StreamID)
			continue
		}
		result.Recordings = append(result.Recordings, otaprobe.Recording{
			StreamID: source.StreamID, RecordingID: recording.ID,
			StartedAt: recording.StartedAt, EndedAt: recording.EndedAt,
			SegmentSeconds: int(a.ota.segmentDuration / time.Second),
		})
	}
	otaJSON(w, result)
}

func (a *App) findOTARecording(ctx context.Context, stream, camera string, endedAfter, startedAfter time.Time) (*model.Recording, error) {
	newRecording := !startedAfter.IsZero()
	filter := model.RecordingFilter{StreamID: stream, StartTime: startedAfter, Limit: 8, SortBy: "ended_at"}
	if newRecording {
		filter.SortOrder = "asc"
	}
	recording, err := a.findOTARecordingPage(ctx, filter, endedAfter, false)
	if err != nil || camera == "" || camera == stream {
		return recording, err
	}
	// Legacy camera recorders did not always populate stream_id.
	filter.CameraID, filter.StreamID = camera, ""
	legacy, err := a.findOTARecordingPage(ctx, filter, endedAfter, true)
	if err != nil {
		return nil, err
	}
	if legacy != nil && (recording == nil || (newRecording && legacy.EndedAt.Before(recording.EndedAt)) ||
		(!newRecording && legacy.EndedAt.After(recording.EndedAt))) {
		return legacy, nil
	}
	return recording, nil
}

func (a *App) findOTARecordingPage(ctx context.Context, filter model.RecordingFilter, endedAfter time.Time, legacy bool) (*model.Recording, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		recordings, err := a.db.ListRecordings(ctx, filter)
		if err != nil {
			return nil, err
		}
		for _, recording := range recordings {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !recording.EndedAt.After(endedAfter) {
				if filter.SortOrder != "asc" {
					return nil, nil
				}
				continue
			}
			if legacy && recording.StreamID != "" && recording.StreamID != filter.CameraID {
				continue
			}
			if recording.FileSize > 0 && a.ota.playable(ctx, recording) {
				return &recording, nil
			}
		}
		if len(recordings) < filter.Limit {
			return nil, ctx.Err()
		}
		filter.Offset += filter.Limit
	}
}

func (o *otaRuntime) playable(ctx context.Context, recording model.Recording) bool {
	file, err := filepath.Abs(recording.FilePath)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(file)
	rel, relErr := filepath.Rel(o.dataDir, resolved)
	if err != nil || relErr != nil || resolved != file || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	info, err := os.Stat(file)
	if err != nil {
		return false
	}
	if recording.Format == model.FormatMJPEG {
		return info.IsDir() && playableJPEGDirectory(file)
	}
	if !info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(file), ".mp4") {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-xerror",
		"-protocol_whitelist", "file,pipe", "-threads", "1", "-f", "mov", "-i", file}
	audioOnly := recording.Format == model.FormatAAC || recording.Format == model.FormatG711 ||
		recording.Format == model.FormatOpus
	if !audioOnly {
		// framecrc reports decoded packets separately for each selected
		// stream on older FFmpeg releases as well. Allow a delayed audio
		// track to produce samples within the bounded decode window.
		args = append(args, "-map", "0:v:0", "-map", "0:a:0?", "-t", "6",
			"-c:v", "wrapped_avframe", "-c:a", "pcm_s16le", "-f", "framecrc", "pipe:1")
		output, err := exec.CommandContext(ctx, o.ffmpeg, args...).Output()
		return err == nil && hasDecodedAV(output)
	}

	args = append(args, "-progress", "pipe:1", "-map", "0:a:0", "-t", "0.25", "-f", "null", "-")
	output, err := exec.CommandContext(ctx, o.ffmpeg, args...).Output()
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(output), "\n") {
		if raw, ok := strings.CutPrefix(line, "out_time_us="); ok {
			if value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && value > 0 {
				return true
			}
		}
	}
	return false
}

func hasDecodedAV(output []byte) bool {
	var videoMapped, audioMapped, videoDecoded, audioDecoded bool
	for line := range strings.SplitSeq(string(output), "\n") {
		switch line {
		case "#media_type 0: video":
			videoMapped = true
		case "#media_type 1: audio":
			audioMapped = true
		}
		if !strings.HasPrefix(line, "0,") && !strings.HasPrefix(line, "1,") {
			continue
		}
		fields := strings.SplitN(line, ",", 6)
		if len(fields) != 6 {
			continue
		}
		// Packet rows contain the output stream index, timestamps,
		// duration, payload size and CRC.
		size, err := strconv.Atoi(strings.TrimSpace(fields[4]))
		if err != nil || size <= 0 {
			continue
		}
		if fields[0] == "0" {
			videoDecoded = true
		} else {
			audioDecoded = true
		}
	}
	return videoMapped && videoDecoded && (!audioMapped || audioDecoded)
}

func playableJPEGDirectory(path string) bool {
	dir, err := os.Open(path)
	if err != nil {
		return false
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(16)
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if (ext == ".jpg" || ext == ".jpeg") && entry.Type().IsRegular() &&
			playableJPEG(filepath.Join(path, entry.Name())) {
			return true
		}
	}
	return false
}

func playableJPEG(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	const limit = 12 << 20
	cfg, err := jpeg.DecodeConfig(io.LimitReader(f, limit))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 64_000_000 {
		return false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false
	}
	_, err = jpeg.Decode(io.LimitReader(f, limit))
	return err == nil
}
