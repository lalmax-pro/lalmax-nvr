// Package storage keeps a short-lived, write-ahead index intent for each closed
// live segment. The payload and index span two different stores; a DB outage
// must not turn a completed recording into an unidentifiable orphan.
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

const recordingJournalDir = ".recording-index"

// RecordingIndexer is the persistence operation required by live segment commits.
type RecordingIndexer interface {
	InsertRecordingWithRetry(context.Context, *model.Recording, int, time.Duration) error
}

type recordingIntent struct {
	Version   int             `json:"version"`
	Temp      string          `json:"temp"`      // camera-relative basename, never an arbitrary path
	Recording model.Recording `json:"recording"` // FilePath here is the final basename
}

func (p recordingIntent) name() string {
	return fmt.Sprintf("%x.json", sha256.Sum256([]byte(p.Recording.CameraID+"\x00"+p.Recording.FilePath)))
}

// Validate the generated file pair before interpreting an on-disk intent.
// Only direct children of the encoded camera directory can be published.
func (p recordingIntent) validate() error {
	r := p.Recording
	if p.Version != 1 || r.CameraID == "" || r.ID == "" || r.Format == "" || r.FilePath != filepath.Base(r.FilePath) || p.Temp != filepath.Base(p.Temp) || !filepath.IsLocal(r.FilePath) || !filepath.IsLocal(p.Temp) || !strings.HasSuffix(p.Temp, ".tmp") {
		return errors.New("invalid recording intent")
	}
	base, ok := strings.CutPrefix(r.FilePath, recordingDiskName(r.CameraID)+"_")
	if !ok {
		return errors.New("invalid recording owner in final name")
	}
	if r.Format == model.FormatMJPEG {
		if filepath.Ext(base) != "" {
			return errors.New("invalid JPEG directory name")
		}
	} else {
		if !strings.HasSuffix(base, ".mp4") {
			return errors.New("invalid recording extension")
		}
		base = strings.TrimSuffix(base, ".mp4")
	}
	parts := strings.SplitN(base, "_", 3)
	if len(parts) != 3 || parts[2] == "" {
		return errors.New("invalid segment name")
	}
	if _, err := time.Parse("20060102_150405", parts[0]+"_"+parts[1]); err != nil {
		return errors.New("invalid segment time")
	}
	if p.Temp != parts[2]+".tmp" && p.Temp != r.FilePath+".tmp" {
		return errors.New("temporary and final segment names do not match")
	}
	return nil
}

func safeDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a recording directory", dir)
	}
	return nil
}

func syncRecordingDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	} // Directory handles opened for read cannot be flushed on Windows.
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (m *Manager) intentDir() string { return filepath.Join(m.rootDir, recordingJournalDir) }

func (m *Manager) writeIntent(p recordingIntent) error {
	dir := m.intentDir()
	if err := os.Mkdir(dir, 0700); err == nil {
		if err := syncRecordingDir(m.rootDir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := safeDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, p.name())
	if _, err := os.Lstat(path); err == nil {
		return errors.New("index intent already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(dir, "write-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(p)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncRecordingDir(dir)
}

func segmentBytes(path string, jpeg bool) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if !jpeg {
		if !info.Mode().IsRegular() {
			return 0, errors.New("expected a regular media file")
		}
		return info.Size(), nil
	}
	if !info.IsDir() {
		return 0, errors.New("expected a JPEG frame directory")
	}
	var size int64
	err = filepath.WalkDir(path, func(_ string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return nil
		}
		i, err := e.Info()
		if err != nil {
			return err
		}
		if !i.Mode().IsRegular() {
			return errors.New("unexpected entry in JPEG directory")
		}
		size += i.Size()
		return nil
	})
	return size, err
}

// CommitRecording publishes a closed payload, then indexes it. A nil DB is
// explicitly file-only. Otherwise the exact metadata is saved before rename;
// error leaves the intent for replay, and callers must not announce success.
func (m *Manager) CommitRecording(ctx context.Context, tempPath string, rec *model.Recording, db RecordingIndexer) error {
	m.legacyScan.RLock()
	defer m.legacyScan.RUnlock()
	if rec == nil {
		return errors.New("nil recording")
	}
	p := recordingIntent{Version: 1, Temp: filepath.Base(tempPath), Recording: *rec}
	p.Recording.FilePath = filepath.Base(rec.FilePath)
	if err := p.validate(); err != nil {
		return err
	}
	dir := m.CameraDirPath(rec.CameraID)
	if filepath.Clean(filepath.Dir(rec.FilePath)) != filepath.Clean(dir) || filepath.Clean(filepath.Dir(tempPath)) != filepath.Clean(dir) {
		return errors.New("recording is outside its camera directory")
	}
	if err := safeDir(dir); err != nil {
		return err
	}
	key := p.name()
	if _, busy := m.indexing.LoadOrStore(key, true); busy {
		return errors.New("recording commit in progress")
	}
	defer m.indexing.Delete(key)
	if _, err := os.Lstat(rec.FilePath); err == nil {
		return errors.New("final recording already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	size, err := segmentBytes(tempPath, rec.Format == model.FormatMJPEG)
	if err != nil {
		return err
	}
	rec.FileSize = size
	p.Recording.FileSize = size
	if db != nil {
		if err := m.writeIntent(p); err != nil {
			return fmt.Errorf("write recording intent: %w", err)
		}
	}
	if err := m.CloseSegment(tempPath, rec.FilePath); err != nil {
		return err
	}
	if err := syncRecordingDir(dir); err != nil {
		return err
	}
	if db == nil {
		return nil
	}
	if err := db.InsertRecordingWithRetry(ctx, rec, 3, 500*time.Millisecond); err != nil {
		return fmt.Errorf("index finalized recording: %w", err)
	}
	// A failed unlink is harmless: replay verifies the existing row by ID/path.
	if err := os.Remove(filepath.Join(m.intentDir(), key)); err != nil {
		logger.Warn("remove committed recording intent", "error", err)
	}
	return nil
}

// RecoverPendingRecordings scans only the intent directory, not the video tree.
// Live commits and concurrent scans skip one another per recording; an outage
// on one stream does not serialize all live recorders behind a recovery lock.
func (m *Manager) RecoverPendingRecordings(ctx context.Context, db *DB) (int, error) {
	m.legacyScan.RLock()
	defer m.legacyScan.RUnlock()
	return m.recoverPending(ctx, db)
}
func (m *Manager) recoverPending(ctx context.Context, db *DB) (int, error) {
	dir := m.intentDir()
	if err := safeDir(dir); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	d, err := os.Open(dir)
	if err != nil {
		return 0, err
	}
	defer d.Close()
	var count int
	var firstErr error
	for {
		entries, readErr := d.ReadDir(64)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return count, errors.Join(firstErr, err)
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".json") {
				continue
			}
			if _, busy := m.indexing.LoadOrStore(name, true); busy {
				continue
			}
			added, err := m.replayOne(ctx, db, entry)
			m.indexing.Delete(name)
			if added {
				count++
			}
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("replay %s: %w", name, err)
			}
		}
		if readErr == io.EOF {
			return count, firstErr
		}
		if readErr != nil {
			return count, errors.Join(firstErr, readErr)
		}
	}
}

