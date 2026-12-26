package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// CameraRow represents a camera record from the SQLite database.
// Shared fields with config.CameraConfig: ID, Name, Protocol, Encoding, URL, Username,
// ONVIFEndpoint, ProfileToken, StreamEncoding, Enabled.
// CameraRow adds DB-only fields: Description, Location, Brand, Model, SerialNumber,
// RetentionDays, Status, LastSeen, HasPassword, merge config, archive fields.
type CameraRow struct {
	ID            string               `json:"id"`
	Name          string               `json:"name"`
	Protocol      string               `json:"protocol"`
	Encoding      string               `json:"encoding"`
	RTSPTransport string               `json:"rtsp_transport"`
	URL           string               `json:"url"`
	Enabled       bool                 `json:"enabled"`
	Description   string               `json:"description"`
	Location      string               `json:"location"`
	Brand         string               `json:"brand"`
	Model         string               `json:"model"`
	SerialNumber  string               `json:"serial_number"`
	RetentionDays int                  `json:"retention_days"`
	Status        model.RecorderStatus `json:"status"`
	ErrorType     *string              `json:"error_type"`
	ErrorDetail   *string              `json:"error_detail"`
	LastSeen      *time.Time           `json:"last_seen,omitempty"`
	Username      string               `json:"username"`
	HasPassword   bool                 `json:"has_password"`
	// Per-camera merge config (nil = use global)
	MergeEnabled            *bool      `json:"merge_enabled,omitempty"`
	MergeCheckInterval      *string    `json:"merge_check_interval,omitempty"`
	MergeWindowSize         *string    `json:"merge_window_size,omitempty"`
	MergeBatchLimit         *int       `json:"merge_batch_limit,omitempty"`
	MergeMinSegmentAge      *string    `json:"merge_min_segment_age,omitempty"`
	MergeMinSegmentsToMerge *int       `json:"merge_min_segments_to_merge,omitempty"`
	MergeRollingEnabled     *bool      `json:"merge_rolling_enabled,omitempty"`
	MergeRollingDebounce    *string    `json:"merge_rolling_debounce,omitempty"`
	ONVIFEndpoint           string     `json:"onvif_endpoint"`
	ProfileToken            string     `json:"profile_token"`
	ProfileName             string     `json:"profile_name"`
	StreamEncoding          string     `json:"stream_encoding"`
	Archived                bool       `json:"archived"`
	ArchivedAt              *time.Time `json:"archived_at,omitempty"`
	ArchiveRetentionDays    int        `json:"archive_retention_days"`
	// AudioEnabled is injected from camera config extras at API response time.
	AudioEnabled bool `json:"audio_enabled,omitempty"`
	// SourceType describes ingest origin (rtmp_push, srt_push, relay_pull, etc.).
	SourceType string `json:"source_type,omitempty"`
	// RecordingPaused is injected at API response time (not stored in DB)
	RecordingPaused bool `json:"recording_paused"`
	// ActivationState: active (default) | pending_activation
	ActivationState string `json:"activation_state,omitempty"`
	// StableID is the ONVIF serial used for IP self-healing.
	StableID string `json:"stable_id,omitempty"`
	// StreamID is the lalmax stream this camera ingests from.
	// Injected from the stream binding / extras at API response time.
	StreamID string `json:"stream_id,omitempty"`
	// SubStreamURL is injected from extras at API response time.
	SubStreamURL          string `json:"sub_stream_url,omitempty"`
	SnapshotSource        string `json:"snapshot_source,omitempty"`
	SnapshotURLConfigured bool   `json:"snapshot_url_configured"`
	// SubProfileToken is the ONVIF sub-stream profile token.
	SubProfileToken string `json:"sub_profile_token,omitempty"`
	// SubnetHints are extra /24 (or smaller) CIDRs for IP rediscovery.
	SubnetHints []string `json:"subnet_hints,omitempty"`
	// RecordingMode is derived from the stream's recording plan at API response
	// time; it is not stored on the camera. Empty means "no plan".
	RecordingMode string `json:"recording_mode,omitempty"`
	// Adaptive holds sparse-recording settings when the plan mode is adaptive.
	Adaptive  *config.CameraAdaptiveConfig `json:"adaptive,omitempty"`
	CreatedAt time.Time                    `json:"created_at"`
}

