package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/q191201771/lalmax/sfu"
	"github.com/skip2/go-qrcode"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

type testSFUGuestIssuer struct {
	grant sfuinvite.Grant
	err   error
}

func (i *testSFUGuestIssuer) IssueForGuest(_ context.Context, grant sfuinvite.Grant) (string, error) {
	i.grant = grant
	return "guest-ticket", i.err
}

func newSFUInvitePost(t *testing.T, store *sfuinvite.Store, issuer SFUGuestTicketIssuer) func(string, string, string, int) *httptest.ResponseRecorder {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("demo"), bcrypt.MinCost)
	require.NoError(t, err)
	users := map[string]*model.User{
		"host":  {ID: 1, Role: model.RoleSuperAdmin},
		"admin": {ID: 2, Role: model.RoleSuperAdmin},
		"chen":  {ID: 3, Role: model.RoleUser, DisplayName: " 陈昕 "},
		"other": {ID: 4, Role: model.RoleUser},
	}
	for name, u := range users {
		u.Username, u.PasswordHash, u.Enabled = name, string(hash), true
	}
	h := NewHandler(nil, nil, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMultiUserAuthMW(middleware.NewMultiUserAuthMiddleware(middleware.MultiUserProvider{
		CountUsers:        func(context.Context) (int, error) { return len(users), nil },
		GetUserByUsername: func(_ context.Context, name string) (*model.User, error) { return users[name], nil },
	}, noopAuthMW()))
	h.SetSFUInvitations(store, issuer)
	router := h.Routes()
	return func(user, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://nvr.test/api/sfu/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://nvr.test")
		if user != "" {
			req.SetBasicAuth(user, "demo")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, "%s %s", user, path)
		if status < 400 {
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		}
		return w
	}
}

func TestSFUInviteAdmission(t *testing.T) {
	store := sfuinvite.New()
	key := sfuinvite.Key{RoomID: "office", Generation: "first"}
	store.Register(key, "user:1")
	require.NoError(t, store.SetTitle(key, "user:1", "例会"))
	issuer := &testSFUGuestIssuer{}
	post := newSFUInvitePost(t, store, issuer)
	const room = `"room_id":"office","generation":"first"`
	const issue = `{` + room + `,"minutes":30}`
	post("", "admission/preview", "{}", 401)
	for _, path := range []string{"invites/issue", "invites/qr", "invites/decide", "invites/queue", "invites/revoke", "ticket", "rooms/", "bridges/"} {
		post("chen", path, issue, 403)
	}
	post("admin", "invites/issue", issue, 403)
	post("host", "invites/issue", `{`+room+`,"minutes":5}`, 400)
	var invite sfuinvite.Invitation
	w := post("host", "invites/issue", issue, 201)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &invite))
	require.Len(t, invite.Token, 64)
	require.WithinDuration(t, time.Now().Add(30*time.Minute), invite.ExpiresAt, 5*time.Second)
	token := `"token":"` + invite.Token + `"`
	qr := `{` + room + `,` + token + `,"origin":"https://nvr.test"}`
	post("admin", "invites/qr", qr, 403)
	post("host", "invites/qr", strings.Replace(qr, "nvr.test", "external.test", 1), 400)
	store.Register(sfuinvite.Key{RoomID: "other", Generation: "first"}, "user:1")
	post("host", "invites/qr", strings.Replace(qr, "office", "other", 1), 403)
	w = post("host", "invites/qr", qr, 200)
	require.Equal(t, "image/png", w.Header().Get("Content-Type"))
	expected, err := qrcode.Encode("https://nvr.test/sfu-meet/#invite="+invite.Token, qrcode.Medium, 320)
	require.NoError(t, err)
	require.Equal(t, expected, w.Body.Bytes())

	preview := `{` + token + `}`
	post("chen", "admission/preview?unexpected=1", preview, 400)
	w = post("chen", "admission/preview", preview, 200)
	require.JSONEq(t, `{`+room+`,"title":"例会","host_name":"host"}`, w.Body.String())
	client := strings.Repeat("a", 64)
	apply := `{` + token + `,"client":"` + client + `"}`
	post("chen", "admission/apply", apply, 409)
	defer store.HostJoined(key, "user:1")()
	post("chen", "admission/apply", `{"name":"host",`+apply[1:], 400)
	post("chen", "admission/apply", `{"role":"member",`+apply[1:], 400)
	var app sfuinvite.Application
	w = post("chen", "admission/apply", apply, 200)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &app))
	require.Equal(t, "pending", app.Status)
	require.Equal(t, "陈昕（chen）", app.Name)
	request := `{"id":"` + app.ID + `","client":"` + client + `"}`
	post("chen", "admission/ticket", request, 403)
	for _, path := range []string{"admission/status", "admission/hand", "admission/cancel", "admission/ticket"} {
		post("other", path, request, 403)
		post("chen", path, strings.Replace(request, client, strings.Repeat("b", 64), 1), 403)
	}
	post("admin", "invites/queue", `{`+room+`}`, 403)
	w = post("host", "invites/queue", `{`+room+`}`, 200)
	var queue sfuinvite.Queue
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &queue))
	require.True(t, queue.Online)
	require.Equal(t, &invite.ExpiresAt, queue.ExpiresAt)
	require.Equal(t, []sfuinvite.Application{app}, queue.Pending)
	require.NotContains(t, w.Body.String(), client)
	require.NotContains(t, w.Body.String(), invite.Token)
	decision := `{` + room + `,"id":"` + app.ID + `","decision":"viewer"}`
	post("admin", "invites/decide", decision, 403)
	post("host", "invites/decide", decision, 204)
	post("host", "invites/decide", decision, 409)
	w = post("chen", "admission/status", request, 200)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &app))
	require.Equal(t, "approved", app.Status)
	require.Equal(t, "viewer", app.Role)
	detach, err := store.Attach(key, app.ID, func(sfuinvite.Grant) {})
	require.NoError(t, err)
	post("chen", "admission/hand", request[:len(request)-1]+`,"raised":true}`, 204)
	detach()
	post("admin", "invites/revoke", `{`+room+`}`, 403)
	post("host", "invites/revoke", `{`+room+`}`, 204)
	post("host", "invites/qr", qr, 410)
	post("chen", "admission/preview", preview, 410)
	issuer.err = errors.New("private signaling error")
	w = post("chen", "admission/ticket", request, 503)
	require.NotContains(t, w.Body.String(), issuer.err.Error())
	issuer.err = nil
	w = post("chen", "admission/ticket", request, 201)
	require.JSONEq(t, `{"ticket":"guest-ticket","expires_in":30,"ice_servers":null}`, w.Body.String())
	require.Equal(t, sfuinvite.Grant{Key: key, UserID: 3, Name: app.Name, ID: app.ID, Role: "viewer"}, issuer.grant)
	post("chen", "admission/cancel", request, 204)
	post("chen", "admission/ticket", request, 403)
}

