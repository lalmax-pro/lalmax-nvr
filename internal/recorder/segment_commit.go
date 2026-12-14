package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/event"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// commitSegment is the sole publish/index/notify boundary for live writers.
// The filesystem store journals exact metadata before it publishes the media.
// Other SegmentStore implementations still obey the same ordering.
func commitSegment(ctx context.Context, store segmentStore, db storage.RecordingIndexer, bus *event.EventBus, temp string, rec *model.Recording) error {
	if rec.FilePath == "" || temp == "" {
		return errors.New("segment has no final or temporary path")
	}
	if st, ok := store.(*storage.Manager); ok && st.VerifyRecordingStart && (rec.Format == model.FormatH264 || rec.Format == model.FormatH265) {
		if err := verifyStart(temp); err != nil {
			return err
		}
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

func beginWriter(store segmentStore, camera, stream, route string) *storage.WriterObservation {
	s, _ := store.(*storage.Manager)
	return s.BeginWriter(camera, streamIDOrCameraID(stream, camera), route)
}
func markCommitError(obs *storage.WriterObservation, path string) {
	if _, err := os.Stat(path); err == nil {
		obs.Mark("pending_index", "publication_unconfirmed")
	} else {
		obs.Mark("gap", "commit_failed")
	}
}

// Decode only a closed local video segment. A successful process without a
// decoded frame (e.g. metadata-only input) is not a successful probe.
func verifyStart(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-err_detect", "explode", "-threads", "1", "-protocol_whitelist", "file", "-f", "mov", "-i", path, "-map", "0:v:0", "-frames:v", "1", "-f", "framemd5", "-")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("first frame decode failed: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "0,") {
			return nil
		}
	}
	return errors.New("no decodable first frame")
}

func snapshotTracks(src *model.RecordingSource, m *muxer.MP4Muxer, raw bool) {
	src.TrackHash = m.TrackHash()
	video, audio := m.SampleTimescales()
	if video != 0 {
		src.VideoClock = model.TrackClock{TimebaseHz: video, Source: src.Clock, Valid: true}
	}
	if audio != 0 {
		src.AudioClock = model.TrackClock{TimebaseHz: audio, Source: "sample_table", Valid: true}
	}
	if raw {
		src.AudioClock = model.TrackClock{TimebaseHz: 8000, Source: "g726_packet_samples", Valid: true}
	}
}

func readDerived(ctx context.Context, db any, cam, stream string) (storage.DerivedRecordingSource, error) {
	reader, ok := db.(interface {
		GetDerivedRecordingSource(context.Context, string) (storage.DerivedRecordingSource, error)
	})
	if !ok {
		return storage.DerivedRecordingSource{}, storage.ErrCameraStreamBindingChanged
	}
	row, err := reader.GetDerivedRecordingSource(ctx, stream)
	if err != nil {
		return row, err
	}
	if row.PhysicalStreamID != stream || row.SourceStreamID != cam || row.JobID == "" || row.Generation == 0 {
		return row, storage.ErrCameraStreamBindingChanged
	}
	return row, nil
}

// Only explicit tasks may substitute immutable job provenance for a camera binding.
func sourceForTask(obs *storage.WriterObservation, db any, cam, stream string, pinned *storage.DerivedRecordingSource) (*model.RecordingSource, error) {
	if pinned == nil {
		return sourceAtOpen(obs, db, cam, stream)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	current, err := readDerived(ctx, db, cam, stream)
	if err != nil {
		return nil, err
	}
	if current != *pinned {
		return nil, storage.ErrCameraStreamBindingChanged
	}
	if reader, ok := db.(interface {
		GetStreamBinding(context.Context, string) (*storage.StreamBinding, error)
	}); ok {
		b, err := reader.GetStreamBinding(ctx, stream)
		if err != nil {
			return nil, err
		}
		if b != nil {
			return nil, storage.ErrCameraStreamBindingChanged
		}
	}
	source := obs.Snapshot()
	if source != nil {
		source.Purpose = "derived"
	}
	return source, nil
}

func sourceAtOpen(obs *storage.WriterObservation, db any, cam, stream string) (*model.RecordingSource, error) {
	source := obs.Snapshot()
	if source == nil {
		return nil, nil
	}
	reader, ok := db.(interface {
		GetStreamBinding(context.Context, string) (*storage.StreamBinding, error)
	})
	if !ok {
		return source, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	b, err := reader.GetStreamBinding(ctx, streamIDOrCameraID(stream, cam))
	if err != nil {
		return nil, err
	}
	if b != nil {
		if b.CameraID != cam {
			return nil, storage.ErrCameraStreamBindingChanged
		}
		source.BindingRevision = b.Revision
	} else if cam != streamIDOrCameraID(stream, cam) || source.Route == "rtsp" || source.Route == "rtsp-mjpeg" || source.Route == "http-jpeg" {
		// Direct device pulls cannot become anonymous plan streams when a
		// camera moves away from its default ID. Group subscriptions can.
		if lookup, ok := db.(interface {
			GetBindingByCameraID(context.Context, string) (*storage.StreamBinding, error)
		}); ok {
			current, e := lookup.GetBindingByCameraID(ctx, cam)
			if e != nil {
				return nil, e
			}
			if current == nil && cam == streamIDOrCameraID(stream, cam) {
				if !obs.CheckRevision("") {
					return nil, storage.ErrCameraStreamBindingChanged
				}
				return source, nil
			}
			if current == nil || current.StreamID != streamIDOrCameraID(stream, cam) {
				return nil, storage.ErrCameraStreamBindingChanged
			}
			source.BindingRevision = current.Revision
		}
	}
	if !obs.CheckRevision(source.BindingRevision) {
		return nil, storage.ErrCameraStreamBindingChanged
	}
	return source, nil
}
