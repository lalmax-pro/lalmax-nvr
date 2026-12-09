package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// commitSegment is the sole publish/index/notify boundary for live writers.
// The filesystem store journals exact metadata before it publishes the media.
// Other SegmentStore implementations still obey the same ordering.
func commitSegment(ctx context.Context, store segmentStore, db storage.RecordingIndexer, bus *event.EventBus, temp string, rec *model.Recording) error {
	if rec.FilePath == "" || temp == "" {
		return errors.New("segment has no final or temporary path")
	}
	if db == nil {
		return store.CloseSegment(temp, rec.FilePath)
	}
	if journal, ok := store.(interface {
		CommitRecording(context.Context, string, *model.Recording, storage.RecordingIndexer) error
	}); ok {
		if err := journal.CommitRecording(ctx, temp, rec, db); err != nil {
			return err
		}
	} else {
		if err := store.CloseSegment(temp, rec.FilePath); err != nil {
			return fmt.Errorf("publish segment: %w", err)
		}
		var size int64
		if err := filepath.Walk(rec.FilePath, func(_ string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !info.IsDir() {
				size += info.Size()
			}
			return nil
		}); err != nil {
			return fmt.Errorf("measure finalized segment: %w", err)
		}
		rec.FileSize = size
		if err := db.InsertRecordingWithRetry(ctx, rec, 3, 500*time.Millisecond); err != nil {
			return fmt.Errorf("index finalized segment: %w", err)
		}
	}
	if bus != nil {
		bus.Publish(ctx, event.TopicSegmentCompleted, event.SegmentCompleted{
			CameraID: rec.CameraID, FilePath: rec.FilePath, Format: string(rec.Format), StartedAt: rec.StartedAt.Format(time.RFC3339Nano),
			EndedAt: rec.EndedAt.Format(time.RFC3339Nano), FileSize: rec.FileSize, RecordingID: rec.ID,
		})
	}
	return nil
}

func segmentMetadata(cameraID, streamID, path string, format model.Format, start time.Time, frames int) *model.Recording {
	end := time.Now()
	return &model.Recording{ID: fmt.Sprint(end.UnixNano()), CameraID: cameraID, StreamID: streamID, FilePath: path, Format: format, StartedAt: start, EndedAt: end, Duration: end.Sub(start).Seconds(), FrameCount: frames}
}
