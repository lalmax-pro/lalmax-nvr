package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestDatabaseMigrationSettingsDoNotReturnDSN(t *testing.T) {
	cfg := &config.Config{Storage: config.StorageConfig{MigrationTarget: &config.DatabaseTargetConfig{
		Driver: "mysql",
		DSN:    "nvr:do-not-return@tcp(127.0.0.1:53306)/nvr",
	}}}
	h := &Handler{config: cfg}
	response := httptest.NewRecorder()
	h.handleGetDatabaseMigrationSettings(response, httptest.NewRequest("GET", "/api/settings/database-migration", nil))
	require.Equal(t, 200, response.Code)
	require.NotContains(t, response.Body.String(), "do-not-return")
	require.Contains(t, response.Body.String(), `"target_configured":true`)
	require.Contains(t, response.Body.String(), `"migration_available":true`)
	require.Contains(t, response.Body.String(), `"active_driver":"sqlite"`)
}

func TestRunDatabaseMigrationRequiresConfiguredTarget(t *testing.T) {
	h := &Handler{config: &config.Config{}}
	response := httptest.NewRecorder()
	h.handleRunDatabaseMigration(response, httptest.NewRequest("POST", "/api/settings/database-migration/run", nil))
	require.Equal(t, 400, response.Code)
}

type databaseMigrationGuardStore struct {
	storage.APIRepository
	migrate func() (storage.MigrationSummary, error)
}

func (s databaseMigrationGuardStore) MigrateTo(context.Context, storage.DatabaseDriver, string, func() error) (storage.MigrationSummary, error) {
	return s.migrate()
}

func TestRunDatabaseMigrationUsesMaintenanceAdmission(t *testing.T) {
	for _, tc := range []struct {
		name        string
		admit       bool
		migrationOK bool
		wantStatus  int
	}{
		{name: "blocked", wantStatus: http.StatusConflict},
		{name: "failed", admit: true, wantStatus: http.StatusConflict},
		{name: "completed", admit: true, migrationOK: true, wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Storage: config.StorageConfig{MigrationTarget: &config.DatabaseTargetConfig{
				Driver: "postgres", DSN: "test-dsn",
			}}}
			var admitted, called bool
			var outcomes []bool
			h := &Handler{config: cfg, db: databaseMigrationGuardStore{migrate: func() (storage.MigrationSummary, error) {
				require.True(t, admitted)
				called = true
				if !tc.migrationOK {
					return storage.MigrationSummary{}, errors.New("migration failed")
				}
				return storage.MigrationSummary{DestinationDriver: storage.DriverPostgres}, nil
			}}}
			h.SetDatabaseMigrationGuard(func() (func(bool), error) {
				if !tc.admit {
					return nil, errors.New("database migration is unavailable during OTA maintenance")
				}
				admitted = true
				return func(ok bool) { outcomes = append(outcomes, ok) }, nil
			})
			response := httptest.NewRecorder()
			h.handleRunDatabaseMigration(response, httptest.NewRequest(http.MethodPost, "/api/settings/database-migration/run", nil))
			require.Equal(t, tc.wantStatus, response.Code)
			require.Equal(t, tc.admit, called)
			if tc.admit {
				require.Equal(t, []bool{tc.migrationOK}, outcomes)
			} else {
				require.Empty(t, outcomes)
				require.Contains(t, response.Body.String(), "OTA maintenance")
			}
		})
	}
}

func TestDatabaseMigrationTargetEndpointConnectsToDocker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		driver string
		env    string
	}{
		{name: "postgres", driver: "postgres", env: "LALMAX_TEST_POSTGRES_DSN"},
		{name: "mysql", driver: "mysql", env: "LALMAX_TEST_MYSQL_DSN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skipf("set %s to test the %s migration connection", tc.env, tc.name)
			}
			h := &Handler{config: &config.Config{}}
			body, err := json.Marshal(databaseMigrationTargetRequest{Driver: tc.driver, DSN: dsn})
			require.NoError(t, err)
			request := httptest.NewRequest("POST", "/api/settings/database-migration/test", bytes.NewReader(body))
			response := httptest.NewRecorder()
			h.handleTestDatabaseMigrationTarget(response, request)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), `"status":"connected"`)
		})
	}
}

func TestDatabaseMigrationTargetCanBeTestedAndSaved(t *testing.T) {
	cfg := &config.Config{}
	h := &Handler{config: cfg, configPath: filepath.Join(t.TempDir(), "config.yaml")}
	body, err := json.Marshal(databaseMigrationTargetRequest{Driver: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	request := httptest.NewRequest("POST", "/api/settings/database-migration/test", bytes.NewReader(body))
	response := httptest.NewRecorder()
	h.handleTestDatabaseMigrationTarget(response, request)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"status":"connected"`)

	request = httptest.NewRequest("PUT", "/api/settings/database-migration", bytes.NewReader(body))
	response = httptest.NewRecorder()
	h.handleUpdateDatabaseMigrationSettings(response, request)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Equal(t, "sqlite", cfg.Storage.MigrationTarget.Driver)
	require.Equal(t, ":memory:", cfg.Storage.MigrationTarget.DSN)
}