func (m *Manager) replayOne(ctx context.Context, db *DB, entry os.DirEntry) (bool, error) {
	path := filepath.Join(m.intentDir(), entry.Name())
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return false, errors.New("invalid recording index file")
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var p recordingIntent
	if err = json.Unmarshal(blob, &p); err != nil {
		return false, err
	}
	if err = p.validate(); err != nil {
		return false, err
	}
	if p.name() != entry.Name() {
		return false, errors.New("index intent name mismatch")
	}
	r := &p.Recording
	dir := m.CameraDirPath(r.CameraID)
	if err = safeDir(dir); errors.Is(err, os.ErrNotExist) {
		return false, os.Remove(path)
	} else if err != nil {
		return false, err
	}
	r.FilePath = filepath.Join(dir, r.FilePath)
	temp := filepath.Join(dir, p.Temp)
	_, err = os.Lstat(r.FilePath)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(temp); errors.Is(err, os.ErrNotExist) {
			return false, os.Remove(path)
		} else if err != nil {
			return false, err
		}
		size, err := segmentBytes(temp, r.Format == model.FormatMJPEG)
		if err != nil {
			return false, err
		}
		if size != r.FileSize {
			return false, errors.New("staged segment size changed")
		}
		if err = m.CloseSegment(temp, r.FilePath); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	} else {
		size, err := segmentBytes(r.FilePath, r.Format == model.FormatMJPEG)
		if err != nil {
			return false, err
		}
		if size != r.FileSize {
			return false, errors.New("final segment does not match index intent")
		}
	}
	if err := syncRecordingDir(dir); err != nil {
		return false, err
	}
	if db == nil {
		return false, errors.New("missing recording database")
	}
	got, err := db.GetRecording(ctx, r.ID)
	if err != nil {
		return false, err
	}
	added := got == nil
	if got != nil {
		if filepath.Clean(got.FilePath) != filepath.Clean(r.FilePath) || got.CameraID != r.CameraID {
			return false, errors.New("recording id already indexes a different file")
		}
	} else {
		existing, err := db.GetRecordingsByPathSet(ctx, []string{r.FilePath})
		if err != nil {
			return false, err
		}
		if existing[r.FilePath] {
			return false, errors.New("recording file already indexed by another id")
		}
		if err = db.InsertRecording(ctx, r); err != nil {
			return false, err
		}
	}
	// A successful retry can retire the original JPEG staging directory just
	// like the synchronous encoder. Do not touch ordinary MJPEG directories.
	if r.Format == "timelapse" && strings.HasSuffix(r.FilePath, "_timelapse.mp4") && p.Temp == filepath.Base(r.FilePath)+".tmp" {
		dir := strings.TrimSuffix(r.FilePath, "_timelapse.mp4") + ".timelapse-frames"
		if err := retireTimelapseFrames(dir); err != nil {
			return added, err
		}
	}
	return added, os.Remove(path)
}

func retireTimelapseFrames(dir string) error {
	if err := safeDir(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.EqualFold(filepath.Ext(e.Name()), ".jpg") {
			return errors.New("unexpected entry in timelapse source staging; left for inspection")
		}
	}
	for _, e := range entries {
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}
