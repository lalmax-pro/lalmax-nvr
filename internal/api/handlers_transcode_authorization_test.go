package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/auth"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/transcode"
	"github.com/stretchr/testify/require"
)

func TestDerivedPlaybackRoutesInheritSourceAccess(t *testing.T) {
	db, store := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	viewer := TestHandler(db, store)
	viewer.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser, Enabled: true}))
	policy := auth.NewMediaAuthorizer()
	policy.SetPlaybackTokens("media", map[string]string{"camera": "camera-token", "other": "other-token"})
	require.NoError(t, policy.ReserveInternalStream("private", "publish-key", "private-key"))
	viewer.SetTranscodePlaybackAuthorization(policy)
	viewer.SetInternalMediaStreamCheck(policy.InternalPlaybackRequired)
	profile, err := db.SaveTranscodeProfile(context.Background(), transcode.DefaultProfile("ffmpeg"), 0)
	require.NoError(t, err)
	_, err = db.SaveTranscodeJob(context.Background(), transcode.Job{
		ID: "job", Source: transcode.SourceRef{EngineID: "embedded", StreamID: "camera", AppName: "live"},
		ProfileID: profile.ID, ProfileRevision: profile.Revision, RunPolicy: transcode.OnDemand,
	}, 0)
	require.NoError(t, err)
	viewer.SetTranscodeService(transcode.NewService(db, nil, nil, transcode.Config{}))
	hash, err := middleware.HashPassword("test-password")
	require.NoError(t, err)
	anonymous := TestHandlerWithAuth(db, store, "admin", hash).Routes()
	router := viewer.Routes()
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/camera/variants", "", http.StatusForbidden},
		{"GET", "/camera/variants?token=other-token", "", http.StatusForbidden},
		{"GET", "/camera/variants?token=camera-token", "", http.StatusOK},
		{"GET", "/camera/variants/job/play?token=other-token", "", http.StatusForbidden},
		{"GET", "/camera/variants/job/stream.flv?token=other-token", "", http.StatusForbidden},
		{"GET", "/private/variants?token=private-key", "", http.StatusNotFound},
		{"POST", "/camera/variants/job/leases?generation=1", "", http.StatusForbidden},
		{"POST", "/other/variants/job/leases?generation=1&token=other-token", "", http.StatusNotFound},
		{"POST", "/camera/variants/leases/renew", `{"token":"test-lease-token-secret"}`, http.StatusForbidden},
		{"POST", "/camera/variants/leases/release", `{"token":"test-lease-token-secret"}`, http.StatusForbidden},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/streams"+tc.path, strings.NewReader(tc.body)))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status == http.StatusOK {
				require.Contains(t, w.Body.String(), `"run_policy":"on_demand"`)
				require.NotContains(t, w.Body.String(), "camera-token")
			}
			w = httptest.NewRecorder()
			anonymous.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/streams"+tc.path, strings.NewReader(tc.body)))
			require.Equal(t, http.StatusUnauthorized, w.Code)
		})
	}
	policy.SetPlaybackTokens("media", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/api/streams/camera/variants", nil))
	require.Equal(t, http.StatusOK, w.Code)
}
func TestHomeAssistantMediaRoutesRequireSourceAuthorization(t *testing.T) {
	db, store := setupTestDB(t)
	defer db.Close()
	viewer := TestHandler(db, store)
	viewer.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser, Enabled: true}))
	cases := []struct {
		method string
		path   string
	}{
		{"GET", "/api/settings/home-assistant"},
		{"GET", "/api/integrations/home-assistant/streams/camera/ptz/presets"},
		{"POST", "/api/integrations/home-assistant/streams/camera/ptz"},
		{"PUT", "/api/integrations/home-assistant/streams/camera"},
		{"POST", "/api/transcoding/jobs/job/leases?generation=1"},
		{"POST", "/api/transcoding/leases/renew"},
		{"POST", "/api/transcoding/leases/release"},
		{"POST", "/api/transcoding/jobs/job/record/start?generation=1"},
		{"POST", "/api/transcoding/jobs/job/record/stop?generation=1"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			viewer.Routes().ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s %s returned %d; want 403", tc.method, tc.path, w.Code)
			}
		})
	}
}

func TestHomeAssistantReadRoutesAllowOrdinaryUser(t *testing.T) {
	db, store := setupTestDB(t)
	defer db.Close()
	viewer := TestHandler(db, store)
	viewer.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser, Enabled: true}))

	for _, tc := range []struct {
		method string
		path   string
	}{
		{"GET", "/api/integrations/home-assistant"},
		{"GET", "/api/integrations/home-assistant/streams/camera/recordings"},
		{"GET", "/api/integrations/home-assistant/streams/camera/recordings/id"},
		{"GET", "/api/integrations/home-assistant/streams/camera/recordings/id/file"},
		{"HEAD", "/api/integrations/home-assistant/streams/camera/recordings/id/file"},
		{"GET", "/api/integrations/home-assistant/streams/camera/snapshot"},
		{"DELETE", "/api/integrations/home-assistant/streams/camera/webrtc/session"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			viewer.Routes().ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
				t.Fatalf("%s %s returned auth denial %d for reader", tc.method, tc.path, w.Code)
			}
		})
	}
}
