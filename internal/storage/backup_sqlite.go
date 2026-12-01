package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

func (d *DB) backupSQLite(ctx context.Context, destPath string) error {
	file, err := os.CreateTemp(filepath.Dir(destPath), ".nvr-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if _, err := d.execContext(ctx, "VACUUM INTO ?", file.Name()); err != nil {
		return fmt.Errorf("snapshot SQLite database: %w", err)
	}
	if err := validateSQLiteSnapshot(ctx, file.Name()); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}

	// Reserve the final name without overwriting an earlier or concurrent
	// backup. The temporary snapshot and final name share the same filesystem.
	destination, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := destination.Close(); err != nil {
		os.Remove(destPath)
		return err
	}
	if err := os.Rename(file.Name(), destPath); err != nil {
		os.Remove(destPath)
		return err
	}
	return nil
}

func validateSQLiteSnapshot(ctx context.Context, path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("check SQLite snapshot: %w", err)
	}
	if result != "ok" {
		return errors.New("SQLite snapshot failed integrity check")
	}
	return nil
}
