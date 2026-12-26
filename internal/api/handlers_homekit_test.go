package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/homekit"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
	"github.com/stretchr/testify/require"
)

type hkEngine struct{ *api3HAEngine }

func (hkEngine) SubscribeHomeKit(context.Context, string, string) (media.FrameSubscription, error) {
	return nil, media.ErrStreamStopped
}

func TestHomeKitSettings(t *testing.T) {
	db, store := setupTestDB(t)
	h := TestHandler(db, store)
	h.SetMediaEngine(hkEngine{api3HAEngineFor(media.StreamInfo{StreamID: "front", AppName: "live", VideoCodec: "H264", AudioCodec: "aac"}, media.StreamInfo{StreamID: "back", VideoCodec: "h265"}, media.StreamInfo{StreamID: "porch", VideoCodec: "h264"})})
	h.StartHomeKit(t.Context())
	defer h.StopHomeKit()
	router := h.Routes()
	call := func(method, path, body string, code int) string {
		t.Helper()
		rr := doRequest(t, router, method, "/api/settings/homekit"+path, strings.NewReader(body), "", "")
		require.Equal(t, code, rr.Code, "%s %s", method, path)
		return rr.Body.String()
	}
	for _, body := range []string{
		`{"name":"Front","app_name":"other","stream_id":"front"}`,
		`{"name":"Front","audio":true,"stream_id":"front"}`,
		`{"name":"Front","stream_id":"front","pin":"12345678"}`,
		`{"name":"Back","stream_id":"back"}`,
	} {
		call("PUT", "", body, 400)
	}
	var state homeKitSettings
	change := func(method, path, body string) {
		t.Helper()
		raw := call(method, path, body, 200)
		for _, key := range []string{"pin", "qr", "keys", "setupid"} {
			require.NotContains(t, strings.ToLower(raw), `"`+key+`"`)
		}
		state = homeKitSettings{}
		require.NoError(t, json.Unmarshal([]byte(raw), &state))
	}
	change("GET", "", "")
	require.True(t, state.Supported)
	require.False(t, state.Bridge.Enabled)
	require.NotNil(t, state.Accessories)
	require.Empty(t, state.Accessories)
	call("GET", "/setup", "", 409)
	for _, body := range []string{`{}`, `{"enabled":null}`, `{"enabled":true,"keys":{}}`, `null`} {
		call("PUT", "/bridge", body, 400)
	}
	change("PUT", "/bridge", `{"enabled":true}`)
	require.True(t, state.Bridge.Running)
	port := state.Bridge.Port
	require.Positive(t, port)
	call("GET", "/setup", "", 409)
	setupJSON := call("POST", "/setup", "", 200)
	require.JSONEq(t, setupJSON, call("POST", "/setup", "", 200))
	require.JSONEq(t, setupJSON, call("GET", "/setup", "", 200))
	change("DELETE", "/setup", "")
	call("GET", "/setup", "", 409)
	setupJSON = call("POST", "/setup", "", 200)
	var setup homekit.Setup
	require.NoError(t, json.Unmarshal([]byte(setupJSON), &setup))
	require.NotEmpty(t, setup.Pin)
	require.NotEmpty(t, setup.QR)
	body := `{"name":"Front","stream_id":"front","enabled":true}`
	change("PUT", "", body)
	require.Len(t, state.Accessories, 1)
	id := state.Accessories[0].ID
	require.NotEmpty(t, id)
	call("PUT", "", body, 409)
	change("PUT", "", `{"name":"Porch","stream_id":"porch","enabled":true}`)
	require.Len(t, state.Accessories, 2)
	require.Equal(t, port, state.Bridge.Port)
	require.JSONEq(t, call("GET", "/setup", "", 200), setupJSON)
	path := "/" + id
	call("GET", path+"/setup", "", 404)
	call("POST", path+"/reset", "", 404)
	change("PUT", "/bridge", `{"enabled":false}`)
	require.False(t, state.Bridge.Running)
	require.Len(t, state.Accessories, 2)
	call("GET", "/setup", "", 409)
	call("GET", path+"/snapshot", "", 409)
	change("PUT", "/bridge", `{"enabled":true}`)
	call("GET", "/setup", "", 409)
	call("POST", "/setup", "", 200)
	change("POST", "/reset", "")
	require.Len(t, state.Accessories, 2)
	call("GET", "/setup", "", 409)
	var reset homekit.Setup
	require.NoError(t, json.Unmarshal([]byte(call("POST", "/setup", "", 200)), &reset))
	require.NotEqual(t, setup.Pin, reset.Pin)
	call("DELETE", "/controllers/not-found", "", 404)
	audit := call("GET", "/audit", "", 200)
	require.Contains(t, audit, "pairing_opened")
	require.Contains(t, audit, "pairing_closed")
	require.Contains(t, audit, "reset")
	require.NotContains(t, audit, setup.Pin)
	require.NotContains(t, audit, reset.Pin)
	require.NotContains(t, audit, "base64")
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser}))
	user := h.Routes()
	for _, req := range [][2]string{{"GET", ""}, {"GET", "/setup"}, {"POST", "/setup"}, {"DELETE", "/setup"}, {"GET", "/audit"}, {"DELETE", "/controllers/test"}, {"GET", path + "/snapshot"}, {"PUT", "/bridge"}, {"PUT", ""}, {"POST", "/reset"}, {"DELETE", path}} {
		rr := doRequest(t, user, req[0], "/api/settings/homekit"+req[1], nil, "", "")
		require.Equal(t, 403, rr.Code)
	}
	change("DELETE", path, "")
	require.Len(t, state.Accessories, 1)
	require.Equal(t, "porch", state.Accessories[0].StreamID)
	call("GET", path+"/snapshot", "", 404)
}

func TestHomeKitSnapshot(t *testing.T) {
	raw := sampleSnapshotJPEG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(raw) }))
	defer srv.Close()
	h := newSnapshotTestHandler(t, srv, "front")
	require.NoError(t, h.db.BindStreamToCamera(t.Context(), "front", "front"))
	cfg := homekit.Config{StreamID: "front", AppName: "live"}
	size := snapshot.Size{Width: 40, Height: 40}
	h.config.Cameras[0].SnapshotSource = "url"
	data, err := h.homeKitSnapshot(t.Context(), cfg, size)
	require.NoError(t, err)
	img, err := jpeg.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	require.Equal(t, 40, img.Bounds().Dx())
	h.config.Cameras[0].SnapshotSource = "keyframe"
	_, err = h.homeKitSnapshot(t.Context(), cfg, size)
	require.Error(t, err)
	h.config.Cameras[0].SnapshotSource = "url"
	cfg.AppName = "other"
	_, err = h.homeKitSnapshot(t.Context(), cfg, size)
	require.Error(t, err)
	cfg.AppName = "live"
	h.config.Auth.PlaybackTokens = map[string]string{"another": "secret"}
	_, err = h.homeKitSnapshot(t.Context(), cfg, size)
	require.Error(t, err)
}