func (d *DB) ListCameras(ctx context.Context) ([]CameraRow, error) {
	rows, err := d.queryContext(ctx, `SELECT id, name, protocol, encoding, rtsp_transport, url, enabled, description, location, brand, model, serial_number, retention_days, username, CASE WHEN password IS NOT NULL AND password != '' THEN 1 ELSE 0 END as has_password,
		merge_enabled, merge_check_interval, merge_window_size, merge_batch_limit, merge_min_segment_age, merge_min_segments_to_merge, merge_rolling_enabled, merge_rolling_debounce,
		onvif_endpoint, profile_token, profile_name, stream_encoding,
		archived, archived_at, archive_retention_days,
		COALESCE(activation_state,'active'), COALESCE(stable_id,''), created_at
		FROM cameras WHERE archived=0 ORDER BY id;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []CameraRow
	for rows.Next() {
		var c CameraRow
		var mergeEnabled, mergeRollingEnabled sql.NullBool
		var mergeCheckInterval, mergeWindowSize, mergeMinSegmentAge, mergeRollingDebounce sql.NullString
		var mergeBatchLimit, mergeMinSegmentsToMerge sql.NullInt64
		var archivedAtStr, createdAtStr sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &c.Protocol, &c.Encoding, &c.RTSPTransport, &c.URL, &c.Enabled, &c.Description, &c.Location, &c.Brand, &c.Model, &c.SerialNumber, &c.RetentionDays, &c.Username, &c.HasPassword,
			&mergeEnabled, &mergeCheckInterval, &mergeWindowSize, &mergeBatchLimit, &mergeMinSegmentAge, &mergeMinSegmentsToMerge, &mergeRollingEnabled, &mergeRollingDebounce,
			&c.ONVIFEndpoint, &c.ProfileToken, &c.ProfileName, &c.StreamEncoding,
			&c.Archived, &archivedAtStr, &c.ArchiveRetentionDays, &c.ActivationState, &c.StableID, &createdAtStr); err != nil {
			return nil, err
		}
		c.MergeEnabled = nullBoolToPtr(mergeEnabled)
		c.MergeCheckInterval = nullStringToPtr(mergeCheckInterval)
		c.MergeWindowSize = nullStringToPtr(mergeWindowSize)
		c.MergeBatchLimit = nullInt64ToPtr(mergeBatchLimit)
		c.MergeMinSegmentAge = nullStringToPtr(mergeMinSegmentAge)
		c.MergeMinSegmentsToMerge = nullInt64ToPtr(mergeMinSegmentsToMerge)
		c.MergeRollingEnabled = nullBoolToPtr(mergeRollingEnabled)
		c.MergeRollingDebounce = nullStringToPtr(mergeRollingDebounce)
		if archivedAtStr.Valid && archivedAtStr.String != "" {
			t := scanTime(archivedAtStr)
			c.ArchivedAt = &t
		}
		if createdAtStr.Valid && createdAtStr.String != "" {
			c.CreatedAt = scanTime(createdAtStr)
		}
		res = append(res, c)
	}
	return res, nil
}

// ListArchivedCameras returns only cameras marked as archived.
func (d *DB) ListArchivedCameras(ctx context.Context) ([]CameraRow, error) {
	rows, err := d.queryContext(ctx, `SELECT id, name, protocol, encoding, rtsp_transport, url, enabled, description, location, brand, model, serial_number, retention_days, username, CASE WHEN password IS NOT NULL AND password != '' THEN 1 ELSE 0 END as has_password,
		merge_enabled, merge_check_interval, merge_window_size, merge_batch_limit, merge_min_segment_age, merge_min_segments_to_merge, merge_rolling_enabled, merge_rolling_debounce,
		onvif_endpoint, profile_token, profile_name, stream_encoding,
		archived, archived_at, archive_retention_days,
		COALESCE(activation_state,'active'), COALESCE(stable_id,''), created_at
		FROM cameras WHERE archived=1 ORDER BY id;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []CameraRow
	for rows.Next() {
		var c CameraRow
		var mergeEnabled, mergeRollingEnabled sql.NullBool
		var mergeCheckInterval, mergeWindowSize, mergeMinSegmentAge, mergeRollingDebounce sql.NullString
		var mergeBatchLimit, mergeMinSegmentsToMerge sql.NullInt64
		var archivedAtStr, createdAtStr sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &c.Protocol, &c.Encoding, &c.RTSPTransport, &c.URL, &c.Enabled, &c.Description, &c.Location, &c.Brand, &c.Model, &c.SerialNumber, &c.RetentionDays, &c.Username, &c.HasPassword,
			&mergeEnabled, &mergeCheckInterval, &mergeWindowSize, &mergeBatchLimit, &mergeMinSegmentAge, &mergeMinSegmentsToMerge, &mergeRollingEnabled, &mergeRollingDebounce,
			&c.ONVIFEndpoint, &c.ProfileToken, &c.ProfileName, &c.StreamEncoding,
			&c.Archived, &archivedAtStr, &c.ArchiveRetentionDays, &c.ActivationState, &c.StableID, &createdAtStr); err != nil {
			return nil, err
		}
		c.MergeEnabled = nullBoolToPtr(mergeEnabled)
		c.MergeCheckInterval = nullStringToPtr(mergeCheckInterval)
		c.MergeWindowSize = nullStringToPtr(mergeWindowSize)
		c.MergeBatchLimit = nullInt64ToPtr(mergeBatchLimit)
		c.MergeMinSegmentAge = nullStringToPtr(mergeMinSegmentAge)
		c.MergeMinSegmentsToMerge = nullInt64ToPtr(mergeMinSegmentsToMerge)
		c.MergeRollingEnabled = nullBoolToPtr(mergeRollingEnabled)
		c.MergeRollingDebounce = nullStringToPtr(mergeRollingDebounce)
		if archivedAtStr.Valid && archivedAtStr.String != "" {
			t := scanTime(archivedAtStr)
			c.ArchivedAt = &t
		}
		if createdAtStr.Valid && createdAtStr.String != "" {
			c.CreatedAt = scanTime(createdAtStr)
		}
		res = append(res, c)
	}
	return res, nil
}

