package otaupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestReconcileTrialRecordingsPreservesPlanOnlyMedia(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	data := filepath.Join(dir, "media")
	stream := filepath.Join(data, "external-stream")
	require.NoError(t, os.MkdirAll(stream, 0700))
	existing := filepath.Join(stream, "existing.mp4")
	created := filepath.Join(stream, "created.mp4")
	alternate := filepath.Join(stream, "alternate.mp4")
	outside := filepath.Join(dir, "outside.mp4")
	for _, path := range []string{existing, created, alternate, outside} {
		require.NoError(t, os.WriteFile(path, []byte("complete content"), 0600))
	}
	since := time.Date(2026, time.January, 2, 3, 4, 5, 123456789, time.UTC)
	writeIndex := func(name string, rows ...model.Recording) string {
		t.Helper()
		path := filepath.Join(dir, name)
		db, err := storage.New(path)
		require.NoError(t, err)
		require.NoError(t, db.Init(ctx))
		for i := range rows {
			require.NoError(t, db.InsertRecording(ctx, &rows[i]))
		}
		require.NoError(t, db.Close())
		return path
	}
	record := func(id, path string, start time.Time) model.Recording {
		return model.Recording{ID: id, CameraID: "external-stream", StreamID: "external-stream",
			FilePath: path, Format: model.FormatH264, StartedAt: start, EndedAt: start.Add(time.Second), FileSize: 16}
	}
	old := record("old", existing, since.Add(-time.Hour))
	valid := record("valid", created, since.Add(time.Second))
	valid.ReconnectedAt = since
	const voiceStream = "voip_alice_audio"
	voiceDir := filepath.Join(data, voiceStream)
	require.NoError(t, os.MkdirAll(voiceDir, 0700))
	voice := record("trial-voice", filepath.Join(voiceDir, "call.mp4"), since)
	voice.CameraID, voice.StreamID, voice.Format = voiceStream, voiceStream, model.FormatOpus
	mp4 := muxer.NewMP4Muxer(voice.FilePath)
	track, err := mp4.AddAudioTrack(string(model.AudioOpus), nil)
	require.NoError(t, err)
	for i := range 20 {
		require.NoError(t, mp4.WriteAudioSample(track, []byte{0xf8, 0xff, 0xfe}, time.Duration(i)*20*time.Millisecond, 20*time.Millisecond))
	}
	require.NoError(t, mp4.Close())
	voiceInfo, err := os.Stat(voice.FilePath)
	require.NoError(t, err)
	snapshot := writeIndex("old.sqlite", old)
	trial := writeIndex("trial.sqlite",
		valid,
		voice,
		record("old", alternate, since),
		record("alternate", alternate, since.Add(2*time.Second)),
		record("alternate-duplicate", alternate, since.Add(3*time.Second)),
		record("duplicate", existing, since.Add(time.Second)),
		record("outside", outside, since.Add(time.Second)),
		record("missing", filepath.Join(stream, "missing.mp4"), since.Add(time.Second)))
	count, err := reconcileTrialRecordings(ctx, trial, snapshot, data, since)
	require.NoError(t, err)
	require.Equal(t, 3, count)
	count, err = reconcileTrialRecordings(ctx, trial, snapshot, data, since)
	require.NoError(t, err)
	require.Zero(t, count)
	recovered, err := storage.New(snapshot)
	require.NoError(t, err)
	defer recovered.Close()
	rows, err := recovered.ListRecordings(ctx, model.RecordingFilter{StreamID: "external-stream"})
	require.NoError(t, err)
	require.Len(t, rows, 3)
	require.Equal(t, alternate, rows[0].FilePath)
	require.Equal(t, "valid", rows[1].ID)
	require.Equal(t, "old", rows[2].ID)
	require.Equal(t, existing, rows[2].FilePath)
	voiceRows, err := recovered.ListRecordings(ctx, model.RecordingFilter{StreamID: voiceStream})
	require.NoError(t, err)
	require.Len(t, voiceRows, 1)
	require.Equal(t, voice.ID, voiceRows[0].ID)
	require.Equal(t, voice.FilePath, voiceRows[0].FilePath)
	require.Equal(t, model.FormatOpus, voiceRows[0].Format)
	require.Equal(t, voiceInfo.Size(), voiceRows[0].FileSize)
	var startedAt, endedAt, reconnectedAt, createdAt string
	require.NoError(t, recovered.DB().QueryRowContext(ctx, `SELECT CAST(started_at AS TEXT),
		CAST(ended_at AS TEXT), CAST(reconnected_at AS TEXT), datetime(created_at) FROM recordings WHERE id='valid'`).
		Scan(&startedAt, &endedAt, &reconnectedAt, &createdAt))
	require.Equal(t, "2026-01-02 03:04:06.123456789", startedAt)
	require.Equal(t, "2026-01-02 03:04:07.123456789", endedAt)
	require.Equal(t, "2026-01-02 03:04:05.123456789", reconnectedAt)
	require.NotEmpty(t, createdAt)
}
