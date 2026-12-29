package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// SaveCameraExtras persists non-column per-camera settings as JSON.
func (d *DB) SaveCameraExtras(ctx context.Context, cam config.CameraConfig) error {
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockCameraForStreamBinding(ctx, tx, cam.ID); err != nil {
		return err
	}
	var raw sql.NullString
	if err = tx.QueryRowContext(ctx, "SELECT extras_json FROM cameras WHERE id=?", cam.ID).Scan(&raw); err != nil {
		return err
	}
	existing, err := unmarshalCameraExtras(raw.String)
	if err != nil {
		return err
	}
	var bound sql.NullString
	if err = tx.QueryRowContext(ctx, "SELECT MIN(stream_id) FROM stream_bindings WHERE camera_id=?", cam.ID).Scan(&bound); err != nil {
		return err
	}
	if bound.Valid {
		cam.StreamID = bound.String
	} else if existing.StreamID != "" {
		cam.StreamID = existing.StreamID
	}
	next, err := marshalCameraExtras(cam)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE cameras SET extras_json=? WHERE id=?", next, cam.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// CameraCreateMetadata holds fields stored in the database but not in the
// runtime camera configuration.
type CameraCreateMetadata struct {
	Description string
	Location    string
	Brand       string
	Model       string
	Serial      string
	ProfileName string
}

// CreateCameraWithBinding inserts a new camera, its configuration, and its
// stream ownership in one transaction. A conflicting claim leaves no camera
// record behind. Existing camera IDs are never overwritten.
func (d *DB) CreateCameraWithBinding(ctx context.Context, cam config.CameraConfig, meta CameraCreateMetadata) error {
	defer d.LockRelayStream(config.IngestStreamID(cam))()
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := insertBoundCamera(ctx, tx, cam, meta); err != nil {
		return err
	}
	return tx.Commit()
}

// ImportLegacyCameras is all-or-nothing. A retry after a failed YAML rewrite
// may fill a missing index but must never undo a newer bind or revive an archive.
func (d *DB) ImportLegacyCameras(ctx context.Context, cams []config.CameraConfig) error {
	defer d.lockAllRelays()()
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := make(map[string]bool)
	for _, cam := range cams {
		if strings.TrimSpace(cam.ID) == "" || seen[cam.ID] {
			return fmt.Errorf("invalid or duplicate legacy camera %q", cam.ID)
		}
		seen[cam.ID] = true
		if err := importLegacyCamera(ctx, tx, cam); err != nil {
			return fmt.Errorf("legacy camera %q: %w", cam.ID, err)
		}
	}
	return tx.Commit()
}

func importLegacyCamera(ctx context.Context, tx *dialectTx, cam config.CameraConfig) error {
	stream := config.IngestStreamID(cam)
	if err := lockCameraForStreamBinding(ctx, tx, cam.ID); err != nil && err != sql.ErrNoRows {
		return err
	}
	var raw sql.NullString
	var archived int
	err := tx.QueryRowContext(ctx, "SELECT extras_json, archived FROM cameras WHERE id=?", cam.ID).Scan(&raw, &archived)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	missing := err == sql.ErrNoRows
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stream_bindings WHERE camera_id=? AND stream_id<>?", cam.ID, stream).Scan(&count); err != nil {
		return err
	}
	if archived != 0 || count != 0 {
		return ErrCameraStreamBindingChanged
	}
	if missing {
		return insertBoundCamera(ctx, tx, cam, CameraCreateMetadata{})
	}
	extras, err := unmarshalCameraExtras(raw.String)
	if err != nil {
		return err
	}
	if extras.StreamID != "" && extras.StreamID != stream {
		return ErrCameraStreamBindingChanged
	}
	if err := claimStreamBinding(ctx, tx, stream, cam.ID); err != nil {
		return err
	}
	if extras.StreamID == "" {
		// Older releases could stop after the base row insert.
		extras.StreamID = stream
		if !raw.Valid || raw.String == "" || raw.String == "{}" {
			cam.StreamID = stream
			extras = extrasFromCameraConfig(cam)
		}
		buf, err := json.Marshal(extras)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE cameras SET extras_json=? WHERE id=?", string(buf), cam.ID)
		return err
	}
	return nil
}

