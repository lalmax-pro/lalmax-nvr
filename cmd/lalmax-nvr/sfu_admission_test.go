package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lalmax/sfu"
	"github.com/q191201771/lalmax/sfu/access"
	"github.com/stretchr/testify/require"
)

type nvrSFUAdmissionFixture struct {
	policy      *nvrSFUPolicy
	admin       *nvrSFURoomAdmin
	tickets     *nvrSFUTickets
	key         sfuinvite.Key
	owner       string
	host, guest *model.User
}

func newNVRSFUAdmissionFixture(t *testing.T) *nvrSFUAdmissionFixture {
	t.Helper()
	ctx := t.Context()
	db, err := storage.New(filepath.Join(t.TempDir(), "nvr.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	require.NoError(t, db.Init(ctx))
	createUser := func(name string, role model.Role) *model.User {
		user := &model.User{Username: name, PasswordHash: "hash", Role: role, Enabled: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
		require.NoError(t, db.CreateUser(ctx, user))
		return user
	}
	host, guest := createUser("host", model.RoleSuperAdmin), createUser("guest", model.RoleUser)
	owner := fmt.Sprintf("user:%d", host.ID)
	rooms := sfu.NewManager()
	room, err := rooms.CreateWithLimits(nvrSFURoom, nvrSFURoomLimits)
	require.NoError(t, err)
	policy := &nvrSFUPolicy{app: &App{db: db}, rooms: rooms, generation: room.Snapshot().Generation, invites: sfuinvite.New()}
	admin := newNVRSFURoomAdmin(rooms, room, policy)
	tickets := newNVRSFUTickets(policy)
	tickets.resolveRoom = admin.resolve
	snap, err := admin.CreateRoom(ctx, owner, "office")
	require.NoError(t, err)
	key := sfuinvite.Key{RoomID: snap.Key.ID, Generation: snap.Generation}
	return &nvrSFUAdmissionFixture{policy: policy, admin: admin, tickets: tickets, key: key, owner: owner, host: host, guest: guest}
}

var nvrSFUClient = strings.Repeat("a", 64)

func (f *nvrSFUAdmissionFixture) grant(t *testing.T, role string) sfuinvite.Grant {
	t.Helper()
	store := f.policy.invites
	link, err := store.Issue(f.key, f.owner, "Host", 30)
	require.NoError(t, err)
	app, err := store.Apply(link.Token, f.guest.ID, "Guest", nvrSFUClient)
	require.NoError(t, err)
	require.NoError(t, store.Decide(f.key, f.owner, app.ID, role))
	grant, err := store.Admit(app.ID, f.guest.ID, nvrSFUClient)
	require.NoError(t, err)
	return grant
}

func TestNVRSFUGuestScope(t *testing.T) {
	for _, role := range []string{"viewer", "member"} {
		t.Run(role, func(t *testing.T) {
			ctx := t.Context()
			f := newNVRSFUAdmissionFixture(t)
			defer f.policy.invites.HostJoined(f.key, f.owner)()
			grant := f.grant(t, role)
			_, err := f.tickets.IssueForRoom(ctx, f.guest, f.key.RoomID)
			require.Error(t, err)
			forged := grant
			forged.Name = "Host"
			_, err = f.tickets.IssueForGuest(ctx, forged)
			require.Error(t, err)
			token, err := f.tickets.IssueForGuest(ctx, grant)
			require.NoError(t, err)
			id, err := f.tickets.consume(ctx, token)
			require.NoError(t, err)
			require.Equal(t, "Guest", id.Participant.Name)
			_, err = f.tickets.consume(ctx, token)
			require.Error(t, err)
			_, err = f.admin.ListRooms(ctx, id.Principal)
			require.Error(t, err)
			req := access.Request{Principal: id.Principal, Room: id.Room, RoomGeneration: id.RoomGeneration, ParticipantID: id.Participant.ID}
			for _, op := range []access.Operation{access.Join, access.Subscribe, access.Unsubscribe} {
				req.Operation = op
				require.NoError(t, f.policy.Authorize(ctx, req))
			}
			req.Operation = access.Unpublish
			require.Equal(t, role == "member", f.policy.Authorize(ctx, req) == nil)
			req.Operation = access.ManageBridge
			req.TargetGroup = "sfu_" + strings.Repeat("ab", 24)
			require.Error(t, f.policy.Authorize(ctx, req))
			req.Operation = access.Publish
			for _, track := range []struct {
				kind, source, codec string
				allowed             bool
			}{
				{"video", "camera", "video/H264", role == "member"},
				{"audio", "microphone", "audio/opus", role == "member"},
				{"audio", "screen", "audio/opus", false},
				{"video", "screen", "video/H264", false},
				{"video", "camera", "video/VP8", false},
				{"video", "microphone", "video/H264", false},
			} {
				req.Kind, req.Source, req.Codec = track.kind, track.source, track.codec
				require.Equal(t, track.allowed, f.policy.Authorize(ctx, req) == nil, "%+v", track)
			}
			req.Operation = access.Join
			req.ParticipantID = "other"
			require.Error(t, f.policy.Authorize(ctx, req))
			req.ParticipantID = id.Participant.ID
			req.Room, req.RoomGeneration = nvrSFURoom, f.policy.generation
			require.Error(t, f.policy.Authorize(ctx, req))
			// Promotion must not turn an admission into an administrator's session.
			f.guest.Role = model.RoleSuperAdmin
			require.NoError(t, f.policy.app.db.UpdateUser(ctx, f.guest))
			require.NoError(t, f.policy.checkIdentity(ctx, id))
			require.Error(t, f.policy.check(ctx, id.Principal))
		})
	}
}

func TestNVRSFUGuestRevalidation(t *testing.T) {
	for _, change := range []string{"disabled", "cancelled", "recreated", "idle", "shutdown"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := newNVRSFUAdmissionFixture(t)
			release := f.policy.invites.HostJoined(f.key, f.owner)
			grant := f.grant(t, "member")
			release()
			token, err := f.tickets.IssueForGuest(ctx, grant)
			require.NoError(t, err)
			id, err := f.tickets.consume(ctx, token)
			require.NoError(t, err)
			unused, err := f.tickets.IssueForGuest(ctx, grant)
			require.NoError(t, err)
			switch change {
			case "disabled":
				f.guest.Enabled = false
				require.NoError(t, f.policy.app.db.UpdateUser(ctx, f.guest))
			case "cancelled":
				require.NoError(t, f.policy.invites.Cancel(grant.ID, grant.UserID, nvrSFUClient))
			case "recreated":
				require.NoError(t, f.admin.CloseRoom(ctx, f.owner, grant.RoomID, grant.Generation))
				_, err = f.admin.CreateRoom(ctx, f.owner, grant.RoomID)
				require.NoError(t, err)
			case "idle":
				require.NoError(t, f.admin.collectIdle(ctx, time.Nanosecond))
			case "shutdown":
				require.NoError(t, f.admin.closeAll())
			}
			if change != "disabled" {
				_, err = f.policy.invites.Check(grant.ID)
				require.Error(t, err)
			}
			require.Error(t, f.policy.checkIdentity(ctx, id))
			_, err = f.tickets.consume(ctx, unused)
			require.Error(t, err)
			_, err = f.tickets.IssueForGuest(ctx, grant)
			require.Error(t, err)
		})
	}
}

func dialNVRSFUSignaling(t *testing.T, server *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/?ticket=" + token
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": []string{server.URL}})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	_, _, err = conn.ReadMessage()
	require.NoError(t, err)
	return conn
}

func TestNVRSFUGuestSignaling(t *testing.T) {
	ctx := t.Context()
	f := newNVRSFUAdmissionFixture(t)
	server := httptest.NewServer(newNVRSFUSignaling(f.policy, f.tickets, nil))
	defer server.Close()
	online := func() bool {
		q, err := f.policy.invites.Queue(f.key, f.owner)
		return err == nil && q.Online
	}
	hostTicket, err := f.tickets.IssueForRoom(ctx, f.host, f.key.RoomID)
	require.NoError(t, err)
	require.False(t, online())
	host := dialNVRSFUSignaling(t, server, hostTicket)
	require.True(t, online())
	grant := f.grant(t, "member")
	token, err := f.tickets.IssueForGuest(ctx, grant)
	require.NoError(t, err)
	guest := dialNVRSFUSignaling(t, server, token)
	room, ok := f.policy.rooms.Get(sfu.Key{Namespace: nvrSFURoom.Namespace, ID: f.key.RoomID})
	require.True(t, ok)
	token, err = f.tickets.IssueForGuest(ctx, grant)
	require.NoError(t, err)
	duplicate, err := f.tickets.consume(ctx, token)
	require.NoError(t, err)
	_, err = access.JoinRoom(ctx, room, f.policy, duplicate.Principal, duplicate.Participant)
	require.ErrorIs(t, err, sfu.ErrParticipantExists)
	require.NoError(t, guest.Close())
	require.Eventually(t, func() bool { return len(room.Snapshot().Participants) == 1 }, time.Second, 10*time.Millisecond)
	token, err = f.tickets.IssueForGuest(ctx, grant)
	require.NoError(t, err)
	guest = dialNVRSFUSignaling(t, server, token)
	require.NoError(t, f.policy.invites.Cancel(grant.ID, grant.UserID, nvrSFUClient))
	require.NoError(t, host.Close()) // membership change triggers the snapshot filter
	require.Eventually(t, func() bool { return !online() && len(room.Snapshot().Participants) == 0 }, time.Second, 10*time.Millisecond)
	_, _, err = guest.ReadMessage()
	require.Error(t, err)
}

func TestNVRSFUGuestReconnectHalfOpen(t *testing.T) {
	f := newNVRSFUAdmissionFixture(t)
	defer f.policy.invites.HostJoined(f.key, f.owner)()
	grant := f.grant(t, "member")
	server := httptest.NewServer(newNVRSFUSignaling(f.policy, f.tickets, nil))
	defer server.Close()
	ticket := func() string {
		token, err := f.tickets.IssueForGuest(t.Context(), grant)
		require.NoError(t, err)
		return token
	}
	old := dialNVRSFUSignaling(t, server, ticket())
	// Even a real ticket must not evict a live peer on a malformed handshake.
	req, err := http.NewRequest(http.MethodGet, server.URL+"/?ticket="+ticket(), nil)
	require.NoError(t, err)
	req.Header.Set("Origin", server.URL)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "invalid")
	res, err := server.Client().Do(req)
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, 4, res.StatusCode/100)
	require.NoError(t, old.WriteJSON(map[string]string{"type": "probe", "id": "alive"}))
	var result struct{ ID string }
	require.NoError(t, old.ReadJSON(&result))
	require.Equal(t, "alive", result.ID)

	// No close frame reaches the server before the browser retries.
	dialNVRSFUSignaling(t, server, ticket())
	_, _, err = old.ReadMessage()
	require.True(t, websocket.IsCloseError(err, websocket.CloseAbnormalClosure), "%v", err)
	room, ok := f.policy.rooms.Get(sfu.Key{Namespace: nvrSFURoom.Namespace, ID: f.key.RoomID})
	require.True(t, ok)
	require.Equal(t, []sfu.Participant{{ID: grant.ID, Name: grant.Name}}, room.Snapshot().Participants)
}
