package storage

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
)

func (d *DB) migrateActivationIdentity(ctx context.Context) error {
	if err := d.migrateColumns(ctx, "cameras",
		columnMigration{name: "activation_state", definition: "TEXT NOT NULL DEFAULT 'active'"},
		columnMigration{name: "stable_id", definition: "TEXT NOT NULL DEFAULT ''"},
	); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, `CREATE INDEX IF NOT EXISTS idx_cameras_stable_id ON cameras(stable_id)`)
	_, _ = d.execContext(ctx, `CREATE INDEX IF NOT EXISTS idx_cameras_serial_number ON cameras(serial_number)`)
	_, _ = d.execContext(ctx, `CREATE INDEX IF NOT EXISTS idx_cameras_onvif_endpoint ON cameras(onvif_endpoint)`)
	return nil
}

func (d *DB) migrateMergeRolling(ctx context.Context) error {
	return d.migrateColumns(ctx, "cameras",
		columnMigration{name: "merge_rolling_enabled", definition: "INTEGER"},
		columnMigration{name: "merge_rolling_debounce", definition: "TEXT"},
	)
}

// UpdateCameraActivation persists activation_state for a camera.
func (d *DB) UpdateCameraActivation(ctx context.Context, id, state string) error {
	if state == "" {
		state = config.ActivationActive
	}
	_, err := d.execContext(ctx, `UPDATE cameras SET activation_state=? WHERE id=?`, state, id)
	return err
}

// UpdateCameraStableID persists the ONVIF serial used for IP self-healing.
func (d *DB) UpdateCameraStableID(ctx context.Context, id, stableID string) error {
	_, err := d.execContext(ctx, `UPDATE cameras SET stable_id=? WHERE id=?`, stableID, id)
	return err
}

// FindCameraByEndpoint returns a camera (including archived) matching the ONVIF endpoint.
func (d *DB) FindCameraByEndpoint(ctx context.Context, endpoint string) (*CameraRow, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return nil, nil
	}
	return d.getCameraByQuery(ctx, `SELECT id FROM cameras WHERE onvif_endpoint = ? OR url = ? LIMIT 1`, endpoint, endpoint)
}

// FindCameraBySerial returns a camera (including archived) matching serial_number or stable_id.
func (d *DB) FindCameraBySerial(ctx context.Context, serial string) (*CameraRow, error) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return nil, nil
	}
	return d.getCameraByQuery(ctx, `SELECT id FROM cameras WHERE serial_number = ? OR stable_id = ? LIMIT 1`, serial, serial)
}

func (d *DB) getCameraByQuery(ctx context.Context, query string, args ...any) (*CameraRow, error) {
	var id string
	err := d.queryRowContext(ctx, query, args...).Scan(&id)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return d.GetCamera(ctx, id)
}
