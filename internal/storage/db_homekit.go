package storage

import (
	"context"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
)

// The payload includes HAP private keys. Keep it outside the public settings
// model and protect it with the same encryption key as camera credentials.
func (d *DB) ListHomeKitRecords(ctx context.Context) (map[string]string, error) {
	rows, err := d.queryContext(ctx, "SELECT id,payload FROM homekit_settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	key := config.GetEncryptionKey()
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		out[id], err = config.Decrypt(payload, key)
		if err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

func (d *DB) SaveHomeKitRecord(ctx context.Context, id, payload string) error {
	if key := config.GetEncryptionKey(); key != nil {
		encrypted, err := config.Encrypt(payload, key)
		if err != nil {
			return err
		}
		payload = encrypted
	}
	_, err := d.execContext(ctx, `INSERT INTO homekit_settings(id,payload) VALUES(?,?)
 ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`, id, payload)
	return err
}
