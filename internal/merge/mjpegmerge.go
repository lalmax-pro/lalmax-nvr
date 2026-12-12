package merge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// MergeMJPEGSegments merges multiple MJPEG segment directories into a single
// staged directory. The caller retires originals only after index replacement.
func MergeMJPEGSegments(ctx context.Context, segments []*model.Recording, store *storage.Manager, cameraID string) (*model.Recording, error) {
	if len(segments) == 0 {
		return nil, fmt.Errorf("no segments to merge")
	}

	for i, seg := range segments {
		if seg == nil || seg.CameraID != cameraID || (i > 0 && !adjacent(segments[i-1], seg)) {
			return nil, fmt.Errorf("incompatible MJPEG segment at index %d", i)
		}
	}
	// Step 1: Create output directory via store.CreateSegment.
	tempPath, finalPath, err := store.CreateSegment(cameraID, string(model.FormatMJPEG))
	if err != nil {
		return nil, fmt.Errorf("create merged segment: %w", err)
	}

	// Track timing and counts from all source segments.
	var earliestStarted time.Time
	var latestEnded time.Time
	var totalDuration float64
	var totalFrameCount int

	for _, seg := range segments {
		if seg.StartedAt.Before(earliestStarted) || earliestStarted.IsZero() {
			earliestStarted = seg.StartedAt
		}
		if seg.EndedAt.After(latestEnded) {
			latestEnded = seg.EndedAt
		}
		totalDuration += seg.Duration
		totalFrameCount += seg.FrameCount
	}

	defer os.RemoveAll(tempPath)
	// Step 2: Link files from each source segment directory into the output directory.
	for _, seg := range segments {
		srcDir := seg.FilePath

		entries, err := os.ReadDir(srcDir)
		if err != nil {
			return nil, fmt.Errorf("read segment dir %q: %w", srcDir, err)
		}

		// Sort by name for deterministic ordering.
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})

		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				return nil, fmt.Errorf("unexpected non-file entry in %q", srcDir)
			}

			srcFile := filepath.Join(srcDir, entry.Name())
			dstFile := filepath.Join(tempPath, entry.Name())

			if err := os.Link(srcFile, dstFile); err != nil {
				return nil, fmt.Errorf("link file %q to %q: %w", srcFile, dstFile, err)
			}
		}

	}

	// Step 4: Calculate total size via filepath.Walk on the output directory.
	var totalSize int64
	err = filepath.Walk(tempPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			totalSize += info.Size()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Step 5: Close the segment (atomic rename from temp to final).
	if err := store.CloseSegment(tempPath, finalPath); err != nil {
		return nil, fmt.Errorf("close merged segment: %w", err)
	}

	// Step 6: Build the merged recording metadata.
	merged := &model.Recording{
		ID:       fmt.Sprintf("%d", time.Now().UnixNano()),
		CameraID: cameraID, StreamID: segments[0].StreamID, Source: mergedSource(segments),
		GapReason:     segments[0].GapReason,
		ReconnectedAt: segments[0].ReconnectedAt,
		FilePath:      finalPath,
		Format:        model.FormatMJPEG,
		StartedAt:     earliestStarted,
		EndedAt:       latestEnded,
		Duration:      totalDuration,
		FileSize:      totalSize,
		FrameCount:    totalFrameCount,
	}

	return merged, nil
}

// Remove only files actually retained by the published directory.
func retireLinkedJPEGs(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(src, entry.Name())
		a, e := os.Lstat(path)
		if e != nil {
			return e
		}
		b, e := os.Lstat(filepath.Join(dst, entry.Name()))
		if e != nil {
			return e
		}
		if !a.Mode().IsRegular() || !os.SameFile(a, b) {
			return fmt.Errorf("source changed: %s", path)
		}
		if e = os.Remove(path); e != nil {
			return e
		}
	}
	return os.Remove(src)
}
