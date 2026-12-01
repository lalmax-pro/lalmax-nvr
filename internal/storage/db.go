package storage

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

var logger = slog.Default().With("component", "storage")

// escapeLike escapes LIKE special characters (% and _) with backslash.
// This prevents SQL injection via LIKE wildcards while allowing literal searches.
// Must be used with ESCAPE '\\' clause in the SQL query.
func escapeLike(input string) string {
	escaped := strings.ReplaceAll(input, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "%", "\\%")
	escaped = strings.ReplaceAll(escaped, "_", "\\_")
	return escaped
}

type DB struct {
	path         string
	driver       DatabaseDriver
	db           *sql.DB
	dbMu         sync.RWMutex
	retired      []*sql.DB
	notifyEvent  func(model.Event)
	notifyEventM sync.Mutex
	recCache     recordingsQueryCache
}

// DB returns the underlying *sql.DB for advanced queries.
func (d *DB) DB() *sql.DB {
	d.dbMu.RLock()
	defer d.dbMu.RUnlock()
	return d.db
}

// Ping reports whether the configured database is reachable.
func (d *DB) Ping(ctx context.Context) error {
	d.dbMu.RLock()
	defer d.dbMu.RUnlock()
	return d.db.PingContext(ctx)
}

func (d *DB) SetEventNotifier(fn func(model.Event)) {
	d.notifyEventM.Lock()
	d.notifyEvent = fn
	d.notifyEventM.Unlock()
}

func (d *DB) NotifyEvent(event model.Event) {
	d.notifyEventM.Lock()
	fn := d.notifyEvent
	d.notifyEventM.Unlock()
	if fn != nil {
		fn(event)
	}
}

func New(dbPath string) (*DB, error) {
	return Open(context.Background(), DatabaseOptions{Driver: DriverSQLite, DSN: dbPath})
}

// DatabaseDriver identifies a database/sql driver supported by the storage
// connection layer. Schema and query support is enabled per driver separately.
type DatabaseDriver string

const (
	DriverSQLite   DatabaseDriver = "sqlite"
	DriverPostgres DatabaseDriver = "postgres"
	DriverMySQL    DatabaseDriver = "mysql"
)

// DatabaseOptions configures a database/sql connection. DSN syntax follows the
// selected driver's standard format.
type DatabaseOptions struct {
	Driver          DatabaseDriver
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
}

// Open creates a pooled database connection and verifies it is reachable.
// New remains the SQLite convenience constructor for existing callers.
func Open(ctx context.Context, options DatabaseOptions) (*DB, error) {
	driver := options.Driver
	if driver == "" {
		driver = DriverSQLite
	}
	if strings.TrimSpace(options.DSN) == "" {
		return nil, fmt.Errorf("storage: %s DSN must not be empty", driver)
	}
	var sqlDriver string
	dsn := options.DSN
	switch driver {
	case DriverSQLite:
		sqlDriver = "sqlite"
		dsn = sqliteDSN(dsn)
	case DriverPostgres:
		sqlDriver = "pgx"
	case DriverMySQL:
		sqlDriver = "mysql"
	default:
		return nil, fmt.Errorf("storage: unsupported database driver %q", driver)
	}
	db, err := sql.Open(sqlDriver, dsn)
	if err != nil {
		return nil, err
	}
	if options.MaxOpenConns > 0 {
		db.SetMaxOpenConns(options.MaxOpenConns)
	}
	if options.MaxIdleConns > 0 {
		db.SetMaxIdleConns(options.MaxIdleConns)
	}
	if options.ConnMaxLifetime > 0 {
		db.SetConnMaxLifetime(options.ConnMaxLifetime)
	}
	if driver == DriverSQLite {
		if err := applySQLiteConnectionSettings(db); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: connect to %s: %w", driver, err)
	}
	return &DB{path: options.DSN, driver: driver, db: db, recCache: newRecordingsQueryCache()}, nil
}

