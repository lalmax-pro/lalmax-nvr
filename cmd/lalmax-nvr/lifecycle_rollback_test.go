package main

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/stretchr/testify/require"
)

func TestRunHTTPBindErrorReturnsAndClosesApp(t *testing.T) {
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	cfg.Server.Listen = listener.Addr().String()
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	require.ErrorContains(t, app.Run(t.Context()), "listen HTTP")
	require.ErrorContains(t, app.Run(t.Context()), "already running or stopped")
	require.NoError(t, app.Stop())
}

func TestRunCanceledParentDoesNotStartWorkers(t *testing.T) {
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, app.Run(ctx))
	require.Nil(t, app.startCtx)
	require.NoError(t, app.Stop())
}

func TestGBRuntimeKeepsLastGoodConfigAfterCandidateFailure(t *testing.T) {
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Stop()) })
	enabled := true
	old := config.GB28181Config{
		Enabled: &enabled, Host: "127.0.0.1", Port: freeTCPPort(t),
		ID: "34020000002000000001", Password: "test", MediaIP: "127.0.0.1",
		WHEPOnDemandEnabled: true,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, app.RestartGB28181(ctx, &old))
	held, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer held.Close()
	candidate := old.Clone()
	candidate.Port = held.Addr().(*net.TCPAddr).Port
	require.ErrorContains(t, app.RestartGB28181(ctx, &candidate), "start GB28181 listeners")
	require.NotNil(t, app.CurrentGB28181Server())
	require.Equal(t, old.Port, app.CurrentGB28181Server().GetConfig().Port)
	require.True(t, app.gbApplied.WHEPOnDemandEnabled)
}

func TestConstructionRollbackReleasesAlreadyBoundGBPort(t *testing.T) {
	cfg, path := testConfig(t)
	useHTTPMedia(cfg)
	enabled := true
	port := freeTCPPort(t)
	cfg.GB28181 = config.GB28181Config{
		Enabled: &enabled, Host: "127.0.0.1", Port: port,
		ID: "34020000002000000001", Password: "test", MediaIP: "127.0.0.1",
	}
	cfg.Cleanup.CheckInterval = "invalid-test-duration"
	app, err := NewApp(cfg, path)
	require.ErrorContains(t, err, "cleanup:")
	require.Nil(t, app)
	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.GB28181.Host, strconv.Itoa(port)))
	require.NoError(t, err, "construction failure must release an earlier listener")
	require.NoError(t, listener.Close())
}
