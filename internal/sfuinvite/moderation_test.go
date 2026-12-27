package sfuinvite

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLiveModeration(t *testing.T) {
	s := New()
	s.Register(office, host)
	link, err := s.Issue(office, host, "主持人", 15)
	require.NoError(t, err)
	leave := s.HostJoined(office, host)
	a, err := s.Apply(link.Token, 2, "陈", tab)
	require.NoError(t, err)
	status, err := s.Status(a.ID, 2, tab)
	require.NoError(t, err)
	require.True(t, status.HostOnline)
	leave()
	status, err = s.Status(a.ID, 2, tab)
	require.NoError(t, err)
	require.False(t, status.HostOnline)
	back := s.HostJoined(office, host)
	_, err = s.Attach(office, a.ID, func(Grant) {})
	require.ErrorIs(t, err, ErrDenied)
	require.NoError(t, s.Decide(office, host, a.ID, "member"))
	change := func(action string) error { return s.Moderate(office, host, a.ID, action) }
	require.ErrorIs(t, change("viewer"), ErrConflict)
	var changes []Grant
	detach, err := s.Attach(office, a.ID, func(g Grant) {
		live, err := s.Check(a.ID)
		require.NoError(t, err)
		require.Equal(t, live, g)
		changes = append(changes, g)
	})
	require.NoError(t, err)
	require.Len(t, changes, 1)
	_, err = s.Attach(office, a.ID, func(Grant) {})
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorIs(t, s.Moderate(office, "another", a.ID, "viewer"), ErrDenied)
	require.ErrorIs(t, s.Moderate(Key{RoomID: "office", Generation: "second"}, host, a.ID, "viewer"), ErrGone)
	require.ErrorIs(t, change("unknown"), ErrInvalid)
	require.ErrorIs(t, s.Moderate(office, host, "unknown", "member"), ErrGone)
	back()
	require.ErrorIs(t, change("viewer"), ErrConflict)
	defer s.HostJoined(office, host)()
	require.NoError(t, change("allow_share"))
	require.True(t, changes[1].CanShare)
	require.NoError(t, change("allow_share"))
	require.Len(t, changes, 2)
	require.NoError(t, change("revoke_share"))
	require.False(t, changes[2].CanShare)
	require.NoError(t, change("allow_share"))
	require.NoError(t, change("viewer"))
	require.Equal(t, "viewer", changes[4].Role)
	require.False(t, changes[4].CanShare)
	require.Equal(t, uint64(1), changes[4].CaptureRevision)
	require.NoError(t, change("viewer"))
	require.Len(t, changes, 5)
	require.ErrorIs(t, change("allow_share"), ErrConflict)
	require.NoError(t, change("member"))
	require.False(t, changes[5].CanShare)
	require.Equal(t, uint64(1), changes[5].CaptureRevision)
	detach()
	require.ErrorIs(t, change("remove"), ErrConflict)
	next, err := s.Attach(office, a.ID, func(Grant) {})
	require.NoError(t, err)
	defer next()
	detach()
	require.NoError(t, change("viewer"))
	require.Len(t, changes, 6)
}

func TestRemovalRevokesAccountOnlyForThisInvitation(t *testing.T) {
	s, link := setup(t)
	var ids []string
	var removed int
	for i := range 4 {
		client := fmt.Sprintf("%064x", i)
		a, err := s.Apply(link.Token, 2, "同名", client)
		require.NoError(t, err)
		ids = append(ids, a.ID)
		if i == 3 {
			continue
		}
		require.NoError(t, s.Decide(office, host, a.ID, "member"))
		if i == 2 {
			continue
		}
		detach, err := s.Attach(office, a.ID, func(g Grant) {
			if g.ID == "" {
				removed++
				_, err := s.Check(a.ID)
				require.ErrorIs(t, err, ErrDenied)
			}
		})
		require.NoError(t, err)
		defer detach()
	}
	require.NoError(t, s.Moderate(office, host, ids[0], "remove"))
	require.Equal(t, 2, removed)
	for i, id := range ids {
		client := fmt.Sprintf("%064x", i)
		status, err := s.Status(id, 2, client)
		require.NoError(t, err)
		require.Equal(t, "removed", status.Status)
		require.Empty(t, status.Role)
		_, err = s.Admit(id, 2, client)
		require.ErrorIs(t, err, ErrDenied)
	}
	require.ErrorIs(t, s.Decide(office, host, ids[3], "member"), ErrConflict)
	s.now = func() time.Time { return link.ExpiresAt.Add(-time.Minute) }
	_, err := s.Apply(link.Token, 2, "新设备", tab)
	require.ErrorIs(t, err, ErrDenied)
	_, err = s.Apply(link.Token, 3, "同名", tab)
	require.NoError(t, err)
	fresh, err := s.Issue(office, host, "主持人", 30)
	require.NoError(t, err)
	a, err := s.Apply(fresh.Token, 2, "陈", tab)
	require.NoError(t, err)
	require.Equal(t, "pending", a.Status)
}