func insertBoundCamera(ctx context.Context, tx *dialectTx, cam config.CameraConfig, meta CameraCreateMetadata) error {
	cam.StreamID = config.IngestStreamID(cam)
	cam.RTSPTransport = config.NormalizeRTSPTransport(cam.RTSPTransport)
	raw, err := marshalCameraExtras(cam)
	if err != nil {
		return err
	}
	state := cam.ActivationState
	if state == "" {
		state = config.ActivationActive
	}
	enabled := 0
	if cam.Enabled {
		enabled = 1
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cameras
		(id, name, protocol, encoding, rtsp_transport, url, username, password, enabled,
		 onvif_endpoint, profile_token, stream_encoding, extras_json, activation_state, stable_id,
		 description, location, brand, model, serial_number, profile_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cam.ID, cam.Name, cam.Protocol, cam.Encoding, cam.RTSPTransport, cam.URL, cam.Username, cam.Password, enabled,
		cam.ONVIFEndpoint, cam.ProfileToken, cam.StreamEncoding, raw, state, cam.StableID,
		meta.Description, meta.Location, meta.Brand, meta.Model, meta.Serial, meta.ProfileName); err != nil {
		return err
	}
	if err := claimStreamBinding(ctx, tx, cam.StreamID, cam.ID); err != nil {
		return err
	}
	return nil
}

// SetManualRecordingPaused stores the operator override on the camera, not its current stream.
func (d *DB) SetManualRecordingPaused(ctx context.Context, cam config.CameraConfig, paused bool) error {
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize with binding changes and update only the enable bit: never
	// replace a concurrently edited schedule or synthesize a missing plan.
	res, err := tx.ExecContext(ctx, "UPDATE cameras SET manual_recording_paused=? WHERE id=? AND archived=0", boolToInt(paused), cam.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// MySQL may report zero changed rows for an idempotent update.
		var current int
		err = tx.QueryRowContext(ctx, "SELECT manual_recording_paused FROM cameras WHERE id=? AND archived=0", cam.ID).Scan(&current)
		if err == sql.ErrNoRows {
			return &model.CameraNotFoundError{CameraID: cam.ID}
		}
		if err != nil {
			return err
		}
		if current != boolToInt(paused) {
			return ErrCameraStreamBindingChanged
		}
	}
	var stream, revision sql.NullString
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT MIN(stream_id),MIN(binding_revision),COUNT(*) FROM stream_bindings WHERE camera_id=?", cam.ID).Scan(&stream, &revision, &count); err != nil {
		return err
	}
	if count > 1 || (count == 1 && stream.String != config.IngestStreamID(cam)) || (cam.BindingRevision != "" && revision.String != cam.BindingRevision) {
		return ErrCameraStreamBindingChanged
	}
	if count == 1 {
		if _, err = tx.ExecContext(ctx, "UPDATE recording_plans SET enabled=?,updated_at=CURRENT_TIMESTAMP WHERE stream_id=?", boolToInt(!paused), stream.String); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListCameraConfigs returns runtime camera configs from the database (including passwords).
func (d *DB) ListCameraConfigs(ctx context.Context) ([]config.CameraConfig, error) {
	return listCameraConfigs(ctx, d.queryContext, "", "")
}

// CreateGB28181Camera commits the camera and both representations of the stream
// binding together and clearing conflicting bindings left by deleted cameras.
func (d *DB) CreateGB28181Camera(ctx context.Context, id, name, url string) (*config.CameraConfig, error) {
	defer d.LockRelayStream(id)()
	raw, err := json.Marshal(cameraExtras{StreamID: id})
	if err != nil {
		return nil, err
	}
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Clear legacy orphan bindings before creating the camera, including aliases
	// that would otherwise become associated with it once its ID is reused.
	if err := deleteOrphanStreamBindings(ctx, tx, id, id); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO cameras (id, name, protocol, encoding, url, enabled, extras_json)
		VALUES (?, ?, 'gb28181', 'h264', ?, 1, ?)`, id, name, url, string(raw)); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO stream_bindings (stream_id, camera_id,binding_revision) VALUES (?, ?,?)`, id, id, uuid.NewString()); err != nil {
		return nil, err
	}
	configs, err := listCameraConfigs(ctx, tx.QueryContext, "", id)
	if err != nil {
		return nil, err
	}
	if len(configs) != 1 || configs[0].ID != id {
		return nil, sql.ErrNoRows
	}
	// The transaction uses the play context so Stop or peer BYE can cancel
	// it before commit, without waiting for the database or runtime locks.
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &configs[0], nil
}

// CheckCameraStreamBinding checks both persisted representations of a binding.
// Legacy camera extras can omit the stream ID and use the binding index alone.
func (d *DB) CheckCameraStreamBinding(ctx context.Context, cameraID, streamID string) error {
	var raw sql.NullString
	err := d.queryRowContext(ctx, `SELECT c.extras_json FROM cameras c
		JOIN stream_bindings b ON b.camera_id = c.id
		WHERE c.id = ? AND b.stream_id = ?`, cameraID, streamID).Scan(&raw)
	if err == sql.ErrNoRows {
		return ErrCameraStreamBindingChanged
	}
	if err != nil {
		return err
	}
	extras, err := unmarshalCameraExtras(raw.String)
	if err != nil {
		return err
	}
	if extras.StreamID != "" && extras.StreamID != streamID {
		return ErrCameraStreamBindingChanged
	}
	return nil
}

// RestoreCameraRuntime validates runtime config before changing archive state.
// The camera and all its recordings are restored in the same transaction.
func (d *DB) RestoreCameraRuntime(ctx context.Context, id string) (*config.CameraConfig, error) {
	defer d.lockAllRelays()()
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	archived, exists, err := lockCameraArchiveState(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if !exists || !archived {
		return nil, sql.ErrNoRows
	}
	configs, err := listCameraConfigs(ctx, tx.QueryContext, id, "")
	if err != nil {
		return nil, err
	}
	var target *config.CameraConfig
	for i := range configs {
		if configs[i].ID == id {
			target = &configs[i]
			break
		}
	}
	if target == nil {
		return nil, sql.ErrNoRows
	}
	target.StreamID, err = claimRuntimeStream(ctx, tx, id, target.StreamID)
	if err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, "SELECT binding_revision FROM stream_bindings WHERE camera_id=? AND stream_id=?", id, target.StreamID).Scan(&target.BindingRevision); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE cameras SET archived=0, archived_at=NULL WHERE id=? AND archived=1`, id)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, sql.ErrNoRows
	}
	if _, err = tx.ExecContext(ctx, `UPDATE recordings SET archived=0 WHERE camera_id=? AND archived=1`, id); err != nil {
		return nil, err
	}
	// BeginTx uses the same context as the edits: database/sql rejects
	// Commit on cancellation and rolls back both archive changes.
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	d.invalidateRecordingsCache()
	return target, nil
}

func listCameraConfigs(ctx context.Context, query func(context.Context, string, ...any) (*sql.Rows, error), archivedID, onlyID string) ([]config.CameraConfig, error) {
	filter := `WHERE archived=0 OR (id=? AND ?<>'')`
	args := []any{archivedID, archivedID}
	if onlyID != "" {
		filter = `WHERE archived=0 AND id=?`
		args = []any{onlyID}
	}
	rows, err := query(ctx, `SELECT id, name, protocol, encoding, rtsp_transport, url, username, password, enabled,
		onvif_endpoint, profile_token, stream_encoding, extras_json,
		merge_enabled, merge_check_interval, merge_window_size, merge_batch_limit, merge_min_segment_age, merge_min_segments_to_merge, merge_rolling_enabled, merge_rolling_debounce,
		COALESCE(activation_state,'active'), COALESCE(stable_id,''), manual_recording_paused,
		COALESCE((SELECT MIN(b.binding_revision) FROM stream_bindings b WHERE b.camera_id=cameras.id),'')
		FROM cameras `+filter+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var configs []config.CameraConfig
	for rows.Next() {
		var cam config.CameraConfig
		var extrasRaw sql.NullString
		var mergeEnabled, mergeRollingEnabled sql.NullBool
		var mergeCheckInterval, mergeWindowSize, mergeMinSegmentAge, mergeRollingDebounce sql.NullString
		var mergeBatchLimit, mergeMinSegmentsToMerge sql.NullInt64
		if err := rows.Scan(
			&cam.ID, &cam.Name, &cam.Protocol, &cam.Encoding, &cam.RTSPTransport, &cam.URL, &cam.Username, &cam.Password, &cam.Enabled,
			&cam.ONVIFEndpoint, &cam.ProfileToken, &cam.StreamEncoding, &extrasRaw,
			&mergeEnabled, &mergeCheckInterval, &mergeWindowSize, &mergeBatchLimit, &mergeMinSegmentAge, &mergeMinSegmentsToMerge, &mergeRollingEnabled, &mergeRollingDebounce,
			&cam.ActivationState, &cam.StableID, &cam.ManualRecordingPaused, &cam.BindingRevision,
		); err != nil {
			return nil, err
		}
		cam.RTSPTransport = config.NormalizeRTSPTransport(cam.RTSPTransport)
		if extrasRaw.Valid {
			raw := extrasRaw.String
			extras, err := unmarshalCameraExtras(raw)
			if err != nil {
				return nil, err
			}
			applyExtrasToCamera(&cam, extras)
			if !extrasHasAudioEnabled(raw) {
				config.ApplyCameraAudioDefault(&cam)
			}
		} else {
			applyExtrasToCamera(&cam, cameraExtras{})
			config.ApplyCameraAudioDefault(&cam)
		}
		row := CameraRow{
			MergeEnabled:            nullBoolToPtr(mergeEnabled),
			MergeCheckInterval:      nullStringToPtr(mergeCheckInterval),
			MergeWindowSize:         nullStringToPtr(mergeWindowSize),
			MergeBatchLimit:         nullInt64ToPtr(mergeBatchLimit),
			MergeMinSegmentAge:      nullStringToPtr(mergeMinSegmentAge),
			MergeMinSegmentsToMerge: nullInt64ToPtr(mergeMinSegmentsToMerge),
			MergeRollingEnabled:     nullBoolToPtr(mergeRollingEnabled),
			MergeRollingDebounce:    nullStringToPtr(mergeRollingDebounce),
		}
		cam.Merge = mergeConfigFromRow(row)
		configs = append(configs, cam)
	}
	return configs, rows.Err()
}

// GetCameraIngestConfig loads the identity and ingest stream for teardown when
// the camera is not in runtime configuration. It includes archived cameras.
func (d *DB) GetCameraIngestConfig(ctx context.Context, cameraID string) (*config.CameraConfig, error) {
	cam := config.CameraConfig{ID: cameraID}
	var raw, boundStream sql.NullString
	var bindingCount int
	err := d.queryRowContext(ctx, `SELECT c.protocol, c.extras_json, MIN(b.stream_id), COUNT(b.stream_id), COALESCE(MIN(b.binding_revision),'')
		FROM cameras c LEFT JOIN stream_bindings b ON b.camera_id = c.id
		WHERE c.id = ? GROUP BY c.id, c.protocol, c.extras_json`, cameraID).
		Scan(&cam.Protocol, &raw, &boundStream, &bindingCount, &cam.BindingRevision)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	extras, err := unmarshalCameraExtras(raw.String)
	if err != nil {
		return nil, err
	}
	cam.StreamID = strings.TrimSpace(extras.StreamID)
	if cam.StreamID == "" {
		if bindingCount > 1 {
			return nil, fmt.Errorf("camera %q has multiple stream bindings and no explicit ingest stream", cameraID)
		}
		cam.StreamID = strings.TrimSpace(boundStream.String)
	}
	cam.StreamID = config.IngestStreamID(cam)
	return &cam, nil
}

// The caller holds the camera row lock. Legacy rows may only have an index;
// never guess between multiple owners, or overwrite a subsequent claim.
func claimRuntimeStream(ctx context.Context, tx *dialectTx, id, stream string) (string, error) {
	var indexed sql.NullString
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT MIN(stream_id),COUNT(*) FROM stream_bindings WHERE camera_id=?", id).Scan(&indexed, &count); err != nil {
		return "", err
	}
	stream = strings.TrimSpace(stream)
	if stream == "" {
		stream = indexed.String
	}
	if stream == "" {
		stream = id
	}
	if count > 1 || (count == 1 && indexed.String != stream) {
		return "", ErrCameraStreamBindingChanged
	}
	return stream, claimStreamBinding(ctx, tx, stream, id)
}
