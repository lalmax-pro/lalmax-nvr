package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/ai"
	"github.com/lalmax-pro/lalmax-nvr/internal/ai/multimodal"
)

// Keep result details in the existing metadata column so histories still copy
// between SQLite, PostgreSQL and MySQL using the same schema.
const (
	aiRiskLevelKey = "_nvr_risk_level"
	aiEvidenceKey  = "_nvr_risk_evidence"
)

type AIHistoryFilter struct {
	CameraID string
	Label    string
	Limit    int
	Offset   int
}

func (d *DB) createAITables(ctx context.Context) error {
	detectionSQL := `CREATE TABLE IF NOT EXISTS ai_detections (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		camera_id TEXT NOT NULL,
		pts INTEGER DEFAULT 0,
		timestamp INTEGER NOT NULL,
		image_url TEXT DEFAULT '',
		detections_json TEXT NOT NULL DEFAULT '[]',
		created_at TEXT DEFAULT (strftime('%Y-%m-%d %H:%M:%f', 'now'))
	);`
	analysisSQL := `CREATE TABLE IF NOT EXISTS ai_analyses (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		camera_id TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		analysis TEXT NOT NULL DEFAULT '',
		labels_json TEXT NOT NULL DEFAULT '[]',
		confidence REAL DEFAULT 0,
		image_url TEXT DEFAULT '',
		trigger_detections_json TEXT NOT NULL DEFAULT '[]',
		metadata_json TEXT NOT NULL DEFAULT '{}',
		created_at TEXT DEFAULT (strftime('%Y-%m-%d %H:%M:%f', 'now'))
	);`
	if _, err := d.execContext(ctx, detectionSQL); err != nil {
		return err
	}
	if _, err := d.execContext(ctx, analysisSQL); err != nil {
		return err
	}
	if d.driver == DriverMySQL {
		// Older MySQL schemas translate TEXT columns with defaults to VARCHAR(191).
		// Structured evidence can exceed that limit even when it contains one observation.
		var metadataType string
		if err := d.queryRowContext(ctx, `SELECT DATA_TYPE FROM information_schema.COLUMNS
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'ai_analyses' AND COLUMN_NAME = 'metadata_json'`).Scan(&metadataType); err != nil {
			return fmt.Errorf("inspect MySQL AI analysis metadata: %w", err)
		}
		if metadataType == "varchar" {
			if _, err := d.execContext(ctx, "ALTER TABLE ai_analyses MODIFY COLUMN metadata_json MEDIUMTEXT NOT NULL"); err != nil {
				return fmt.Errorf("widen MySQL AI analysis metadata: %w", err)
			}
		}
	}
	_, _ = d.execContext(ctx, `CREATE INDEX IF NOT EXISTS idx_ai_detections_camera_time ON ai_detections(camera_id, timestamp DESC)`)
	_, _ = d.execContext(ctx, `CREATE INDEX IF NOT EXISTS idx_ai_analyses_camera_time ON ai_analyses(camera_id, timestamp DESC)`)
	return nil
}

func (d *DB) InsertAIDetection(ctx context.Context, result ai.DetectionResult) error {
	if result.Timestamp == 0 {
		result.Timestamp = time.Now().UnixMilli()
	}
	payload, err := json.Marshal(result.Detections)
	if err != nil {
		return err
	}
	_, err = d.execContext(ctx, `
		INSERT INTO ai_detections (camera_id, pts, timestamp, image_url, detections_json)
		VALUES (?, ?, ?, ?, ?)`,
		result.CameraID, result.PTS, result.Timestamp, result.ImageURL, string(payload),
	)
	return err
}