func TestConcurrentChangesFollowGrantOrder(t *testing.T) {
	s, link := setup(t)
	a, err := s.Apply(link.Token, 2, "陈", tab)
	require.NoError(t, err)
	require.NoError(t, s.Decide(office, host, a.ID, "member"))
	var last Grant
	detach, err := s.Attach(office, a.ID, func(g Grant) { last = g })
	require.NoError(t, err)
	defer detach()
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if err := s.Moderate(office, host, a.ID, []string{"viewer", "member"}[i%2]); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	g, err := s.Check(a.ID)
	require.NoError(t, err)
	require.Equal(t, g, last)
}

func TestMeetingControls(t *testing.T) {
	s := New()
	s.Register(office, host)
	var oldHost, newHost bool
	leave, err := s.AttachAdmin(office, "one", host, "原主持人", func(on bool) { oldHost = on })
	require.NoError(t, err)
	defer leave()
	other, err := s.AttachAdmin(office, "two", "user:9", "管理员", func(on bool) { newHost = on })
	require.NoError(t, err)
	defer other()
	link, err := s.Issue(office, host, "原主持人", 15)
	require.NoError(t, err)
	require.NoError(t, s.Moderate(office, host, "", "lock"))
	_, err = s.Apply(link.Token, 2, "guest", tab)
	require.ErrorIs(t, err, ErrLocked)
	require.NoError(t, s.Moderate(office, host, "", "unlock"))
	a, err := s.Apply(link.Token, 2, "guest", tab)
	require.NoError(t, err)
	require.NoError(t, s.Decide(office, host, a.ID, "member"))
	var grant Grant
	detach, err := s.Attach(office, a.ID, func(g Grant) { grant = g })
	require.NoError(t, err)
	defer detach()
	require.NoError(t, s.RaiseHand(a.ID, 2, tab, true))
	require.True(t, grant.HandRaised)
	require.ErrorIs(t, s.RaiseHand(a.ID, 3, tab, false), ErrDenied)
	require.NoError(t, s.Moderate(office, host, "", "mute_all"))
	require.True(t, grant.MicBlocked)
	require.Equal(t, "member", grant.Role)
	require.ErrorIs(t, s.Moderate(office, host, a.ID, "transfer"), ErrConflict)
	require.NoError(t, s.Moderate(office, host, "two", "transfer"))
	require.True(t, newHost)
	require.False(t, oldHost)
	leave()
	require.ErrorIs(t, s.Moderate(office, host, "", "release_all"), ErrDenied)
	require.NoError(t, s.Moderate(office, "user:9", "", "release_all"))
	require.False(t, grant.MicBlocked)
	require.EqualValues(t, 1, grant.MicRevision)
}

func TestAssistantScopeAndOfflineHost(t *testing.T) {
	s := New()
	s.Register(office, host)
	link, err := s.Issue(office, host, "主持人", 15)
	require.NoError(t, err)
	leave := s.HostJoined(office, host)
	a, err := s.Apply(link.Token, 2, "协助者", tab)
	require.NoError(t, err)
	require.NoError(t, s.Decide(office, host, a.ID, "member"))
	detach, err := s.Attach(office, a.ID, func(Grant) {})
	require.NoError(t, err)
	call := func(op, target, act string) error { _, err := s.Assist(a.ID, 2, tab, op, target, act); return err }
	require.ErrorIs(t, call("queue", "", ""), ErrDenied)
	require.NoError(t, s.Moderate(office, host, a.ID, "cohost"))
	_, err = s.Assist(a.ID, 3, tab, "queue", "", "")
	require.ErrorIs(t, err, ErrDenied)
	leave()
	b, err := s.Apply(link.Token, 3, "成员", tab)
	require.NoError(t, err)
	require.NoError(t, call("decide", b.ID, "member"))
	_, err = s.Attach(office, b.ID, func(Grant) {})
	require.NoError(t, err)
	require.NoError(t, call("moderate", b.ID, "block_camera"))
	g, err := s.Check(b.ID)
	require.NoError(t, err)
	require.True(t, g.CameraBlocked)
	require.NoError(t, call("moderate", b.ID, "mute"))
	require.NoError(t, call("moderate", "", "mute_all"))
	require.NoError(t, call("moderate", "", "release_all"))
	limited, _ := s.Check(b.ID)
	require.True(t, limited.MicBlocked)
	require.False(t, g.MicBlocked)
	for _, action := range []string{"transfer", "cohost", "remove", "allow_camera"} {
		require.ErrorIs(t, call("moderate", b.ID, action), ErrDenied)
	}
	detach()
	require.ErrorIs(t, call("queue", "", ""), ErrDenied)
}