func TestSFUInviteModeration(t *testing.T) {
	const owner = "user:1"
	const path = "invites/moderate"
	key := sfuinvite.Key{RoomID: "office", Generation: "first"}
	issuer := &testSFUGuestIssuer{}
	store := sfuinvite.New()
	store.Register(key, owner)
	post := newSFUInvitePost(t, store, issuer)
	leave := store.HostJoined(key, owner)
	invite, err := store.Issue(key, owner, "host", 30)
	require.NoError(t, err)
	client := strings.Repeat("a", 64)
	app, err := store.Apply(invite.Token, 3, "Chen", client)
	require.NoError(t, err)
	request := `{"id":"` + app.ID + `","client":"` + client + `"}`
	moderate := func(action string) string {
		return `{"room_id":"office","generation":"first","id":"` + app.ID + `","action":"` + action + `"}`
	}
	status := func() sfuinvite.Application {
		t.Helper()
		var application sfuinvite.Application
		w := post("chen", "admission/status", request, 200)
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &application))
		return application
	}
	require.True(t, status().HostOnline)
	post("host", path, moderate("viewer"), 409)
	leave()
	require.False(t, status().HostOnline)
	leave = store.HostJoined(key, owner)
	require.NoError(t, store.Decide(key, owner, app.ID, "member"))
	post("host", path, moderate("viewer"), 409)
	detach, err := store.Attach(key, app.ID, func(sfuinvite.Grant) {})
	require.NoError(t, err)
	defer detach()

	assist := request[:len(request)-1] + `,"operation":"queue"}`
	post("chen", "admission/assist", assist, 403)
	post("host", path, moderate("cohost"), 204)
	post("chen", "admission/assist", assist, 200)
	post("host", path, moderate("revoke_cohost"), 204)
	post("chen", "admission/assist", assist, 403)
	post("", path, moderate("remove"), 401)
	post("chen", path, moderate("remove"), 403)
	post("admin", path, moderate("remove"), 403)
	post("host", path, strings.Replace(moderate("remove"), "first", "old", 1), 410)
	post("host", path, moderate("invalid"), 400)
	post("host", path, `{"owner":"user:1",`+moderate("remove")[1:], 400)
	leave()
	post("host", path, moderate("remove"), 409)
	defer store.HostJoined(key, owner)()

	post("host", path, moderate("allow_share"), 204)
	require.True(t, status().CanShare)
	post("chen", "admission/ticket", request, 201)
	require.True(t, issuer.grant.CanShare)
	post("host", path, moderate("revoke_share"), 204)
	require.False(t, status().CanShare)
	post("host", path, moderate("viewer"), 204)
	require.Equal(t, "viewer", status().Role)
	post("host", path, moderate("member"), 204)
	require.Equal(t, "member", status().Role)
	post("host", path, moderate("remove"), 204)
	require.Equal(t, "removed", status().Status)
	post("chen", "admission/ticket", request, 403)
	post("chen", "admission/apply", `{"token":"`+invite.Token+`","client":"`+client+`"}`, 403)
}

