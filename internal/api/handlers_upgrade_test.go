package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"github.com/stretchr/testify/require"
)

func TestUpgradeAPIRestrictsPreparation(t *testing.T) {
	h := TestHandler(nil, nil)
	h.config = &config.Config{Auth: config.AuthConfig{PasswordHash: "configured"}}
	h.SetUpgradeManager(upgrade.NewManager(upgrade.Runtime{Version: "v1.2.9"}, "", "", nil))
	viewer := middleware.InjectUser(&model.User{Username: "viewer", Role: model.RoleUser, Enabled: true})
	admin := h.Routes()
	h.SetMultiUserAuthMW(viewer)
	limited := h.Routes()
	h.SetMultiUserAuthMW(noopAuthMW())
	anonymous := h.Routes()
	request := func(router http.Handler, method, path, origin, header string, auth bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://nvr.example"+path, strings.NewReader(`{"tag":"v1.2.10","channel":"stable"}`))
		if auth {
			req.SetBasicAuth("admin", "password")
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("X-NVR-Upgrade", header)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	res := request(admin, "GET", "/api/upgrade", "", "", true)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"install_available":false`)
	require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	require.Equal(t, http.StatusForbidden, request(limited, "GET", "/api/upgrade", "", "", true).Code)
	require.Equal(t, http.StatusUnauthorized, request(anonymous, "GET", "/api/upgrade", "", "", false).Code)
	require.Equal(t, http.StatusUnauthorized, request(admin, "GET", "/api/upgrade?token=secret", "", "", true).Code)
	require.Equal(t, http.StatusForbidden, request(admin, "POST", "/api/upgrade/download", "https://different.example", "1", true).Code)
	require.Equal(t, http.StatusForbidden, request(admin, "POST", "/api/upgrade/download", "https://nvr.example", "", true).Code)
	require.Equal(t, http.StatusServiceUnavailable, request(admin, "POST", "/api/upgrade/download", "https://nvr.example", "1", true).Code)
	h.config.Auth.PasswordHash = ""
	require.Equal(t, http.StatusForbidden, request(admin, "GET", "/api/upgrade", "", "", true).Code)
}

func TestUpgradeInstallationRequiresAdminOriginAndConfirmation(t *testing.T) {
	h := TestHandler(nil, nil)
	h.config = &config.Config{Auth: config.AuthConfig{PasswordHash: "configured"}}
	h.SetUpgradeManager(upgrade.NewManager(upgrade.Runtime{Version: "v1.2.9"}, "", "", nil))
	admin := h.Routes()
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Username: "viewer", Role: model.RoleUser, Enabled: true}))
	viewer := h.Routes()
	valid := `{"tag":"v1.2.10","digest":"` + strings.Repeat("a", 64) + `","confirmed":true}`
	for _, tc := range []struct {
		name   string
		router http.Handler
		method string
		path   string
		origin string
		body   string
		status int
	}{
		{"viewer install", viewer, "POST", "/install", "https://nvr.example", valid, http.StatusForbidden},
		{"viewer task", viewer, "GET", "/install/tasks/t1", "", "", http.StatusForbidden},
		{"cross-origin preflight", admin, "POST", "/preflight", "https://other.example", "", http.StatusForbidden},
		{"cross-origin cancel", admin, "POST", "/install/tasks/t1/cancel", "https://other.example", "", http.StatusForbidden},
		{"no confirmation", admin, "POST", "/install", "https://nvr.example", strings.Replace(valid, "true", "false", 1), http.StatusBadRequest},
		{"no actor override", admin, "POST", "/install", "https://nvr.example", strings.Replace(valid, "}", `,"actor":"other"}`, 1), http.StatusBadRequest},
		{"no install path override", admin, "POST", "/install", "https://nvr.example", strings.Replace(valid, "}", `,"path":"/tmp/example"}`, 1), http.StatusBadRequest},
		{"confirmed while unavailable", admin, "POST", "/install", "https://nvr.example", valid, http.StatusServiceUnavailable},
		{"status while unavailable", admin, "GET", "/install/tasks/t1", "", "", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "https://nvr.example/api/upgrade"+tc.path, strings.NewReader(tc.body))
			req.SetBasicAuth("admin", "password")
			req.Header.Set("X-NVR-Upgrade", "1")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			tc.router.ServeHTTP(response, req)
			require.Equal(t, tc.status, response.Code, response.Body.String())
		})
	}
}
