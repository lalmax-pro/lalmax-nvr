package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantTalkRequiresPublishedCameraAndOperate(t *testing.T) {
	db, store := setupTestDB(t)
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "live", AppName: "live"})
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	const base = "/api/integrations/home-assistant/streams/"
	get := func(sid string) int {
		t.Helper()
		return doRequest(t, h.Routes(), "GET", base+sid+"/talk?camera_id=unrelated", nil, "", "").Code
	}
	require.Equal(t, http.StatusNotFound, get("other"))
	require.Equal(t, http.StatusBadRequest, get("live"))
	require.NoError(t, db.UpsertCamera(t.Context(), "d:c", "GB", "gb28181", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(t.Context(), "live", "d:c"))
	require.Equal(t, http.StatusBadRequest, get("live"))
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser}))
	require.Equal(t, http.StatusForbidden, get("live"))
}

func TestHomeAssistantTalkRechecksActiveBinding(t *testing.T) {
	db, store := setupTestDB(t)
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "live", AppName: "live"})
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("stream_id", "live")
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rc), "GET", "/", nil)
	allowed := h.talkGuard(req, "live")
	require.True(t, allowed())
	require.False(t, h.talkGuard(req, "unrelated")())
	require.NoError(t, db.UpsertCamera(t.Context(), "other", "Other", "xiaomi", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.BindStreamToCamera(t.Context(), "live", "other"))
	require.Eventually(t, func() bool { return !allowed() }, 2*time.Second, 50*time.Millisecond)
}
