package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantPTZScopePermissionAndValidation(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.UpsertCamera(ctx, "ptz-camera", "PTZ", "onvif", "h264", "", "", "", false, "http://127.0.0.1/device", "profile", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "published", "ptz-camera"))
	cfg, err := db.GetHomeAssistantSettings(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.Streams = []storage.HomeAssistantPublication{{StreamID: "published"}}
	require.NoError(t, db.SaveHomeAssistantSettings(ctx, cfg))
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	path := "/api/integrations/home-assistant/streams/published/ptz"
	for _, body := range []string{`{"mode":"unknown"}`, `{"mode":"continuous","pan":2}`, `{"mode":"continuous","duration":20}`, `{"mode":"goto_preset"}`, `{"mode":"absolute","zoom":-1}`, `{"mode":"goto_preset","preset_token":"<xml>"}`} {
		require.Equal(t, 400, doRequest(t, h.Routes(), "POST", path, strings.NewReader(body), "", "").Code, body)
	}
	require.Equal(t, 404, doRequest(t, h.Routes(), "POST", strings.Replace(path, "published", "hidden", 1), strings.NewReader(`{"mode":"stop"}`), "", "").Code)
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser}))
	require.Equal(t, http.StatusForbidden, doRequest(t, h.Routes(), "POST", path, strings.NewReader(`{"mode":"stop"}`), "", "").Code)
}

func TestHomeAssistantXiaomiPTZ(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.UpsertCamera(ctx, "mi", "Camera", "xiaomi", "h264", "xiaomi://1", "", "", true, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "published", "mi"))
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "published", AppName: "live"})
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	var directions []string
	h.xiaomiMotorDispatch = func(_ context.Context, id, direction string, speed int) error {
		require.Equal(t, "mi", id)
		directions = append(directions, direction)
		return nil
	}
	path := "/api/integrations/home-assistant/streams/published/ptz"
	rr := doRequest(t, h.Routes(), http.MethodPost, path, strings.NewReader(`{"mode":"continuous","pan":0.5,"duration":0.6}`), "", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, []string{"right", "right", "stop"}, directions)
	for _, body := range []string{`{"mode":"absolute","pan":1}`, `{"mode":"continuous","zoom":1}`} {
		rr = doRequest(t, h.Routes(), http.MethodPost, path, strings.NewReader(body), "", "")
		require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
	}
	rr = doRequest(t, h.Routes(), http.MethodGet, path+"/presets", nil, "", "")
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"presets":[]`)
}

func TestHomeAssistantPTZPublicationGrants(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := t.Context()
	require.NoError(t, db.UpsertCamera(ctx, "mi", "Camera", "xiaomi", "h264", "xiaomi://1", "", "", true, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(ctx, "front", "mi"))
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "front"}, storage.HomeAssistantPublication{StreamID: "back"})
	admin := &model.User{Username: "admin", Role: model.RoleSuperAdmin, Enabled: true}
	viewer := &model.User{Username: "ha", Role: model.RoleUser, Enabled: true}
	other := &model.User{Username: "other", Role: model.RoleUser, Enabled: true}
	disabled := &model.User{Username: "disabled", Role: model.RoleUser}
	for _, u := range []*model.User{admin, viewer, other, disabled} {
		u.CreatedAt, u.UpdatedAt = time.Now(), time.Now()
		require.NoError(t, db.CreateUser(ctx, u))
	}
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&haTestEngine{&stubMediaEngine{}})
	var moves []string
	h.xiaomiMotorDispatch = func(_ context.Context, id, dir string, _ int) error {
		moves = append(moves, id+" "+dir)
		return nil
	}
	const settings = "/api/settings/home-assistant"
	const base = "/api/integrations/home-assistant"
	const front = base + "/streams/front/ptz"
	send := func(user *model.User, method, path, body string) int {
		t.Helper()
		h.SetMultiUserAuthMW(middleware.InjectUser(user))
		return doRequest(t, h.Routes(), method, path, strings.NewReader(body), "", "").Code
	}
	grant := func(ids ...int64) string {
		t.Helper()
		data, err := json.Marshal(ids)
		require.NoError(t, err)
		return `{"enabled":true,"streams":[{"stream_id":"front","ptz_user_ids":` + string(data) + `},{"stream_id":"back"}]}`
	}
	const stop = `{"mode":"stop"}`
	require.Equal(t, 403, send(viewer, "POST", front, stop))
	require.Equal(t, 403, send(viewer, "GET", front+"/presets", ""))
	require.Equal(t, 403, send(viewer, "PUT", settings, grant(viewer.ID)))
	for _, ids := range [][]int64{{0}, {-1}, {99999}, {admin.ID}, {disabled.ID}, {viewer.ID, viewer.ID}} {
		require.Equal(t, 400, send(admin, "PUT", settings, grant(ids...)), ids)
	}
	require.Equal(t, 200, send(admin, "PUT", settings, grant(viewer.ID)))
	require.Equal(t, 403, send(other, "POST", front, stop))
	require.Equal(t, 403, send(viewer, "POST", base+"/streams/back/ptz", stop))
	require.Equal(t, 403, send(viewer, "GET", settings, ""))
	res := doRequest(t, h.Routes(), "GET", base, nil, "", "")
	require.Equal(t, 200, res.Code)
	require.NotContains(t, res.Body.String(), "ptz_user_ids")
	require.Contains(t, res.Body.String(), `"ptz_supported":true`)
	require.Equal(t, 200, send(viewer, "GET", front+"/presets", ""))
	require.Equal(t, 200, send(viewer, "POST", front, stop))
	require.Equal(t, 200, send(admin, "PUT", settings, grant()))
	require.Equal(t, 403, send(viewer, "POST", front, stop))
	require.Equal(t, 403, send(viewer, "GET", front+"/presets", ""))
	require.Equal(t, 200, send(admin, "POST", front, stop))
	require.Equal(t, []string{"mi stop", "mi stop"}, moves)
}
