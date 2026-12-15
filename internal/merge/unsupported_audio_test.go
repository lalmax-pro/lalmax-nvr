package merge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/stretchr/testify/require"
)

func TestUnsupportedAudioPreservesOriginalRecordings(t *testing.T) {
	for _, rolling := range []bool{false, true} {
		t.Run(fmt.Sprintf("rolling=%v", rolling), func(t *testing.T) {
			env := newMergeTestEnv(t)
			t.Cleanup(func() { env.close(t) })
			ctx := context.Background()
			at := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Hour).Add(10 * time.Minute)
			const camera = "g711"
			cfg := config.MergeConfig{Enabled: true, MinSegmentAge: "1m", MinSegmentsToMerge: 2, BatchLimit: 10}
			mgr := newTestMergeManager(env.db, env.store, cfg, []config.CameraConfig{{ID: camera, Enabled: true}})
			// A compatible-looking silent bucket must not consume G.711.
			env.insertMergeableRecording(t, "silent-1", camera, at, at.Add(time.Second))
			env.insertMergeableRecording(t, "silent-2", camera, at.Add(time.Second), at.Add(2*time.Second))
			require.NoError(t, mgr.MergeHour(ctx, camera, at))
			filter := model.RecordingFilter{CameraID: camera}
			buckets, err := env.db.ListRecordings(ctx, filter)
			require.NoError(t, err)
			require.Len(t, buckets, 1)
			bucket := buckets[0]
			originalBucket, err := os.ReadFile(bucket.FilePath)
			require.NoError(t, err)

			originals := make(map[string][]byte)
			for law := range 2 {
				id := fmt.Sprintf("g711-%d", law)
				proto := createTestH264Segment(t, t.TempDir())
				video, err := ParseSegment(proto)
				require.NoError(t, err)
				path := filepath.Join(env.dir, id+".mp4")
				m := muxer.NewMP4Muxer(path)
				vID, err := m.AddH264Track(video.SPS, video.PPS)
				require.NoError(t, err)
				aID, err := m.AddAudioTrack("g711", []byte{byte(law), 0, 0, 0x1f, 0x40})
				require.NoError(t, err)
				require.NoError(t, m.WriteSample(vID, []byte{0x65, 0x88, 0x80, 0x40}, 0, time.Second))
				require.NoError(t, m.WriteAudioSample(aID, make([]byte, 160), 0, 20*time.Millisecond))
				require.NoError(t, m.Close())

				for _, parse := range []func(string) (*SegmentInfo, error){ParseSegment, ParseSegmentTables} {
					info, err := parse(path)
					require.NoError(t, err)
					require.True(t, info.UnsupportedAudio)
					notWritten := filepath.Join(env.dir, "reject.mp4")
					require.ErrorContains(t, MergeMP4Segments([]*SegmentInfo{info}, notWritten), "unsupported audio")
					require.NoFileExists(t, notWritten)
					base, err := ParseSegmentTables(bucket.FilePath)
					require.NoError(t, err)
					require.ErrorContains(t, AppendMP4Samples(base, []*SegmentInfo{info}), "unsupported audio")
				}
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				originals[id] = data
				start := at.Add(time.Duration(3+law) * time.Second)
				require.NoError(t, env.db.InsertRecording(ctx, &model.Recording{
					ID: id, CameraID: camera, FilePath: path, Format: model.FormatH264,
					StartedAt: start, EndedAt: start.Add(time.Second), FileSize: int64(len(data)), FrameCount: 1,
				}))
			}

			if rolling {
				require.NoError(t, mgr.MergeHour(ctx, camera, at))
			} else {
				_, merged, _, err := mgr.processCamera(ctx, camera, time.Minute, cfg)
				require.NoError(t, err)
				require.Zero(t, merged)
			}
			rows, err := env.db.ListRecordings(ctx, filter)
			require.NoError(t, err)
			require.Len(t, rows, 3)
			for _, row := range rows {
				data, err := os.ReadFile(row.FilePath)
				require.NoError(t, err)
				if row.ID == bucket.ID {
					require.Equal(t, originalBucket, data)
					continue
				}
				require.Equal(t, originals[row.ID], data)
				require.Equal(t, model.MergeStatusFailed, row.MergeStatus)
				require.False(t, row.Merged)
			}
		})
	}
}
