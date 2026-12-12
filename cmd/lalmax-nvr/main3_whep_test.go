package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/adapter/streamhook"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	lalmaxserver "github.com/q191201771/lalmax/server"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

const (
	main3GBDeviceID  = "34020000002000000001"
	main3GBChannelID = "34020000001320000001"
)

// main3WHEPEvent builds the stream-not-found hook event for a WHEP stream.
func main3WHEPEvent(stream string) lalmaxserver.HookEvent {
	return lalmaxserver.HookEvent{
		Event:   lalmaxserver.HookEventStreamNotFound,
		Payload: []byte(`{"app":"live","stream":"` + stream + `","schema":"whep"}`),
	}
}

// TestMain3GBWHEPSIPIDValidation covers the numeric-only SIP identifier check.
func TestMain3GBWHEPSIPIDValidation(t *testing.T) {
	_, _, ok := gbplay.ParseChannelID("3402000000200000000a:" + main3GBChannelID)
	require.False(t, ok)
	_, _, ok = gbplay.ParseChannelID("short:" + main3GBChannelID)
	require.False(t, ok)
	_, _, ok = gbplay.ParseChannelID(main3GBDeviceID)
	require.False(t, ok)
	device, channel, ok := gbplay.ParseChannelID(main3GBDeviceID + ":" + main3GBChannelID)
	require.True(t, ok)
	require.Equal(t, main3GBDeviceID, device)
	require.Equal(t, main3GBChannelID, channel)
}

// TestMain3GBWHEPWithMissingDeviceStore covers the guards used when the SIP
// server has no device store.
func TestMain3GBWHEPWithMissingDeviceStore(t *testing.T) {
	app := &App{gb28181Svr: &gb28181.Server{}}
	require.False(t, testGBOnDemandEligible(app, main3GBDeviceID, main3GBChannelID))
	require.ErrorContains(t, testGBOnDemandStart(app, main3GBDeviceID, main3GBChannelID, "stream"), "device store unavailable")
}

// TestMain3GBWHEPOnlineDevice covers the eligibility and INVITE paths for an
// online device with a known channel.
func TestMain3GBWHEPOnlineDevice(t *testing.T) {
	cfg, cfgPath := main3HTTPConfig(t)
	enabled := true
	cfg.GB28181 = config.GB28181Config{
		Enabled:  &enabled,
		ID:       main3GBDeviceID,
		Password: "secret",
		MediaIP:  "127.0.0.1",
		Port:     freeTCPPort(t),
	}
	app, err := NewApp(cfg, cfgPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Stop()) })
	require.NotNil(t, app.gb28181Svr)

	store := app.gb28181Svr.GetDeviceStore()
	require.NotNil(t, store)
	device := &gb28181.Device{DeviceID: main3GBDeviceID, IsOnline: true}
	device.Channels.Store(main3GBChannelID, &gb28181.Channel{
		ChannelID: main3GBChannelID,
		Name:      "channel",
	})
	store.Store(main3GBDeviceID, device)

	require.True(t, testGBOnDemandEligible(app, main3GBDeviceID, main3GBChannelID))
	require.False(t, testGBOnDemandEligible(app, main3GBDeviceID, "34020000001320000099"))
	require.ErrorContains(t,
		testGBOnDemandStart(app, main3GBDeviceID, "34020000001320000099", "stream"),
		"unknown GB28181 channel")

	ctx := context.Background()
	id := gb28181.StreamID(main3GBDeviceID, main3GBChannelID)
	const alias = "camera-whep-alias"
	require.NoError(t, app.db.UpsertCamera(ctx, id, "bound", "gb28181", "h264", "rtsp://127.0.0.1/live/test", "", "", true, "", "", ""))
	require.NoError(t, app.db.SetCameraStream(ctx, id, alias))
	started := make(chan gbplay.Target, 2)
	hook := streamhook.NewGBOnDemand(app.resolveGBOnDemand, func(target gbplay.Target) error {
		started <- target
		return nil
	})
	hook.SetEnabled(true)
	for _, streamID := range []string{id, "ordinary-push", alias} {
		require.NoError(t, hook.OnHookEvent(main3WHEPEvent(streamID)))
	}
	select {
	case got := <-started:
		require.Equal(t, gbplay.Target{DeviceID: main3GBDeviceID, ChannelID: main3GBChannelID, StreamID: alias}, got)
	case <-time.After(2 * time.Second):
		t.Fatal("the production resolver did not forward the bound alias")
	}
}

// TestMain3MultiUserLogin covers the users-table authentication closures, which
// only run once at least one database user exists.
func TestMain3MultiUserLogin(t *testing.T) {
	app := main3AuthedApp(t, nil)
	hash, err := bcrypt.GenerateFromPassword([]byte("main3-user-password"), bcrypt.MinCost)
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, app.db.CreateUser(context.Background(), &model.User{
		Username:     "operator",
		PasswordHash: string(hash),
		Role:         model.RoleSuperAdmin,
		Enabled:      true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/cameras", nil)
	req.SetBasicAuth("operator", "main3-user-password")
	rec := httptest.NewRecorder()
	app.httpServer.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
}

func testGBOnDemandEligible(app *App, dev, ch string) bool {
	target, err := app.resolveGBOnDemand(context.Background(), dev+":"+ch)
	return err == nil && target.StreamID != ""
}

func testGBOnDemandStart(app *App, dev, ch, stream string) error {
	return app.startGBOnDemand(gbplay.Target{DeviceID: dev, ChannelID: ch, StreamID: stream})
}

func TestMain3GBLivePlayRouteUsesCurrentSignaling(t *testing.T) {
	app := main3AuthedApp(t, func(cfg *config.Config) {
		disabled := false
		cfg.GB28181.Enabled = &disabled
	})
	body := []byte(`{"device_id":"32010000001327000001","channel_id":"34020000001320000001"}`)
	request := func() *httptest.ResponseRecorder {
		return main3Request(t, app, http.MethodPost, "/api/gb28181/play", body)
	}
	require.Equal(t, http.StatusServiceUnavailable, request().Code)

	enabled := true
	require.NoError(t, app.RestartGB28181(context.Background(), &config.GB28181Config{
		Enabled: &enabled, Host: "127.0.0.1", Port: freeTCPPort(t),
		ID: main3GBDeviceID, MediaIP: "127.0.0.1", Password: "secret",
	}))
	rec := request()
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "GB28181 channel not found")

	enabled = false
	require.NoError(t, app.RestartGB28181(context.Background(), &config.GB28181Config{Enabled: &enabled}))
	require.Equal(t, http.StatusServiceUnavailable, request().Code)
}
