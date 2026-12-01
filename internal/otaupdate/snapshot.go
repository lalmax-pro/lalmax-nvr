package otaupdate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"
)

const (
	databaseName     = "lalmax-nvr.db"
	databaseBackup   = "source.sqlite"
	trialBackup      = "trial.sqlite"
	maxConfigBytes   = 32 << 20
	maxDatabaseBytes = 1 << 43
)

type backupFile struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Present  bool      `json:"present"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256,omitempty"`
	Owner    ownership `json:"owner"`
	Required bool      `json:"required"`
}

func (u *Updater) sourceFiles(instance Instance) ([]backupFile, int, error) {
	if instance.DataDir != u.paths.DataDir || instance.Database != "sqlite" || instance.Media != "embedded" {
		return nil, 0, errors.New("the running instance differs from the configured SQLite and embedded media deployment")
	}
	marker := u.paths.Config + ".target"
	data, err := readSmallFile(marker, 4096)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, 0, fmt.Errorf("read configuration redirect: %w", err)
	}
	effective := u.paths.Config
	if target := strings.TrimSpace(string(data)); target != "" {
		if target != filepath.Join(u.paths.DataDir, "lalmax-nvr.yaml") {
			return nil, 0, errors.New("configuration redirects outside the supported data root")
		}
		effective = target
	}
	if instance.Config != effective {
		return nil, 0, errors.New("running NVR configuration path does not match the configured instance")
	}
	cleanupThreshold, err := u.validateSourceConfig(effective, instance.MediaConfig)
	if err != nil {
		return nil, 0, err
	}
	files, err := u.snapshotLayout(instance)
	return files, cleanupThreshold, err
}

