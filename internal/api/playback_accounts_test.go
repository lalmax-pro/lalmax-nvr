package api

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigAdminFirstUser(t *testing.T) {
	db, store := setupTestDB(t)
	hash, err := middleware.HashPassword("initial-admin")
	require.NoError(t, err)
	cfg := &config.Config{Auth: config.AuthConfig{Username: "owner", PasswordHash: hash}}
	user := func() string { return cfg.Auth.Username }
	legacy, _ := middleware.NewAuthMiddleware(middleware.AuthProvider{GetUsername: user, GetHash: func() string { return hash }}, "")
	h := NewHandler(db, store, legacy, cfg, nil, "", nil, nil)
	h.SetMultiUserAuthMW(middleware.NewMultiUserAuthMiddleware(middleware.MultiUserProvider{
		GetUserByUsername: db.GetUserByUsername, CountUsers: db.CountUsers, GetLegacyUsername: user,
	}, legacy))
	routes := h.Routes()
	owner := func(method, path, body string) int {
		return doRequest(t, routes, method, path, strings.NewReader(body), "owner", "initial-admin").Code
	}
	require.Equal(t, 409, owner("POST", "/api/users", `{"username":"owner","password":"temporary"}`))
	require.Equal(t, 201, owner("POST", "/api/users", `{"username":"guest","password":"temporary"}`))
	require.Equal(t, 200, owner("GET", "/api/users", ""))
	require.Equal(t, 403, doRequest(t, routes, "GET", "/api/users", nil, "guest", "temporary").Code)
	ctx := t.Context()
	users, err := db.ListUsers(ctx)
	require.NoError(t, err)
	require.Len(t, users, 2)
	require.Equal(t, model.RoleSuperAdmin, users[0].Role)
	require.Equal(t, hash, users[0].PasswordHash)
	path := "/api/users/" + itoa64(users[0].ID)
	for _, change := range []string{`{"enabled":false}`, `{"role":"user"}`} {
		require.Equal(t, 400, owner("PUT", path, change))
	}
	require.NoError(t, db.SetUserPreference(ctx, "guest", "dashboard", "{}"))
	require.Equal(t, 200, owner("DELETE", "/api/users/"+itoa64(users[1].ID), ""))
	_, found, err := db.GetUserPreference(ctx, "guest", "dashboard")
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, 200, owner("PUT", path, `{"password":"changed-admin"}`))
	require.Equal(t, 401, owner("GET", "/api/users", ""))
	require.Equal(t, 200, doRequest(t, routes, "GET", "/api/users", nil, "owner", "changed-admin").Code)
}

func TestInitialUsersRollback(t *testing.T) {
	db, _ := setupTestDB(t)
	ctx := t.Context()
	admin := &model.User{Username: "owner", PasswordHash: "test-hash", Enabled: true, Role: model.RoleSuperAdmin, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.Error(t, db.CreateInitialUsers(ctx, admin, admin))
	n, err := db.CountUsers(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestWSFLVAuthenticatedProxy(t *testing.T) {
	db, store := setupTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/live/test.flv?token=engine", r.URL.RequestURI())
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("Cookie"))
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer c.Close()
		assert.NoError(t, c.WriteMessage(websocket.BinaryMessage, []byte("FLV")))
	}))
	defer upstream.Close()
	hash, err := middleware.HashPassword("testpass")
	require.NoError(t, err)
	h := TestHandlerWithAuth(db, store, "admin", hash)
	h.SetMediaEngine(&stubMediaEngine{playURLs: map[string]string{"ws-flv": "ws" + strings.TrimPrefix(upstream.URL, "http") + "/live/test.flv?token=engine"}})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/streams/test/stream.flv?quality=sub"
	_, resp, err := websocket.DefaultDialer.Dial(endpoint, nil)
	require.Error(t, err)
	require.Equal(t, 401, resp.StatusCode)
	endpoint += "&token=" + url.QueryEscape(base64.StdEncoding.EncodeToString([]byte("admin:testpass")))
	_, resp, err = websocket.DefaultDialer.Dial(endpoint, http.Header{"Origin": {"http://foreign.invalid"}})
	require.Error(t, err)
	require.Equal(t, 403, resp.StatusCode)
	c, _, err := websocket.DefaultDialer.Dial(endpoint, http.Header{"Origin": {srv.URL}, "Cookie": {"test-cookie"}})
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(3*time.Second)))
	typ, body, err := c.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, websocket.BinaryMessage, typ)
	require.Equal(t, "FLV", string(body))
}

func TestWHEPDisconnectRace(t *testing.T) {
	db, store := setupTestDB(t)
	seedCameraWithEncoding(t, db, "cam", "h264")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		if r.Method == "POST" {
			w.Header().Set("Location", "/webrtc/whep/subscriber?token=internal")
			w.WriteHeader(201)
			return
		}
		assert.Equal(t, "/webrtc/whep/subscriber?token=internal", r.URL.RequestURI())
		w.WriteHeader(404)
	}))
	defer upstream.Close()
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&stubMediaEngine{playURLs: map[string]string{"webrtc": upstream.URL + "/webrtc/whep"}})
	routes := h.Routes()
	req := httptest.NewRequest("POST", "/api/cameras/cam/stream/webrtc", strings.NewReader("v=0"))
	req.Header.Set("Content-Type", "application/sdp")
	req.SetBasicAuth("admin", "test")
	rr := httptest.NewRecorder()
	routes.ServeHTTP(rr, req)
	require.Equal(t, 201, rr.Code)
	path := rr.Header().Get("Location")
	require.NotEmpty(t, path)
	require.NotContains(t, path, "internal")
	require.Equal(t, 400, doRequest(t, routes, "DELETE", path, nil, "other", "test").Code)
	require.Equal(t, 400, doRequest(t, routes, "DELETE", strings.Replace(path, "/cam/", "/other/", 1), nil, "admin", "test").Code)
	require.Equal(t, 204, doRequest(t, routes, "DELETE", path, nil, "admin", "test").Code)
}

func TestWHEPEmbeddedAccountAuth(t *testing.T) {
	db, store := setupTestDB(t)
	seedCameraWithEncoding(t, db, "cam", "h264")
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMediaEngine(&api3PlayProviderEngine{
		stubMediaEngine: &stubMediaEngine{playURLs: map[string]string{"webrtc": "http://localhost/webrtc/whep"}},
		handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name, pass, ok := r.BasicAuth()
			if !ok || name != "viewer" || pass != "test" || r.Header.Get("Cookie") != "" {
				w.WriteHeader(401)
				return
			}
			if r.Method == "POST" {
				w.Header().Set("Location", "/webrtc/whep/one")
				w.WriteHeader(201)
				return
			}
			w.WriteHeader(204)
		}),
	})
	routes := h.Routes()
	req := httptest.NewRequest("POST", "/api/cameras/cam/stream/webrtc", strings.NewReader("v=0"))
	req.Header.Set("Content-Type", "application/sdp")
	req.Header.Set("Cookie", "session=private")
	req.SetBasicAuth("viewer", "test")
	rr := httptest.NewRecorder()
	routes.ServeHTTP(rr, req)
	require.Equal(t, 201, rr.Code)
	require.Equal(t, 204, doRequest(t, routes, "DELETE", rr.Header().Get("Location"), nil, "viewer", "test").Code)
}