// UpsertCamera inserts or updates a camera record in the database
func (d *DB) UpsertCamera(ctx context.Context, id, name, protocol, encoding, url, username, password string, enabled bool, onvifEndpoint, profileToken, streamEncoding string, extras ...string) error {
	rtspTransport := "tcp"
	if len(extras) > 0 && extras[0] != "" {
		rtspTransport = extras[0]
	}

	q := `INSERT INTO cameras(id, name, protocol, encoding, rtsp_transport, url, username, password, enabled, onvif_endpoint, profile_token, stream_encoding) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)

         ON CONFLICT(id) DO UPDATE SET name=excluded.name, protocol=excluded.protocol, encoding=excluded.encoding, rtsp_transport=excluded.rtsp_transport, url=excluded.url, username=excluded.username, password=excluded.password, enabled=excluded.enabled, onvif_endpoint=excluded.onvif_endpoint, profile_token=excluded.profile_token, stream_encoding=excluded.stream_encoding;`

	enabledValue := 0
	if enabled {
		enabledValue = 1
	}
	_, err := d.execContext(ctx, q, id, name, protocol, encoding, rtspTransport, url, username, password, enabledValue, onvifEndpoint, profileToken, streamEncoding)

	return err
}

// UpdateCameraProfileName updates the profile_name for a camera.
func (d *DB) UpdateCameraProfileName(ctx context.Context, id, profileName string) error {
	q := `UPDATE cameras SET profile_name=? WHERE id=?;`
	_, err := d.execContext(ctx, q, profileName, id)
	return err
}

// UpdateDefaultGB28181CameraName replaces the generated camera name
// only when it still matches the original system default.
func (d *DB) UpdateDefaultGB28181CameraName(
	ctx context.Context,
	id, channelID, newName string,
) error {
	if id == "" || channelID == "" || strings.TrimSpace(newName) == "" {
		return nil
	}

	q := `UPDATE cameras
          SET name = ?
          WHERE id = ?
            AND protocol = 'gb28181'
            AND name = ?;`

	_, err := d.execContext(
		ctx,
		q,
		strings.TrimSpace(newName),
		id,
		fmt.Sprintf("GB28181 %s", channelID),
	)
	return err
}

