package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lalmax/sfu"
)

type testRoomManager struct{ principal, id, generation string }

func (m *testRoomManager) ListRooms(_ context.Context, p string) ([]sfu.Snapshot, error) {
	m.principal = p
	return []sfu.Snapshot{{Key: sfu.Key{ID: "room"}, Generation: "gen", Participants: []sfu.Participant{{ID: "secret"}, {ID: "bridge_worker"}}}}, nil
}
func (m *testRoomManager) CreateRoom(_ context.Context, p, id string) (sfu.Snapshot, error) {
	m.principal = p
	m.id = id
	return sfu.Snapshot{Key: sfu.Key{ID: id}, Generation: "gen"}, nil
}
func (m *testRoomManager) CloseRoom(_ context.Context, p, id, gen string) error {
	m.principal = p
	m.id = id
	m.generation = gen
	return nil
}

type testRoomIssuer struct{ room, generation string }

func (i *testRoomIssuer) Issue(_ context.Context, _ *model.User) (string, error) {
	i.room = "default"
	return "ticket", nil
}
func (i *testRoomIssuer) IssueForRoom(_ context.Context, _ *model.User, room string) (string, error) {
	i.room = room
	return "ticket", nil
}
func (i *testRoomIssuer) IssueForRoomGeneration(_ context.Context, _ *model.User, room, generation string) (string, error) {
	i.room, i.generation = room, generation
	return "ticket", nil
}
func (m *testRoomManager) MeetHistoryPage(_ context.Context, p string, offset int) ([]storage.MeetHistory, error) {
	return []storage.MeetHistory{{Peak: offset}}, nil
}
func (m *testRoomManager) DeleteMeetHistory(_ context.Context, p, id string) error {
	m.id = id
	return nil
}

func TestSFURoomRoutes(t *testing.T) {
	m := &testRoomManager{}
	issuer := &testRoomIssuer{}
	h := NewHandler(nil, nil, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{ID: 42, Role: model.RoleSuperAdmin, Enabled: true}))
	h.SetSFURoomManager(m)
	h.SetSFUTicketIssuer(issuer)
	router := h.Routes()
	rec := sfuRequest(router, "GET", "/sfu-meet/media.js", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "MeetMedia") {
		t.Fatal("missing Meet media script", rec.Code)
	}
	rec = sfuRequest(router, "GET", "/api/sfu/diagnostics", "", "")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Body.String(), `"participants":1`) || !strings.Contains(rec.Body.String(), `"bridges":1`) {
		t.Fatal(rec.Code, rec.Body)
	}
	rec = sfuRequest(router, "POST", "/api/sfu/rooms/", `{"id":"room"}`, "application/json")
	if rec.Code != http.StatusCreated || m.principal != "user:42" || m.id != "room" {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	rec = sfuRequest(router, "GET", "/api/sfu/rooms/", "", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Body.String(), `"participants":1`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	rec = sfuRequest(router, "POST", "/api/sfu/ticket", `{"room_id":"room"}`, "application/json")
	if rec.Code != http.StatusCreated || issuer.room != "room" {
		t.Fatalf("ticket: %d %s", rec.Code, rec.Body.String())
	}
	gen := strings.Repeat("a", 32)
	rec = sfuRequest(router, "POST", "/api/sfu/ticket", `{"room_id":"room","room_generation":"`+gen+`"}`, "application/json")
	if rec.Code != http.StatusCreated || issuer.room != "room" || issuer.generation != gen {
		t.Fatalf("scoped ticket: %d %s", rec.Code, rec.Body.String())
	}
	rec = sfuRequest(router, "POST", "/api/sfu/ticket", `{"room_id":"room","room_generation":"bad"}`, "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid generation: %d", rec.Code)
	}
	rec = sfuRequest(router, "DELETE", "/api/sfu/rooms/room?generation=gen", "", "")
	if rec.Code != http.StatusNoContent || m.id != "room" || m.generation != "gen" {
		t.Fatalf("close: %d", rec.Code)
	}
	rec = sfuRequest(router, "GET", "/api/sfu/history?offset=50", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"peak":50`) {
		t.Fatal(rec.Code, rec.Body)
	}
	if rec = sfuRequest(router, "GET", "/api/sfu/history?offset=-1", "", ""); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	if rec = sfuRequest(router, "DELETE", "/api/sfu/history/record", "", ""); rec.Code != 200 || m.id != "record" {
		t.Fatal(rec.Code)
	}
	viewer := NewHandler(nil, nil, noopAuthMW(), nil, nil, "", nil, nil)
	viewer.SetMultiUserAuthMW(middleware.InjectUser(&model.User{ID: 1, Role: model.RoleUser, Enabled: true}))
	viewer.SetSFURoomManager(m)
	if rec = sfuRequest(viewer.Routes(), "DELETE", "/api/sfu/history/second", "", ""); rec.Code != 403 || m.id != "record" {
		t.Fatal(rec.Code)
	}
	rec = sfuRequest(viewer.Routes(), "GET", "/api/sfu/diagnostics", "", "")
	if rec.Code != 403 {
		t.Fatal("unexpected diagnostics access", rec.Code)
	}
	rec = sfuRequest(viewer.Routes(), "GET", "/api/sfu/rooms/", "", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: %d", rec.Code)
	}
}