func (d *DB) InsertAIAnalysis(ctx context.Context, raw interface{}) error {
	result, ok := raw.(multimodal.AnalysisResult)
	if !ok {
		if ptr, ok := raw.(*multimodal.AnalysisResult); ok && ptr != nil {
			result = *ptr
			ok = true
		}
	}
	if !ok {
		return fmt.Errorf("unsupported AI analysis type %T", raw)
	}
	if result.Timestamp == 0 {
		result.Timestamp = time.Now().UnixMilli()
	}
	labels, err := json.Marshal(result.Labels)
	if err != nil {
		return err
	}
	triggers, err := json.Marshal(result.TriggerDetections)
	if err != nil {
		return err
	}
	attributes := result.Metadata
	if result.RiskLevel != "" || len(result.Evidence) > 0 {
		attributes = maps.Clone(attributes)
		if attributes == nil {
			attributes = make(map[string]string)
		}
		attributes[aiRiskLevelKey] = string(result.RiskLevel)
		if len(result.Evidence) > 0 {
			evidence, err := json.Marshal(result.Evidence)
			if err != nil {
				return err
			}
			attributes[aiEvidenceKey] = string(evidence)
		}
	}
	metadata, err := json.Marshal(attributes)
	if err != nil {
		return err
	}
	_, err = d.execContext(ctx, `
		INSERT INTO ai_analyses (camera_id, timestamp, analysis, labels_json, confidence, image_url, trigger_detections_json, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		result.CameraID, result.Timestamp, result.Analysis, string(labels), result.Confidence, result.ImageURL, string(triggers), string(metadata),
	)
	return err
}

func (d *DB) ListAIDetections(ctx context.Context, filter AIHistoryFilter) ([]ai.DetectionResult, int, error) {
	limit, offset := normalizeAIHistoryPage(filter.Limit, filter.Offset)
	where, args := aiHistoryWhere(filter.CameraID, filter.Label)

	var total int
	if err := d.queryRowContext(ctx, `SELECT COUNT(*) FROM ai_detections `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, offset)
	rows, err := d.queryContext(ctx, `
		SELECT camera_id, pts, timestamp, image_url, detections_json
		FROM ai_detections `+where+`
		ORDER BY timestamp DESC, id DESC
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []ai.DetectionResult
	for rows.Next() {
		var result ai.DetectionResult
		var payload string
		if err := rows.Scan(&result.CameraID, &result.PTS, &result.Timestamp, &result.ImageURL, &payload); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal([]byte(payload), &result.Detections)
		out = append(out, result)
	}
	return out, total, rows.Err()
}

func (d *DB) ListAIAnalyses(ctx context.Context, filter AIHistoryFilter) ([]multimodal.AnalysisResult, int, error) {
	limit, offset := normalizeAIHistoryPage(filter.Limit, filter.Offset)
	where, args := aiHistoryWhere(filter.CameraID, "")

	var total int
	if err := d.queryRowContext(ctx, `SELECT COUNT(*) FROM ai_analyses `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, offset)
	rows, err := d.queryContext(ctx, `
		SELECT camera_id, timestamp, analysis, labels_json, confidence, image_url, trigger_detections_json, metadata_json
		FROM ai_analyses `+where+`
		ORDER BY timestamp DESC, id DESC
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []multimodal.AnalysisResult
	for rows.Next() {
		var result multimodal.AnalysisResult
		var labels, triggers, metadata string
		if err := rows.Scan(&result.CameraID, &result.Timestamp, &result.Analysis, &labels, &result.Confidence, &result.ImageURL, &triggers, &metadata); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal([]byte(labels), &result.Labels)
		_ = json.Unmarshal([]byte(triggers), &result.TriggerDetections)
		_ = json.Unmarshal([]byte(metadata), &result.Metadata)
		if level := result.Metadata[aiRiskLevelKey]; level != "" {
			result.RiskLevel = multimodal.NormalizeRiskLevel(level)
		}
		if evidence := result.Metadata[aiEvidenceKey]; evidence != "" {
			if err := json.Unmarshal([]byte(evidence), &result.Evidence); err != nil {
				result.Evidence = nil
			}
		}
		if result.RiskLevel != "" && len(result.Evidence) == 0 {
			result.RiskLevel = multimodal.RiskLevelUnknown
		}
		delete(result.Metadata, aiRiskLevelKey)
		delete(result.Metadata, aiEvidenceKey)
		out = append(out, result)
	}
	return out, total, rows.Err()
}

func normalizeAIHistoryPage(limit, offset int) (int, int) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func aiHistoryWhere(cameraID, label string) (string, []interface{}) {
	where := []string{}
	args := []interface{}{}
	if cameraID != "" {
		where = append(where, "camera_id = ?")
		args = append(args, cameraID)
	}
	if label != "" {
		where = append(where, "detections_json LIKE ?")
		args = append(args, "%"+label+"%")
	}
	if len(where) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(where, " AND "), args
}