func (d *DB) GetCamera(ctx context.Context, cameraID string) (*CameraRow, error) {
	var c CameraRow
	var mergeEnabled, mergeRollingEnabled sql.NullBool
	var mergeCheckInterval, mergeWindowSize, mergeMinSegmentAge, mergeRollingDebounce sql.NullString
	var mergeBatchLimit, mergeMinSegmentsToMerge sql.NullInt64
	var archivedAtStr, createdAtStr sql.NullString
	err := d.queryRowContext(ctx, `SELECT id, name, protocol, encoding, rtsp_transport, url, enabled, description, location, brand, model, serial_number, retention_days, username, CASE WHEN password IS NOT NULL AND password != '' THEN 1 ELSE 0 END as has_password,
		merge_enabled, merge_check_interval, merge_window_size, merge_batch_limit, merge_min_segment_age, merge_min_segments_to_merge, merge_rolling_enabled, merge_rolling_debounce,
		onvif_endpoint, profile_token, profile_name, stream_encoding,
		archived, archived_at, archive_retention_days,
		COALESCE(activation_state,'active'), COALESCE(stable_id,''), created_at
		FROM cameras WHERE id = ?`, cameraID).Scan(
		&c.ID, &c.Name, &c.Protocol, &c.Encoding, &c.RTSPTransport, &c.URL, &c.Enabled, &c.Description, &c.Location, &c.Brand, &c.Model, &c.SerialNumber, &c.RetentionDays, &c.Username, &c.HasPassword,
		&mergeEnabled, &mergeCheckInterval, &mergeWindowSize, &mergeBatchLimit, &mergeMinSegmentAge, &mergeMinSegmentsToMerge, &mergeRollingEnabled, &mergeRollingDebounce,
		&c.ONVIFEndpoint, &c.ProfileToken, &c.ProfileName, &c.StreamEncoding,
		&c.Archived, &archivedAtStr, &c.ArchiveRetentionDays, &c.ActivationState, &c.StableID, &createdAtStr)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	c.MergeEnabled = nullBoolToPtr(mergeEnabled)
	c.MergeCheckInterval = nullStringToPtr(mergeCheckInterval)
	c.MergeWindowSize = nullStringToPtr(mergeWindowSize)
	c.MergeBatchLimit = nullInt64ToPtr(mergeBatchLimit)
	c.MergeMinSegmentAge = nullStringToPtr(mergeMinSegmentAge)
	c.MergeMinSegmentsToMerge = nullInt64ToPtr(mergeMinSegmentsToMerge)
	c.MergeRollingEnabled = nullBoolToPtr(mergeRollingEnabled)
	c.MergeRollingDebounce = nullStringToPtr(mergeRollingDebounce)
	if archivedAtStr.Valid && archivedAtStr.String != "" {
		t := scanTime(archivedAtStr)
		c.ArchivedAt = &t
	}
	if createdAtStr.Valid && createdAtStr.String != "" {
		c.CreatedAt = scanTime(createdAtStr)
	}
	return &c, nil
}

