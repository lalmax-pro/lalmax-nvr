package recorder

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image/jpeg"
	"os"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

type jpegFrame struct {
	data     []byte
	captured time.Time
	losses   int64
}

// One connection, one generation. Only the consumer mutates segment state.
type jpegSegments struct {
	curTempPath, curFinalPath     string
	frameCount                    int
	segStart, last, intervalStart time.Time
	obs                           *storage.WriterObservation
	source                        *model.RecordingSource
	losses                        int64
	gap                           string
}

func (s *jpegSegments) begin(store SegmentStore, camera, stream, route string) {
	*s = jpegSegments{obs: beginWriter(store, camera, stream, route)}
}

func (s *jpegSegments) finish(closeSegment func()) {
	defer s.obs.Release()
	closeSegment()
	s.obs.Mark("stopped", "")
}

func (s *jpegSegments) write(f jpegFrame, store SegmentStore, db RecordingDB, camera, stream string, duration time.Duration, closeSegment func()) (int, error) {
	if f.losses != s.losses {
		closeSegment()
		s.losses = f.losses
		s.gap = "queue_overflow"
		s.obs.Mark("gap", s.gap)
	}
	var track string
	if s.obs != nil {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(f.data))
		if err != nil {
			closeSegment()
			s.gap = "invalid_jpeg"
			s.obs.Mark("gap", s.gap)
			return 0, err
		}
		track = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("jpeg:%dx%d:%T", cfg.Width, cfg.Height, cfg.ColorModel))))
		if s.curTempPath != "" && s.source != nil && s.source.TrackHash != track {
			closeSegment()
		}
	}
	if s.curTempPath == "" {
		source, err := sourceAtOpen(s.obs, db, camera, stream)
		if err != nil {
			s.obs.Mark("gap", "binding_changed")
			return 0, err
		}
		if source != nil {
			source.Clock = "capture"
			source.TrackHash = track
			source.VideoClock = model.TrackClock{TimebaseHz: 1000000000, Source: "capture", Valid: true}
		}
		if !s.obs.Admit() {
			return 0, nil
		}
		s.obs.Mark("media_ready", "")
		temp, final, err := store.CreateSegment(camera, string(model.FormatMJPEG))
		if err != nil {
			s.gap = "create_failed"
			s.obs.Mark("gap", s.gap)
			return 0, err
		}
		s.curTempPath, s.curFinalPath = temp, final
		s.source = source
		s.segStart = f.captured
		s.last = time.Time{}
		s.frameCount = 0
	} else if !s.obs.Owns() {
		closeSegment()
		return 0, nil
	}
	_, err := store.WriteFrame(s.curTempPath, f.data)
	if err != nil {
		if _, ok := store.(*storage.Manager); ok && s.frameCount == 0 {
			// Never publish an empty directory after a failed first write.
			_ = os.Remove(s.curTempPath)
			s.curTempPath, s.curFinalPath = "", ""
		} else {
			closeSegment()
		}
		s.gap = "write_failed"
		s.obs.Mark("gap", s.gap)
		return 0, err
	}
	s.intervalStart, s.last = s.last, f.captured
	s.frameCount++
	if s.frameCount == 1 {
		s.obs.Mark("writing", "")
	}
	if s.estimatedEnd().Sub(s.segStart) >= duration {
		closeSegment()
	}
	return len(f.data), nil
}

func (s *jpegSegments) metadata(camera, stream string) *model.Recording {
	rec := segmentMetadata(camera, streamIDOrCameraID(stream, camera), s.curFinalPath, model.FormatMJPEG, s.segStart, s.frameCount)
	rec.Source = s.source
	rec.GapReason = s.gap
	s.gap = ""
	if !s.last.IsZero() {
		rec.EndedAt = s.estimatedEnd()
		rec.Duration = rec.EndedAt.Sub(rec.StartedAt).Seconds()
	}
	return rec
}

func (s *jpegSegments) estimatedEnd() time.Time {
	// No packet duration is available for a single still. Use one index tick.
	tail := time.Millisecond
	if !s.intervalStart.IsZero() {
		tail = max(tail, s.last.Sub(s.intervalStart))
	}
	return s.last.Add(tail)
}
