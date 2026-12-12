package recorder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/stretchr/testify/require"
)

var soakComplete = errors.New("recorded target interval")

func TestLiveExternalV4(t *testing.T) {
	if os.Getenv("V4_URLS") == "" {
		t.Skip("use scripts/unix/soak-recording-v4.py")
	}
	drift := recordingBudget(t, "AV_DRIFT", 80).Seconds()
	edge := recordingBudget(t, "AV_EDGE", 120).Seconds()
	seam := recordingBudget(t, "INDEX_SEAM", 1)
	var urls map[string]string
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("V4_URLS")), &urls))
	seconds, err := strconv.Atoi(os.Getenv("V4_SECONDS"))
	require.NoError(t, err)
	for proto, url := range urls {
		t.Run(proto, func(t *testing.T) {
			t.Parallel()
			store, err := storage.NewManager(t.TempDir())
			require.NoError(t, err)
			db, err := storage.New(filepath.Join(t.TempDir(), "soak.db"))
			require.NoError(t, err)
			defer db.Close()
			setup := context.Background()
			require.NoError(t, db.Init(setup))
			require.NoError(t, db.UpsertCamera(setup, "fixture", "fixture", "rtsp", "h264", "", "", "", true, "", "", ""))
			require.NoError(t, db.SetCameraStream(setup, "fixture", proto))
			obs := store.BeginWriter("fixture", proto, proto)
			defer obs.Release()
			var lastEnd time.Time
			s := &recSession{obs: obs, db: db, streamID: proto, cameraID: "fixture", store: store, segDur: min(60, time.Duration(seconds/2)) * time.Second, audio: true, requireAudio: true}
			g := pullGate{s: s, codec: "h264", started: time.Now()}
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+12)*time.Second)
			defer cancel()
			var started time.Time
			var audio, video float64
			var frames, count int
			var previous uint32
			verify := func(path string) error {
				out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-threads", "1", "-i", path, "-map", "0:v", "-map", "0:a", "-f", "null", "-").CombinedOutput()
				if err != nil {
					return fmt.Errorf("%w %s", err, out)
				}
				out, err = exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "stream=duration,start_time,nb_frames", "-of", "json", path).Output()
				if err != nil {
					return err
				}
				var data struct {
					Streams []struct {
						Duration string
						Start    string `json:"start_time"`
						Frames   string `json:"nb_frames"`
					}
				}
				require.NoError(t, json.Unmarshal(out, &data))
				require.Len(t, data.Streams, 2)
				val := func(v string) float64 { n, e := strconv.ParseFloat(v, 64); require.NoError(t, e); return n }
				v, a := data.Streams[0], data.Streams[1]
				video += val(v.Duration)
				audio += val(a.Duration)
				count += int(val(v.Frames))
				rows, e := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "fixture", StreamID: proto})
				require.NoError(t, e)
				require.Len(t, rows, 1)
				rec := rows[0]
				require.Equal(t, path, rec.FilePath)
				require.NotNil(t, rec.Source)
				require.NotEmpty(t, rec.Source.BindingRevision)
				require.NotEmpty(t, rec.Source.TrackHash)
				require.Equal(t, model.TrackClock{TimebaseHz: 1000, Source: "mapped_dts", Valid: true}, rec.Source.VideoClock)
				require.Equal(t, model.TrackClock{TimebaseHz: 1000, Source: "sample_table", Valid: true}, rec.Source.AudioClock)
				require.Equal(t, int(val(v.Frames)), rec.FrameCount)
				require.InDelta(t, val(v.Duration), rec.Duration, 0.001)
				require.InDelta(t, rec.Duration, rec.EndedAt.Sub(rec.StartedAt).Seconds(), 0.001)
				if !lastEnd.IsZero() {
					require.LessOrEqual(t, rec.StartedAt.Sub(lastEnd).Abs(), seam)
				}
				lastEnd = rec.EndedAt
				require.NoError(t, db.DeleteRecording(ctx, rec.ID))
				require.InDelta(t, val(v.Start), val(a.Start), edge)
				require.InDelta(t, val(v.Start)+val(v.Duration), val(a.Start)+val(a.Duration), edge)
				require.InDelta(t, video, audio, drift)
				t.Logf("%s frames=%d video=%.6f audio=%.6f drift_ms=%.3f", proto, count, video, audio, (audio-video)*1000)
				return os.Remove(path)
			}
			err = consumeInput(ctx, proto, url, func(m base.RtmpMsg, received time.Time) error {
				prev := s.finalPath
				if err := g.acceptAt(m, received); err != nil {
					return err
				}
				if prev != "" && prev != s.finalPath {
					if err := verify(prev); err != nil {
						return err
					}
				}
				if s.frames > 0 && !g.wrote {
					g.wrote = true
					started = time.Now()
				}
				if (g.wrote || len(g.pending) > 0) && m.Header.MsgTypeId == 9 {
					if _, ok := decodeUnit(s.codec, m); ok {
						if frames > 0 && m.Dts()-previous != 40 {
							return fmt.Errorf("video gap %d -> %d", previous, m.Dts())
						}
						previous = m.Dts()
						frames++
					}
				}
				if g.wrote && time.Since(started) >= time.Duration(seconds)*time.Second && s.frames >= 15 {
					return soakComplete
				}
				return nil
			})
			require.ErrorIs(t, err, soakComplete)
			path := s.finalPath
			s.closeSegment()
			require.NoError(t, s.writeErr)
			require.NoError(t, verify(path))
			require.Equal(t, frames, count)
			require.InDelta(t, video, audio, drift)
		})
	}
}

// TestExternalRelayControl runs only against an isolated loopback engine.
func TestExternalRelayControl(t *testing.T) {
	addr := os.Getenv("V5_CONTROL")
	if addr == "" {
		t.Skip("run soak-recording-v4.py --control")
	}
	fixture := os.Getenv("V5_FIXTURE")
	require.Regexp(t, "^127[.]0[.]0[.]1:[0-9]+$", addr)
	require.Regexp(t, "^rtmp://127[.]0[.]0[.]1:[0-9]+/live/fixture$", fixture)
	e, err := media.NewLalmaxHTTP(media.LalmaxHTTPConfig{BaseURL: "http://" + addr})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	const stream = "relay-control"
	start := func() string {
		session, err := e.StartPull(ctx, media.StartPullRequest{StreamID: stream, SourceURL: fixture, AppName: "live"})
		require.NoError(t, err)
		require.NotEmpty(t, session.SessionID)
		return session.SessionID
	}
	check := func(expected string) {
		require.Eventually(t, func() bool {
			info, err := e.GetStream(ctx, stream)
			if err != nil {
				return false
			}
			if expected == "" {
				return info == nil || !info.Active
			}
			return info != nil && info.Publisher != nil && info.Publisher.SessionID == expected && info.Publisher.ReadBytesSum > 0
		}, 3*time.Second, 50*time.Millisecond)
	}
	first := start()
	check(first)
	require.NoError(t, e.StopPullSession(ctx, stream, first))
	check("")
	second := start()
	require.NotEqual(t, first, second)
	check(second)
	require.NoError(t, e.StopPullSession(ctx, stream, first))
	check(second)
	require.NoError(t, e.StopPullSession(ctx, stream, second))
	check("")
	t.Logf("retired=%s replacement=%s stale cleanup ignored, matching cleanup confirmed", first, second)
}