// DeleteCamera removes a camera and its stream bindings from the database.
// Returns an error if the camera does not exist.
func (d *DB) DeleteCamera(ctx context.Context, cameraID string) error {
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := lockCameraForStreamBinding(ctx, tx, cameraID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM stream_bindings WHERE camera_id = ?`, cameraID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM cameras WHERE id = ?`, cameraID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// UpdateCameraMetadata updates DB-only metadata fields for a camera.
func (d *DB) UpdateCameraMetadata(ctx context.Context, id, description, location, brand, model, serialNumber string, retentionDays int) error {
	q := `UPDATE cameras SET description=?, location=?, brand=?, model=?, serial_number=?, retention_days=? WHERE id=?;`
	_, err := d.execContext(ctx, q, description, location, brand, model, serialNumber, retentionDays, id)
	return err
}

// SetCameraStream points a camera at a lalmax stream.
// The camera's extras carry the authoritative stream_id; stream_bindings is kept
// in sync as the stream -> camera index (a camera has at most one binding).
func (d *DB) SetCameraStream(ctx context.Context, cameraID, streamID string) error {
	return d.setCameraStream(ctx, cameraID, streamID, nil, false)
}

// ErrCameraStreamBindingChanged means the current binding differs from the expected one.
var ErrCameraStreamBindingChanged = errors.New("camera stream binding changed")

// SetCameraStreamIfUnbound binds the camera only if both it and the stream
// are still unbound. The binding and the camera extras are committed together.
func (d *DB) SetCameraStreamIfUnbound(ctx context.Context, cameraID, streamID string) error {
	return d.setCameraStream(ctx, cameraID, streamID, nil, true)
}

// ErrStreamAlreadyBound means a different camera owns the target stream.
var ErrStreamAlreadyBound = errors.New("stream already mapped to a camera")

// SetCameraStreamIfCurrent replaces the current indexed binding. An empty
// expected stream means there must be no index entry for this camera.
func (d *DB) SetCameraStreamIfCurrent(ctx context.Context, cameraID, streamID, expectedStream string) error {
	return d.setCameraStream(ctx, cameraID, streamID, &expectedStream, false)
}

func (d *DB) setCameraStream(ctx context.Context, cameraID, streamID string, expectedStream *string, onlyIfUnbound bool) error {
	defer d.LockRelayStream(streamID)()
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := lockCameraForStreamBinding(ctx, tx, cameraID); err != nil {
		return err
	}
	var raw sql.NullString
	query := `SELECT extras_json FROM cameras WHERE id=?`
	// GB28181 can fill a legacy missing index entry before restoring an
	// archived camera. Explicit bind/unbind must not mutate archived cameras.
	if !onlyIfUnbound {
		query += " AND archived=0"
	}
	if err := tx.QueryRowContext(ctx, query, cameraID).Scan(&raw); err != nil {
		return err
	}
	extras, err := unmarshalCameraExtras(raw.String)
	if err != nil {
		return err
	}
	if err := deleteOrphanStreamBindings(ctx, tx, streamID, cameraID); err != nil {
		return err
	}

	if expectedStream != nil || onlyIfUnbound {
		var current, revision sql.NullString
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT MIN(stream_id), COUNT(*), MIN(binding_revision) FROM stream_bindings WHERE camera_id=?`, cameraID).Scan(&current, &count, &revision); err != nil {
			return err
		}
		if want, ok := ctx.Value(expectedBindingRevision{}).(string); ok && want != revision.String {
			return ErrCameraStreamBindingChanged
		}
		if (onlyIfUnbound && count != 0) || (expectedStream != nil && (count > 1 || current.String != *expectedStream)) {
			return ErrCameraStreamBindingChanged
		}
	}
	// The unique stream key arbitrates claims from different camera transactions,
	// including on backends where locking a camera does not lock other cameras.
	if err := claimStreamBinding(ctx, tx, streamID, cameraID); err != nil {
		if onlyIfUnbound && errors.Is(err, ErrStreamAlreadyBound) {
			return ErrCameraStreamBindingChanged
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM stream_bindings WHERE camera_id = ? AND stream_id <> ?`, cameraID, streamID); err != nil {
		return err
	}
	if extras.StreamID != streamID {
		if _, err := tx.ExecContext(ctx, "UPDATE stream_bindings SET binding_revision=? WHERE camera_id=? AND stream_id=?", uuid.NewString(), cameraID, streamID); err != nil {
			return err
		}
	}
	extras.StreamID = streamID
	buf, err := json.Marshal(extras)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cameras SET extras_json=? WHERE id=?`, string(buf), cameraID); err != nil {
		return err
	}
	return tx.Commit()
}

func claimStreamBinding(ctx context.Context, tx *dialectTx, streamID, cameraID string) error {
	// A duplicate key locks the existing row but does not transfer ownership.
	// Read the owner rather than inferring it from RowsAffected: MySQL can
	// report a no-op duplicate as either zero or one, depending on the DSN.
	if _, err := tx.ExecContext(ctx, `INSERT INTO stream_bindings (stream_id, camera_id,binding_revision) VALUES (?, ?,?)
		ON CONFLICT(stream_id) DO UPDATE SET camera_id=stream_bindings.camera_id`, streamID, cameraID, uuid.NewString()); err != nil {
		return err
	}
	query := `SELECT camera_id FROM stream_bindings WHERE stream_id=?`
	if tx.db.driver != DriverSQLite {
		query += " FOR UPDATE"
	}
	var owner string
	if err := tx.QueryRowContext(ctx, query, streamID).Scan(&owner); err != nil {
		return err
	}
	if owner != cameraID {
		return ErrStreamAlreadyBound
	}
	return nil
}

// Lock the camera before touching its bindings, for both replacement and
// conditional writes. SQLite obtains its transaction write lock on UPDATE.
func lockCameraForStreamBinding(ctx context.Context, tx *dialectTx, cameraID string) error {
	if tx.db.driver == DriverSQLite {
		_, err := tx.ExecContext(ctx, `UPDATE cameras SET extras_json = extras_json WHERE id = ?`, cameraID)
		return err
	}
	var id string
	return tx.QueryRowContext(ctx, `SELECT id FROM cameras WHERE id = ? FOR UPDATE`, cameraID).Scan(&id)
}

func deleteOrphanStreamBindings(ctx context.Context, tx *dialectTx, streamID, cameraID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM stream_bindings WHERE (stream_id = ? OR camera_id = ?)
		AND NOT EXISTS (SELECT 1 FROM cameras WHERE cameras.id = stream_bindings.camera_id)`, streamID, cameraID)
	return err
}

type expectedBindingRevision struct{}

// WithBindingRevision carries the revision from the same read as the expected
// owner. Compare it only while holding the camera transaction lock.
func WithBindingRevision(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, expectedBindingRevision{}, revision)
}

