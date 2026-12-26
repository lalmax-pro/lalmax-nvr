package api

import (
	"net/http"
	"testing"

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