func sqliteDSN(path string) string {
	dsn := path
	// PRAGMAs are connection-local. database/sql may open more connections
	// after startup, so let the driver initialize every connection in the pool.
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	for _, pragma := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "cache_size(-2000)"} {
		dsn += separator + "_pragma=" + url.QueryEscape(pragma)
		separator = "&"
	}
	return dsn
}

func applySQLiteConnectionSettings(db *sql.DB) error {
	for _, pragma := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "cache_size(-2000)"} {
		if _, err := db.Exec("PRAGMA " + pragmaName(pragma) + ";"); err != nil {
			return err
		}
	}
	return nil
}

func pragmaName(value string) string {
	if i := strings.IndexByte(value, '('); i >= 0 {
		return value[:i] + "=" + strings.TrimSuffix(value[i+1:], ")")
	}
	return value
}

func (d *DB) Init(ctx context.Context) error {
	if err := d.checkSQLiteSchema(ctx); err != nil {
		return err
	}
	// create tables if not exist
	camSQL := `CREATE TABLE IF NOT EXISTS cameras (
        id TEXT PRIMARY KEY,
        name TEXT NOT NULL,
        protocol TEXT NOT NULL,
        encoding TEXT NOT NULL DEFAULT '',
        rtsp_transport TEXT NOT NULL DEFAULT 'tcp',
        url TEXT NOT NULL,
        username TEXT DEFAULT '',
        password TEXT DEFAULT '',
        enabled INTEGER DEFAULT 1,
        description TEXT DEFAULT '',
        location TEXT DEFAULT '',
        brand TEXT DEFAULT '',
        model TEXT DEFAULT '',
        serial_number TEXT DEFAULT '',
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );`
	recSQL := `CREATE TABLE IF NOT EXISTS recordings (
        id TEXT PRIMARY KEY,
        camera_id TEXT NOT NULL,
        file_path TEXT NOT NULL,
        format TEXT NOT NULL,
        started_at DATETIME NOT NULL,
        ended_at DATETIME,
        duration REAL,
        file_size INTEGER DEFAULT 0,
        frame_count INTEGER DEFAULT 0,
        merged INTEGER DEFAULT 0,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        FOREIGN KEY (camera_id) REFERENCES cameras(id)
    );`
	if _, err := d.execContext(ctx, camSQL); err != nil {
		return err
	}
	if _, err := d.execContext(ctx, recSQL); err != nil {
		return err
	}
	// GB28181 tables
	if err := d.createGB28181Tables(ctx); err != nil {
		return err
	}
	// GB28181 platform tables
	if err := d.createPlatformTables(ctx); err != nil {
		return err
	}
	// GB28181 alarm table
	if err := d.createAlarmTable(ctx); err != nil {
		return err
	}
	// GB28181 download table
	if err := d.createDownloadTable(ctx); err != nil {
		return err
	}
	// Device group tables
	if err := d.createGroupTables(ctx); err != nil {
		return err
	}
	// GB28181 行政区划 / 业务分组 目录表
	if err := d.createGBRegionTables(ctx); err != nil {
		return err
	}
	if err := d.createGBGroupTables(ctx); err != nil {
		return err
	}
	if err := d.createAITables(ctx); err != nil {
		return err
	}
	if err := d.createVoIPCallTable(ctx); err != nil {
		return err
	}
	if err := d.createHomeAssistantTable(ctx); err != nil {
		return err
	}
	if err := d.createTranscodeTable(ctx); err != nil {
		return err
	}
	if err := d.createSFUBridgeOutputsTable(ctx); err != nil {
		return err
	}
	// indices
	idx1 := `CREATE INDEX IF NOT EXISTS idx_recordings_camera ON recordings(camera_id);`
	idx2 := `CREATE INDEX IF NOT EXISTS idx_recordings_time ON recordings(started_at);`
	// idx3 created after migration (merged column may not exist in older DBs)
	if _, err := d.execContext(ctx, idx1); err != nil {
		return err
	}
	if _, err := d.execContext(ctx, idx2); err != nil {
		return err
	}
	// schema metadata
	metaSQL := `CREATE TABLE IF NOT EXISTS schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`
	if _, err := d.execContext(ctx, metaSQL); err != nil {
		return err
	}
	if _, err := d.execContext(ctx, "INSERT OR IGNORE INTO schema_meta (key, value) VALUES ('schema_version', '2');"); err != nil {
		return fmt.Errorf("initialize database schema version: %w", err)
	}
	var version string
	if err := d.queryRowContext(ctx, "SELECT value FROM schema_meta WHERE key='schema_version'").Scan(&version); err != nil {
		return fmt.Errorf("read database schema version: %w", err)
	}
	if err := d.migrateLegacyRecordingSchema(ctx, version); err != nil {
		return err
	}
	if err := d.migrateColumns(ctx, "cameras",
		columnMigration{name: "merge_enabled", definition: "INTEGER"},
		columnMigration{name: "merge_check_interval", definition: "TEXT"},
		columnMigration{name: "merge_window_size", definition: "TEXT"},
		columnMigration{name: "merge_batch_limit", definition: "INTEGER"},
		columnMigration{name: "merge_min_segment_age", definition: "TEXT"},
		columnMigration{name: "merge_min_segments_to_merge", definition: "INTEGER"},
		columnMigration{name: "onvif_endpoint", definition: "TEXT DEFAULT ''"},
		columnMigration{name: "profile_token", definition: "TEXT DEFAULT ''"},
		columnMigration{name: "stream_encoding", definition: "TEXT DEFAULT ''"},
		columnMigration{name: "archived", definition: "INTEGER DEFAULT 0"},
		columnMigration{name: "archived_at", definition: "DATETIME DEFAULT NULL"},
		columnMigration{name: "archive_retention_days", definition: "INTEGER DEFAULT 0"},
		columnMigration{name: "encoding", definition: "TEXT NOT NULL DEFAULT ''"},
		columnMigration{name: "rtsp_transport", definition: "TEXT NOT NULL DEFAULT 'tcp'"},
		columnMigration{name: "extras_json", definition: "TEXT DEFAULT ''"},
		columnMigration{name: "profile_name", definition: "TEXT DEFAULT ''"},
	); err != nil {
		return err
	}
	if err := d.migrateColumns(ctx, "recordings",
		columnMigration{name: "archived", definition: "INTEGER DEFAULT 0"},
		columnMigration{name: "merge_status", definition: "TEXT NOT NULL DEFAULT 'pending'",
			backfill: backfillRecordingMergeStatus},
		columnMigration{name: "reconnected_at", definition: "DATETIME"},
		columnMigration{name: "gap_reason", definition: "TEXT DEFAULT ''"},
		columnMigration{name: "locked", definition: "INTEGER NOT NULL DEFAULT 0"},
		columnMigration{name: "stream_id", definition: "TEXT NOT NULL DEFAULT ''",
			backfill: backfillRecordingStreamID},
	); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_recordings_merged ON recordings(merged)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_cameras_archived ON cameras(archived)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_recordings_archived ON recordings(archived)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_recordings_merge_status ON recordings(merge_status)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_recordings_stream_time ON recordings(stream_id, started_at)")
	if d.driver == DriverSQLite {
		if err := d.repairLegacyRecordingBackfills(ctx); err != nil {
			return err
		}
	}

	// Migration v8 → v9: feature_flags table for protocol toggles
	featSQL := `CREATE TABLE IF NOT EXISTS feature_flags (
		key TEXT PRIMARY KEY,
		value BOOLEAN NOT NULL DEFAULT FALSE,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);`
	if _, err := d.execContext(ctx, featSQL); err != nil {
		return err
	}
	// Insert default protocol toggles if they don't exist
	_, _ = d.execContext(ctx, `INSERT OR IGNORE INTO feature_flags (key, value) VALUES
		('protocol.xiaomi', TRUE),
		('protocol.rtsp', TRUE),
		('protocol.http', TRUE),
		('protocol.onvif', TRUE);`)
	// Migration v8 → v9: compound index for ListRecordings query pattern
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_recordings_camera_time ON recordings(camera_id, started_at, ended_at, archived)")

	// Migration v9 → v10: camera_health_events table
	healthSQL := `CREATE TABLE IF NOT EXISTS camera_health_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		camera_id TEXT NOT NULL,
		event_type TEXT NOT NULL,
		status TEXT NOT NULL,
		message TEXT DEFAULT '',
		metadata TEXT DEFAULT '{}',
		created_at TEXT DEFAULT (strftime('%Y-%m-%d %H:%M:%f', 'now'))
	);`
	if _, err := d.execContext(ctx, healthSQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_health_events_camera_id ON camera_health_events(camera_id)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_health_events_created_at ON camera_health_events(created_at)")

	// Normalize legacy combined protocol and encoding values.
	if err := d.migrateEncodings(ctx); err != nil {
		return err
	}

	// Migration v14 → v15: stream_bindings table for stream-camera binding
	streamBindingsSQL := `CREATE TABLE IF NOT EXISTS stream_bindings (
		stream_id TEXT NOT NULL,
		camera_id TEXT NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (stream_id),
		FOREIGN KEY (camera_id) REFERENCES cameras(id)
	);`
	if _, err := d.execContext(ctx, streamBindingsSQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_stream_bindings_camera ON stream_bindings(camera_id)")

	// Migration v16 → v17: stream_history and stream_bans tables
	streamHistorySQL := `CREATE TABLE IF NOT EXISTS stream_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		stream_id TEXT NOT NULL,
		app_name TEXT DEFAULT 'live',
		protocol TEXT DEFAULT '',
		remote_addr TEXT DEFAULT '',
		session_id TEXT DEFAULT '',
		started_at DATETIME NOT NULL,
		ended_at DATETIME,
		duration_sec REAL DEFAULT 0,
		bytes_read INTEGER DEFAULT 0,
		bytes_written INTEGER DEFAULT 0
	);`
	if _, err := d.execContext(ctx, streamHistorySQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_stream_history_stream ON stream_history(stream_id)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_stream_history_started ON stream_history(started_at)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_stream_history_session ON stream_history(session_id)")

	streamBansSQL := `CREATE TABLE IF NOT EXISTS stream_bans (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		stream_id TEXT NOT NULL UNIQUE,
		reason TEXT DEFAULT '',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		expires_at DATETIME
	);`
	if _, err := d.execContext(ctx, streamBansSQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_stream_bans_stream ON stream_bans(stream_id)")

	// Migration v18 → v19: unified NVR event center.
	eventsSQL := `CREATE TABLE IF NOT EXISTS events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		camera_id TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL,
		type TEXT NOT NULL,
		severity TEXT NOT NULL DEFAULT 'info',
		status TEXT NOT NULL DEFAULT 'open',
		message TEXT DEFAULT '',
		metadata TEXT DEFAULT '{}',
		recording_id TEXT DEFAULT '',
		snapshot_path TEXT DEFAULT '',
		started_at DATETIME NOT NULL,
		ended_at DATETIME,
		acknowledged_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);`
	if _, err := d.execContext(ctx, eventsSQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_events_camera_time ON events(camera_id, started_at DESC)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_events_source_type ON events(source, type)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_events_status ON events(status)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_events_recording ON events(recording_id)")

	// Migration v19 → v20: users table for RBAC
	if err := d.CreateUserTable(ctx); err != nil {
		return err
	}
	if err := d.InitUserPreferences(ctx); err != nil {
		return err
	}

	// Migration v20 → v21: platform events for cascade history
	if err := d.initPlatformEvents(); err != nil {
		return err
	}

	// Migration v23 → v24: relay_tasks table for relay push tasks
	relayTasksSQL := `CREATE TABLE IF NOT EXISTS relay_tasks (
		id TEXT PRIMARY KEY,
		stream_id TEXT NOT NULL,
		transcode_job_id TEXT NOT NULL DEFAULT '',
		target_url TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'stopped',
		error_msg TEXT DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		started_at DATETIME,
		stopped_at DATETIME
	);`
	if _, err := d.execContext(ctx, relayTasksSQL); err != nil {
		return err
	}
	if err := d.migrateRelayTranscodeJob(ctx); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_relay_tasks_stream ON relay_tasks(stream_id)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_relay_tasks_status ON relay_tasks(status)")

	// relay_task_stats table for historical statistics
	relayStatsSQL := `CREATE TABLE IF NOT EXISTS relay_task_stats (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id TEXT NOT NULL,
		timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		video_fps REAL DEFAULT 0,
		video_bitrate INTEGER DEFAULT 0,
		audio_fps REAL DEFAULT 0,
		audio_bitrate INTEGER DEFAULT 0,
		total_bytes INTEGER DEFAULT 0,
		FOREIGN KEY (task_id) REFERENCES relay_tasks(id) ON DELETE CASCADE
	);`
	if _, err := d.execContext(ctx, relayStatsSQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_relay_stats_task ON relay_task_stats(task_id)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_relay_stats_time ON relay_task_stats(timestamp)")

	// Migration v24 → v25: operation logs for user and system audit trails.
	operationLogsSQL := `CREATE TABLE IF NOT EXISTS operation_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER,
		username TEXT NOT NULL DEFAULT '',
		actor_type TEXT NOT NULL DEFAULT 'system',
		action TEXT NOT NULL,
		resource TEXT NOT NULL DEFAULT '',
		resource_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'success',
		message TEXT NOT NULL DEFAULT '',
		metadata TEXT NOT NULL DEFAULT '{}',
		ip_address TEXT NOT NULL DEFAULT '',
		user_agent TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);`
	if _, err := d.execContext(ctx, operationLogsSQL); err != nil {
		return err
	}
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_operation_logs_created_at ON operation_logs(created_at DESC)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_operation_logs_action ON operation_logs(action)")
	_, _ = d.execContext(ctx, "CREATE INDEX IF NOT EXISTS idx_operation_logs_username ON operation_logs(username)")

	linkageSQL := `CREATE TABLE IF NOT EXISTS alarm_rules (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		camera_id TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL DEFAULT '',
		event_type TEXT NOT NULL DEFAULT '',
		severity TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		action_target TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);`
	if _, err := d.execContext(ctx, linkageSQL); err != nil {
		return err
	}

	if err := d.migrateActivationIdentity(ctx); err != nil {
		return err
	}
	if err := d.migrateMergeRolling(ctx); err != nil {
		return err
	}
	// Migration v27 -> v28: stream-keyed recording plans.
	if err := d.migrateRecordingPlans(ctx); err != nil {
		return err
	}
	// Recording mode is owned by recording_plans; drop the legacy per-camera column.
	var recModeColExists int
	if d.driver == DriverSQLite {
		if err := d.queryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('cameras') WHERE name='recording_mode'`).Scan(&recModeColExists); err != nil {
			return err
		}
	}
	if recModeColExists > 0 {
		if _, err := d.execContext(ctx, `ALTER TABLE cameras DROP COLUMN recording_mode`); err != nil {
			return fmt.Errorf("drop legacy recording mode: %w", err)
		}
	}

	// Migration v28 -> v29: external push slots created from the stream page.
	createdStreamsSQL := `CREATE TABLE IF NOT EXISTS created_streams (
		stream_id TEXT PRIMARY KEY,
		name TEXT NOT NULL DEFAULT '',
		app_name TEXT NOT NULL DEFAULT 'live',
		input_mode TEXT NOT NULL DEFAULT 'push',
		source_url TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL
	);`
	if _, err := d.execContext(ctx, createdStreamsSQL); err != nil {
		return err
	}
	if err := d.migrateColumns(ctx, "created_streams",
		columnMigration{name: "input_mode", definition: "TEXT NOT NULL DEFAULT 'push'"},
		columnMigration{name: "source_url", definition: "TEXT NOT NULL DEFAULT ''"},
	); err != nil {
		return err
	}

	if err := d.migrateIPTV(ctx); err != nil {
		return err
	}
	if err := d.migrateEmby(ctx); err != nil {
		return err
	}
	if err := d.migrateTraceSpans(ctx); err != nil {
		return err
	}

	// Migration v30 → v31: persist why a stream-history session went offline.
	if err := d.migrateColumns(ctx, "stream_history",
		columnMigration{name: "offline_reason", definition: "TEXT NOT NULL DEFAULT ''"},
		columnMigration{name: "offline_detail", definition: "TEXT NOT NULL DEFAULT ''"},
		columnMigration{name: "media_started_at", definition: "DATETIME"},
		columnMigration{name: "media_ended_at", definition: "DATETIME"},
	); err != nil {
		return err
	}
	// Existing ended sessions predate reason tracking; label them honestly.
	if _, err := d.execContext(ctx, `UPDATE stream_history SET offline_reason='unknown' WHERE ended_at IS NOT NULL AND offline_reason=''`); err != nil {
		return err
	}
	// The former hook + SSE double subscription left duplicate open rows. Keep
	// the earliest active row per stream/session without deleting completed history.
	if _, err := d.execContext(ctx, `DELETE FROM stream_history
		WHERE ended_at IS NULL AND session_id <> '' AND id NOT IN (
			SELECT id FROM (SELECT MIN(id) AS id FROM stream_history WHERE ended_at IS NULL AND session_id <> '' GROUP BY stream_id, session_id, protocol) AS retained_sessions
		)`); err != nil {
		return err
	}

	// Migration v31 → v32: internal customize publishers for IPTV and Emby are
	// already represented by their user-visible HLS_PULL sessions. Remove the
	// duplicate implementation-detail rows from the API-backed history table.
	if _, err := d.execContext(ctx, `DELETE FROM stream_history
		WHERE lower(protocol) = 'customize'
		AND (lower(substr(stream_id, 1, 5)) = 'iptv_' OR lower(substr(stream_id, 1, 5)) = 'emby_')`); err != nil {
		return err
	}

	if d.driver == DriverSQLite {
		if err := d.checkUpdateSchemaTables(ctx); err != nil {
			return err
		}
	}
	_, err := d.execContext(ctx, "UPDATE schema_meta SET value=? WHERE key='schema_version'", strconv.Itoa(CurrentSchemaVersion))
	return err
}
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	d.dbMu.Lock()
	defer d.dbMu.Unlock()
	var firstErr error
	if d.db != nil {
		firstErr = d.db.Close()
	}
	for _, retired := range d.retired {
		if err := retired.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	d.retired = nil
	return firstErr
}

func (d *DB) migrateEncodings(ctx context.Context) error {
	rows, err := d.queryContext(ctx, "SELECT id, protocol FROM cameras WHERE encoding = ''")
	if err != nil {
		return err
	}
	defer rows.Close()

	type encodingUpdate struct {
		id, protocol, encoding string
		protocolChanged        bool
	}
	var updates []encodingUpdate
	for rows.Next() {
		var id, protocol string
		if err := rows.Scan(&id, &protocol); err != nil {
			return err
		}
		proto, enc, err := model.ParseLegacyProtocol(protocol)
		if err == nil && (proto != protocol || enc != "") {
			updates = append(updates, encodingUpdate{id, proto, enc, proto != protocol})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, update := range updates {
		if update.protocolChanged {
			_, err = d.execContext(ctx, "UPDATE cameras SET protocol = ?, encoding = ? WHERE id = ?",
				update.protocol, update.encoding, update.id)
		} else {
			_, err = d.execContext(ctx, "UPDATE cameras SET encoding = ? WHERE id = ?", update.encoding, update.id)
		}
		if err != nil {
			return fmt.Errorf("normalize legacy camera encoding: %w", err)
		}
	}
	return nil
}

// Backup creates a backup of the database using VACUUM INTO.
func (d *DB) Backup(ctx context.Context, destPath string) error {
	if d.driver != DriverSQLite {
		return d.backupAsSQLite(ctx, destPath)
	}
	return d.backupSQLite(ctx, destPath)
}

// sqliteTimeFormat is the format used to store timestamps in SQLite.
// Uses UTC without timezone suffix, compatible with SQLite's datetime() for string comparison.
const sqliteTimeFormat = "2006-01-02 15:04:05.999999999"

// timeToDB converts time.Time to a SQLite-compatible string value.
// Returns nil for zero time (which SQLite stores as NULL).
func timeToDB(t time.Time) interface{} {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(sqliteTimeFormat)
}

// formatTime formats a time.Time as a SQLite-compatible UTC string.
// Returns empty string for zero time.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(sqliteTimeFormat)
}

// parseTime parses a SQLite timestamp string back into time.Time (UTC).
// Supports multiple formats for backward compatibility with legacy data.
func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	// Canonical format (our new format)
	if t, err := time.Parse(sqliteTimeFormat, s); err == nil {
		return t, nil
	}
	// Without fractional seconds (SQLite CURRENT_TIMESTAMP)
	if t, err := time.Parse("2006-01-02 15:04:05", s); err == nil {
		return t, nil
	}
	// RFC3339 variants
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	// Legacy Go time.Time.String() format with monotonic clock:
	// "2006-01-02 15:04:05.999999999 -0700 MST m=+123.456"
	cleaned := s
	if idx := strings.Index(cleaned, " m=+"); idx != -1 {
		cleaned = cleaned[:idx]
	}
	// Strip timezone name (e.g., "CST") after offset: "+0800 CST" → "+0800"
	fields := strings.Fields(cleaned)
	if len(fields) >= 4 && len(fields[2]) == 5 && (fields[2][0] == '+' || fields[2][0] == '-') {
		cleaned = fields[0] + " " + fields[1] + " " + fields[2]
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999 -0700",
		"2006-01-02 15:04:05 -0700",
	} {
		if t, err := time.Parse(layout, cleaned); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse time: %q", s)
}

// scanTime converts a sql.NullString to time.Time using parseTime.
// Returns zero time for NULL or empty values.
func scanTime(ns sql.NullString) time.Time {
	if !ns.Valid || ns.String == "" {
		return time.Time{}
	}
	t, err := parseTime(ns.String)
	if err != nil {
		logger.Warn("scanTime: failed to parse time string", "value", ns.String, "error", err)
		return time.Time{}
	}
	return t
}

// Nullable helper functions for per-camera merge config.

func nullBoolToPtr(v sql.NullBool) *bool {
	if !v.Valid {
		return nil
	}
	b := v.Bool
	return &b
}

func nullStringToPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func nullInt64ToPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	i := int(v.Int64)
	return &i
}

func ptrToNullBool(v *bool) sql.NullBool {
	if v == nil {
		return sql.NullBool{}
	}
	return sql.NullBool{Valid: true, Bool: *v}
}

func ptrToNullString(v *string) sql.NullString {
	if v == nil {
		return sql.NullString{}
	}
	return sql.NullString{Valid: true, String: *v}
}

func ptrToNullInt64(v *int) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Valid: true, Int64: int64(*v)}
}