type testInviteRooms struct {
	testRoomManager
	store *sfuinvite.Store
}

func (m *testInviteRooms) CreateRoom(ctx context.Context, principal, id string) (sfu.Snapshot, error) {
	s, err := m.testRoomManager.CreateRoom(ctx, principal, id)
	m.store.Register(sfuinvite.Key{RoomID: id, Generation: s.Generation}, principal)
	return s, err
}

func TestSFUInviteRoomTitles(t *testing.T) {
	h := NewHandler(nil, nil, noopAuthMW(), nil, nil, "", nil, nil)
	user := &model.User{ID: 1, Role: model.RoleSuperAdmin, Enabled: true}
	h.SetMultiUserAuthMW(middleware.InjectUser(user))
	m := &testInviteRooms{store: sfuinvite.New()}
	h.SetSFURoomManager(m)
	h.SetSFUInvitations(m.store, nil)
	router := h.Routes()
	const path = "/api/sfu/rooms/"
	for _, title := range []string{`会议\n室`, strings.Repeat("会", 65)} {
		w := sfuRequest(router, "POST", path, `{"title":"`+title+`"}`, "application/json")
		require.Equal(t, 400, w.Code)
		require.Empty(t, m.id)
	}
	w := sfuRequest(router, "POST", path, `{"title":"  会议室  "}`, "application/json")
	require.Equal(t, 201, w.Code)
	var room sfuRoomResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &room))
	require.Regexp(t, "^[a-zA-Z0-9_-]+$", room.ID)
	require.Equal(t, "会议室", room.Title)
	require.True(t, room.Host)
	w = sfuRequest(router, "POST", path, `{"id":"room","title":"周会"}`, "application/json")
	require.Equal(t, 201, w.Code)
	for _, id := range []int64{1, 2} {
		user.ID = id
		w = sfuRequest(router, "GET", path, "", "")
		require.Equal(t, 200, w.Code)
		var rooms []sfuRoomResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rooms))
		require.Len(t, rooms, 1)
		require.Equal(t, "周会", rooms[0].Title)
		require.Equal(t, id == 1, rooms[0].Host)
	}
}

func TestSFUInviteInputValidation(t *testing.T) {
	h := NewHandler(nil, nil, noopAuthMW(), nil, nil, "", nil, nil)
	h.SetMultiUserAuthMW(middleware.InjectUser(&model.User{Username: "legacy", Role: model.RoleSuperAdmin, Enabled: true}))
	h.SetSFURoomManager(&testRoomManager{})
	router := h.Routes()
	const base = "/api/sfu/"
	require.Equal(t, 503, sfuRequest(router, "POST", base+"invites/issue", "{}", "application/json").Code)
	require.Equal(t, 503, sfuRequest(router, "POST", base+"rooms/", `{"title":"会议"}`, "application/json").Code)
	h.SetSFUInvitations(sfuinvite.New(), nil)
	require.Equal(t, 403, sfuRequest(router, "POST", base+"admission/preview", "{}", "application/json").Code)
	for _, path := range []string{"invites/issue", "invites/queue", "invites/revoke", "invites/decide", "invites/moderate", "invites/qr", "admission/preview", "admission/apply", "admission/status", "admission/cancel", "admission/ticket"} {
		w := sfuRequest(router, "POST", base+path, "{}{}", "application/json")
		require.Equal(t, 400, w.Code, path)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.JSONEq(t, `{"error":"invalid request"}`, w.Body.String())
	}
	req := httptest.NewRequest("POST", "https://nvr.test:9200/", nil)
	for _, origin := range []string{"", "/", "https://nvr.test", "http://nvr.test:9200", "https://user@nvr.test:9200", "https://nvr.test:9200/", "https://nvr.test:9200?", "https://nvr.test:9200#extra"} {
		require.False(t, validSFUInviteOrigin(req, origin), origin)
	}
	require.True(t, validSFUInviteOrigin(req, "https://nvr.test:9200"))
	req.Header.Set("Origin", "https://different.test")
	require.False(t, validSFUInviteOrigin(req, "https://nvr.test:9200"))
}
