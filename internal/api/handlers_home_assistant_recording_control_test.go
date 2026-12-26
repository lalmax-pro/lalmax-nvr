package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestHomeAssistantRecordingControl(t *testing.T) {
	db, store := setupTestDB(t)
	ctx := context.Background()
	api3HAPublish(t, db, "", storage.HomeAssistantPublication{StreamID: "door"}, storage.HomeAssistantPublication{StreamID: "free"}, storage.HomeAssistantPublication{StreamID: "door_sub"})
	plan := &storage.RecordingPlan{StreamID: "door", Name: "Night", Mode: storage.RecordingModeScheduled, Windows: []storage.ScheduleWindow{{DayOfWeek: 1, StartTime: "23:00", EndTime: "07:00"}}}
	require.NoError(t, db.UpsertRecordingPlan(ctx, plan))
	require.NoError(t, db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: "hidden", Mode: storage.RecordingModeContinuous, Enabled: true}))
	h := NewHandler(db, store, noopAuthMW(), nil, nil, "", nil, nil)
	planner := recorder.NewRecordingPlanner(db)
	require.NoError(t, planner.Refresh(ctx))
	h.SetRecordingPlanner(planner)
	kicks := 0
	h.SetRecordingReconciler(func(context.Context) { kicks++ })
	router := h.Routes()
	base := "/api/integrations/home-assistant/streams/"
	command := func(sid, command string, want int) {
		t.Helper()
		rr := doRequest(t, router, "POST", base+sid+"/recording", strings.NewReader(`{"command":"`+command+`"}`), "", "")
		require.Equal(t, want, rr.Code, rr.Body.String())
	}
	for _, body := range []string{`{}`, `null`, `{"command":"start","stream_id":"hidden"}`, `{"command":"start"} {}`, `{"command":"bad"}`} {
		require.Equal(t, 400, doRequest(t, router, "POST", base+"door/recording", strings.NewReader(body), "", "").Code)
	}
	command("hidden", "disable_plan", 404)
	command("door_sub", "start", 409)
	command("free", "enable_plan", 404)
	require.Zero(t, kicks)
	command("door", "start", 200)
	require.Positive(t, kicks)
	command("door", "start", 200)
	require.NoError(t, planner.Refresh(ctx))
	want, known := planner.ShouldRecord("door")
	require.True(t, known && want)
	require.True(t, planner.Desired()["door"])
	mode, _ := planner.Mode("door")
	require.Equal(t, storage.RecordingModeContinuous, mode)
	for _, action := range []string{"enable_plan", "enable_plan", "disable_plan"} {
		command("door", action, 200)
		got, err := db.GetRecordingPlanByStream(ctx, "door")
		require.NoError(t, err)
		require.Equal(t, plan.ID, got.ID)
		require.Equal(t, plan.Name, got.Name)
		require.Equal(t, plan.Windows, got.Windows)
		require.Equal(t, plan.Mode, got.Mode)
		require.Equal(t, action == "enable_plan", got.Enabled)
		require.True(t, planner.Desired()["door"])
	}
	command("door", "stop", 200)
	command("door", "stop", 200)
	require.False(t, planner.Desired()["door"])
	require.True(t, planner.Desired()["hidden"])
	command("free", "start", 200)
	command("door", "start", 200)
	require.True(t, planner.Desired()["free"])
	free, err := db.GetRecordingPlanByStream(ctx, "free")
	require.NoError(t, err)
	require.Nil(t, free)
	require.Equal(t, 200, doRequest(t, router, "PUT", base+"door", strings.NewReader(`{"enabled":false}`), "", "").Code)
	require.False(t, planner.Desired()["door"])
	require.True(t, planner.Desired()["free"])
	command("door", "start", 404)
	require.Equal(t, 200, doRequest(t, router, "PUT", "/api/settings/home-assistant", strings.NewReader(`{"enabled":false,"streams":[{"stream_id":"free"}]}`), "", "").Code)
	require.False(t, planner.Desired()["free"])
	command("free", "start", 404)
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Role: model.RoleUser}))
	router = h.Routes()
	command("free", "start", http.StatusForbidden)
}