// StreamBinding represents a binding between a stream and a camera.
type StreamBinding struct {
	Revision  string    `json:"binding_revision"`
	StreamID  string    `json:"stream_id"`
	CameraID  string    `json:"camera_id"`
	CreatedAt time.Time `json:"created_at"`
}

// BindStreamToCamera creates a binding between a stream and a camera.
func (d *DB) BindStreamToCamera(ctx context.Context, streamID, cameraID string) error {
	defer d.LockRelayStream(streamID)()
	tx, err := d.beginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := claimStreamBinding(ctx, tx, streamID, cameraID); err != nil {
		return err
	}
	return tx.Commit()
}

// UnbindStreamFromCamera removes the binding between a stream and a camera.
func (d *DB) UnbindStreamFromCamera(ctx context.Context, streamID string) error {
	res, err := d.execContext(ctx, `DELETE FROM stream_bindings WHERE stream_id = ?;`, streamID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// GetStreamBinding returns the binding for a given stream.
func (d *DB) GetStreamBinding(ctx context.Context, streamID string) (*StreamBinding, error) {
	var b StreamBinding
	err := d.queryRowContext(ctx,
		`SELECT stream_id, camera_id, created_at, binding_revision FROM stream_bindings WHERE stream_id = ?;`,
		streamID).Scan(&b.StreamID, &b.CameraID, &b.CreatedAt, &b.Revision)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &b, nil
}

// ListStreamBindings returns all stream-camera bindings.
func (d *DB) ListStreamBindings(ctx context.Context) ([]StreamBinding, error) {
	rows, err := d.queryContext(ctx,
		`SELECT stream_id, camera_id, created_at, binding_revision FROM stream_bindings ORDER BY created_at DESC;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []StreamBinding
	for rows.Next() {
		var b StreamBinding
		if err := rows.Scan(&b.StreamID, &b.CameraID, &b.CreatedAt, &b.Revision); err != nil {
			return nil, err
		}
		bindings = append(bindings, b)
	}
	return bindings, nil
}

// GetBindingByCameraID returns the binding for a given camera.
func (d *DB) GetBindingByCameraID(ctx context.Context, cameraID string) (*StreamBinding, error) {
	var b StreamBinding
	err := d.queryRowContext(ctx,
		`SELECT stream_id, camera_id, created_at, binding_revision FROM stream_bindings WHERE camera_id = ?;`,
		cameraID).Scan(&b.StreamID, &b.CameraID, &b.CreatedAt, &b.Revision)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &b, nil
}

// ReleaseOrphanBinding removes a legacy dangling row only if neither the
// observed owner nor its missing-camera status changed since lookup.
func (d *DB) ReleaseOrphanBinding(ctx context.Context, stream, id string) error {
	result, err := d.execContext(ctx, `DELETE FROM stream_bindings WHERE stream_id=? AND camera_id=?
 AND NOT EXISTS (SELECT 1 FROM cameras WHERE id=?)`, stream, id, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrCameraStreamBindingChanged
	}
	return nil
}