// Check the effective on-disk configuration independently of the earlier
// process probe. A write already admitted before maintenance may have changed
// the next startup's database or media engine before graceful shutdown.
func (u *Updater) validateSourceConfig(path, expectedMediaConfig string) (int, error) {
	data, err := readSmallFile(path, maxConfigBytes)
	if err != nil {
		return 0, fmt.Errorf("read effective NVR configuration for update: %w", err)
	}
	var cfg struct {
		Storage struct {
			Root   string `yaml:"root_dir"`
			Driver string `yaml:"database_driver"`
			DSN    string `yaml:"database_dsn"`
		} `yaml:"storage"`
		Media struct {
			Mode   string `yaml:"mode"`
			Config string `yaml:"lalmax_config_path"`
		} `yaml:"media"`
		Cleanup struct {
			DiskThresholdPercent int `yaml:"disk_threshold_percent"`
		} `yaml:"cleanup"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		// YAML parser errors can quote key or credential values.
		return 0, errors.New("effective NVR configuration could not be decoded for update")
	}
	if strings.TrimSpace(cfg.Storage.Root) == "" {
		cfg.Storage.Root = "/var/lib/lalmax-nvr"
	}
	if cfg.Storage.Root != u.paths.DataDir || (cfg.Storage.Driver != "" && cfg.Storage.Driver != "sqlite") ||
		cfg.Storage.DSN != "" {
		return 0, errors.New("effective NVR configuration does not use the managed local SQLite database")
	}
	if strings.TrimSpace(cfg.Media.Config) == "" {
		cfg.Media.Config = filepath.Join(u.paths.DataDir, "config", "lalmax.conf.json")
	}
	if (strings.TrimSpace(cfg.Media.Mode) != "" && cfg.Media.Mode != "embedded") || cfg.Media.Config != expectedMediaConfig {
		return 0, errors.New("effective NVR configuration does not use the managed embedded media engine")
	}
	return cfg.Cleanup.DiskThresholdPercent, nil
}

func (u *Updater) snapshotLayout(instance Instance) ([]backupFile, error) {
	effective := instance.Config
	if effective != u.paths.Config && effective != filepath.Join(u.paths.DataDir, "lalmax-nvr.yaml") {
		return nil, errors.New("snapshot uses an unrecognized NVR configuration path")
	}
	media := u.paths.MediaConfig
	if media == "" {
		media = filepath.Join(u.paths.DataDir, "config", "lalmax.conf.json")
	}
	if instance.MediaConfig != media || instance.EncryptionKey != u.paths.EncryptionKey {
		return nil, errors.New("running media configuration or encryption key path differs from updater configuration")
	}
	files := []backupFile{
		{Name: "config", Path: u.paths.Config, Required: effective == u.paths.Config},
		{Name: "config.target", Path: u.paths.Config + ".target"},
		{Name: "config.encryption-key", Path: effective + ".encryption-key"},
		{Name: "media-config", Path: media},
		{Name: databaseBackup, Path: filepath.Join(u.paths.DataDir, databaseName), Required: true},
	}
	if effective != u.paths.Config {
		files = append(files, backupFile{Name: "effective-config", Path: effective, Required: true})
	}
	if instance.EncryptionKey != "" && instance.EncryptionKey != effective+".encryption-key" {
		files = append(files, backupFile{Name: "external-key", Path: instance.EncryptionKey, Required: true})
	}
	seen := make(map[string]bool)
	for _, file := range files {
		if seen[file.Path] || !canonicalPath(file.Path) {
			return nil, errors.New("multiple updater data files resolve to the same or invalid path")
		}
		seen[file.Path] = true
		if err := checkDirectory(filepath.Dir(file.Path), false); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func inspectBackupFile(record *backupFile) error {
	file, err := openRegular(record.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !record.Required {
			record.Present = false
			return nil
		}
		return fmt.Errorf("open required update data %s: %w", record.Name, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	record.Present = true
	record.Size = info.Size()
	record.Owner, _, _, err = statMetadata(info)
	return err
}

func (u *Updater) snapshot(ctx context.Context, tx *transaction) ([]backupFile, error) {
	files, cleanupThreshold, err := u.sourceFiles(tx.Instance)
	if err != nil {
		return nil, err
	}
	dir := u.jobDir(tx.ID)
	target := backupFile{Name: newBinary, Path: filepath.Join(dir, newBinary), Required: true}
	if err := inspectBackupFile(&target); err != nil {
		return nil, err
	}
	// Graceful shutdown may have finalized recordings or flushed the database.
	if _, err := u.storagePreflight(files, uint64(target.Size), cleanupThreshold, true); err != nil {
		return nil, err
	}
	for i := range files {
		record := &files[i]
		if err := inspectBackupFile(record); err != nil {
			return nil, err
		}
		if !record.Present {
			continue
		}
		destination := filepath.Join(dir, record.Name)
		if record.Name == databaseBackup {
			if err := snapshotSQLite(ctx, record.Path, destination, tx.Source.Schema); err != nil {
				return nil, err
			}
			record.SHA256, err = copyChecked(ctx, destination, "", maxDatabaseBytes, "", ownership{})
		} else {
			record.SHA256, err = copyChecked(ctx, record.Path, destination, maxConfigBytes, "", privateOwner())
		}
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", record.Name, err)
		}
		if record.Path == tx.Instance.Config {
			threshold, err := u.validateSourceConfig(destination, tx.Instance.MediaConfig)
			if err != nil {
				return nil, err
			}
			if threshold != cleanupThreshold {
				return nil, errors.New("recording disk cleanup threshold changed during the snapshot")
			}
		}
	}
	return files, syncDirectory(dir)
}

func privateOwner() ownership {
	return ownership{UID: -1, GID: -1, Mode: privateFile}
}

// Copying the frozen main database and its transaction sidecars into private
// storage gives SQLite all committed pages without opening an app-owned
// filename as root. SQLite then recovers/checkpoints the private copy and
// produces the actual independently validated snapshot with VACUUM INTO.
func snapshotSQLite(ctx context.Context, source, destination string, schema int) error {
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".sqlite-capture-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	frozen := filepath.Join(dir, databaseName)
	if _, err := copyChecked(ctx, source, frozen, maxDatabaseBytes, "", privateOwner()); err != nil {
		return fmt.Errorf("freeze SQLite database: %w", err)
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		_, err := copyChecked(ctx, source+suffix, frozen+suffix, maxDatabaseBytes, "", privateOwner())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("freeze SQLite transaction sidecar: %w", err)
		}
	}
	conn, err := openSQLite(frozen, "rw")
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := verifySchema(ctx, conn, schema); err != nil {
		return err
	}
	output := filepath.Join(dir, "vacuum.sqlite")
	if _, err := conn.ExecContext(ctx, "VACUUM INTO ?", output); err != nil {
		return fmt.Errorf("make consistent SQLite snapshot: %w", err)
	}
	if err := validateSnapshot(ctx, output, schema); err != nil {
		return err
	}
	_, err = copyChecked(ctx, output, destination, maxDatabaseBytes, "", privateOwner())
	return err
}

func openSQLite(path, mode string) (*sql.DB, error) {
	query := url.Values{"mode": {mode}, "_pragma": {"trusted_schema(OFF)", "busy_timeout(5000)"}}
	uri := &url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	return conn, nil
}

func verifySchema(ctx context.Context, conn *sql.DB, schema int) error {
	var actual string
	if err := conn.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key='schema_version'").Scan(&actual); err != nil {
		return fmt.Errorf("read SQLite snapshot schema: %w", err)
	}
	if schema < 1 || actual != strconv.Itoa(schema) {
		return errors.New("SQLite snapshot schema differs from the running instance")
	}
	return nil
}

func validateSnapshot(ctx context.Context, path string, schema int) error {
	conn, err := openSQLite(path, "ro")
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := verifySchema(ctx, conn, schema); err != nil {
		return err
	}
	var integrity string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&integrity); err != nil {
		return fmt.Errorf("check SQLite snapshot integrity: %w", err)
	}
	if integrity != "ok" {
		return errors.New("SQLite snapshot failed integrity check")
	}
	return nil
}

func (u *Updater) restoreSnapshot(ctx context.Context, tx *transaction) error {
	dir := u.jobDir(tx.ID)
	if err := checkDirectory(dir, true); err != nil {
		return err
	}
	expected, err := u.snapshotLayout(tx.Instance)
	if err != nil {
		return err
	}
	if len(expected) != len(tx.Snapshot) {
		return errors.New("unexpected recovery backup entries")
	}
	// Check every durable backup before changing original files.
	for i, record := range tx.Snapshot {
		if record.Name != expected[i].Name || record.Path != expected[i].Path || expected[i].Required && !record.Present {
			return errors.New("recovery backup does not match the local deployment")
		}
		if record.Present {
			if !digestPattern.MatchString(record.SHA256) || filepath.Base(record.Name) != record.Name {
				return errors.New("invalid recovery backup metadata")
			}
			limit := int64(maxConfigBytes)
			if record.Name == databaseBackup {
				limit = maxDatabaseBytes
			}
			if _, err := copyChecked(ctx, filepath.Join(dir, record.Name), "", limit, record.SHA256, ownership{}); err != nil {
				return fmt.Errorf("check recovery backup %s: %w", record.Name, err)
			}
		}
	}

	originalDB := filepath.Join(dir, databaseBackup)
	if err := validateSnapshot(ctx, originalDB, tx.Source.Schema); err != nil {
		return err
	}
	restoreDB := originalDB
	trialDB := filepath.Join(dir, trialBackup)
	if _, err := os.Lstat(trialDB); err == nil {
		working := filepath.Join(dir, "restore.sqlite")
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if err := unlinkDurable(working + suffix); err != nil {
				return err
			}
		}
		if _, err := copyChecked(ctx, originalDB, working, maxDatabaseBytes, "", privateOwner()); err != nil {
			return err
		}
		recovered, err := reconcileTrialRecordings(ctx, trialDB, working, u.paths.DataDir, tx.TrialSince)
		if err == nil {
			err = validateSnapshot(ctx, working, tx.Source.Schema)
		}
		if err != nil {
			tx.Warning = "Trial recording index needs manual recovery from the retained database snapshot."
		} else {
			tx.Recovered = recovered
			restoreDB = working
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	for _, record := range tx.Snapshot {
		if err := u.restoreFile(ctx, record, dir, restoreDB); err != nil {
			return fmt.Errorf("restore update backup %s: %w", record.Name, err)
		}
	}
	return nil
}

func (u *Updater) restoreFile(ctx context.Context, record backupFile, backups, dbRestore string) error {
	parent, name := filepath.Dir(record.Path), filepath.Base(record.Path)
	if err := checkDirectory(parent, false); err != nil {
		return err
	}
	root, err := u.openRestoreParent(parent)
	if err != nil {
		return err
	}
	defer root.Close()
	if !record.Present {
		return unlinkAt(root, name)
	}
	source, limit, expected := filepath.Join(backups, record.Name), int64(maxConfigBytes), record.SHA256
	var retireSidecars func() error
	if record.Name == databaseBackup {
		// Keep the installed DB's sidecars until there is a complete,
		// synced replacement on the same filesystem. A failed copy should
		// leave the existing trial database and its committed pages intact.
		retireSidecars = func() error {
			for _, suffix := range []string{"-wal", "-shm", "-journal"} {
				if err := unlinkAt(root, name+suffix); err != nil {
					return err
				}
			}
			return nil
		}
		source, limit, expected = dbRestore, maxDatabaseBytes, ""
	}
	_, err = copyFile(ctx, source, limit, expected, func(write func(io.Writer) error) error {
		return atomicWriteAt(root, name, record.Owner, write, retireSidecars)
	})
	return err
}

func (u *Updater) openRestoreParent(parent string) (*os.Root, error) {
	if !pathContains(u.paths.DataDir, parent) || u.paths.DataDir == parent {
		return os.OpenRoot(parent)
	}
	dir, err := os.OpenRoot(u.paths.DataDir)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	relative, err := filepath.Rel(u.paths.DataDir, parent)
	if err != nil {
		return nil, err
	}
	return dir.OpenRoot(relative)
}
