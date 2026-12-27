package sfuinvite

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const host = "user:1"

var office = Key{RoomID: "office", Generation: "first"}
var tab = strings.Repeat("ab", 32)

func setup(t *testing.T) (*Store, Invitation) {
	t.Helper()
	s := New()
	s.Register(office, host)
	t.Cleanup(s.HostJoined(office, host))
	invite, err := s.Issue(office, host, "林青", 30)
	require.NoError(t, err)
	return s, invite
}

func TestScopeAndOwnership(t *testing.T) {
	s := New()
	other := Key{RoomID: "default", Generation: "base"}
	s.Register(other, host)
	_, err := s.Issue(other, host, "", 15)
	require.ErrorIs(t, err, ErrGone)
	title, ok := s.Describe(other, host)
	require.Equal(t, "default", title)
	require.False(t, ok)
	s.Register(office, host)
	s.Register(office, "user:2")
	require.ErrorIs(t, s.SetTitle(office, host, " "), ErrInvalid)
	require.ErrorIs(t, s.SetTitle(office, "user:2", "title"), ErrDenied)
	require.NoError(t, s.SetTitle(office, host, " 班组会议 "))
	title, ok = s.Describe(office, host)
	require.Equal(t, "班组会议", title)
	require.True(t, ok)
	_, err = s.Issue(office, host, "", 1)
	require.ErrorIs(t, err, ErrInvalid)
	_, err = s.Issue(office, "user:2", "", 30)
	require.ErrorIs(t, err, ErrDenied)
	invite, err := s.Issue(office, host, "主持人", 15)
	require.NoError(t, err)
	require.Len(t, invite.Token, 64)
	r, err := s.Preview(invite.Token)
	require.NoError(t, err)
	require.Equal(t, Room{Key: office, Title: title, HostName: "主持人"}, r)
	_, err = s.Preview("bad")
	require.ErrorIs(t, err, ErrInvalid)
	_, err = s.Queue(office, "user:2")
	require.ErrorIs(t, err, ErrDenied)
	require.ErrorIs(t, s.Revoke(office, "user:2"), ErrDenied)
	s.HostJoined(office, "user:2")()
	_, err = s.Apply(invite.Token, 3, "陈", tab)
	require.ErrorIs(t, err, ErrConflict)
	first := s.HostJoined(office, host)
	second := s.HostJoined(office, host)
	first()
	first()
	a, err := s.Apply(invite.Token, 3, "陈", tab)
	require.NoError(t, err)
	second()
	require.ErrorIs(t, s.Decide(office, host, a.ID, "member"), ErrConflict)
	q, err := s.Queue(office, host)
	require.NoError(t, err)
	require.False(t, q.Online)
	require.True(t, a.HostOnline)
	a.HostOnline = false
	require.Equal(t, []Application{a}, q.Pending)
	require.Equal(t, invite.ExpiresAt, *q.ExpiresAt)
	q.Pending[0].Role = "viewer"
	*q.ExpiresAt = time.Time{}
	require.NoError(t, s.Revoke(office, host))
	a, err = s.Status(a.ID, 3, tab)
	require.NoError(t, err)
	require.Equal(t, "cancelled", a.Status)
	require.Empty(t, a.Role)
}

func TestAdmissionBindsRoomAccountAndTab(t *testing.T) {
	s, invite := setup(t)
	_, err := s.Apply(invite.Token, 0, "", tab)
	require.ErrorIs(t, err, ErrDenied)
	for _, bad := range []string{"", strings.Repeat("z", 64)} {
		_, err = s.Apply(invite.Token, 2, "", bad)
		require.ErrorIs(t, err, ErrInvalid)
	}
	a, err := s.Apply(invite.Token, 2, "陈", tab)
	require.NoError(t, err)
	again, err := s.Apply(invite.Token, 2, "changed", tab)
	require.NoError(t, err)
	require.Equal(t, a, again)
	_, err = s.Admit(a.ID, 2, tab)
	require.ErrorIs(t, err, ErrDenied)
	require.ErrorIs(t, s.Decide(office, "user:3", a.ID, "member"), ErrDenied)
	require.ErrorIs(t, s.Decide(office, host, a.ID, "super_admin"), ErrInvalid)
	require.ErrorIs(t, s.Decide(office, host, "gone", "deny"), ErrGone)
	require.NoError(t, s.Decide(office, host, a.ID, "viewer"))
	require.ErrorIs(t, s.Decide(office, host, a.ID, "member"), ErrConflict)
	for _, wrong := range []struct {
		user   int64
		client string
	}{{3, tab}, {2, strings.Repeat("12", 32)}} {
		_, err = s.Status(a.ID, wrong.user, wrong.client)
		require.ErrorIs(t, err, ErrDenied)
		require.ErrorIs(t, s.Cancel(a.ID, wrong.user, wrong.client), ErrDenied)
		_, err = s.Admit(a.ID, wrong.user, wrong.client)
		require.ErrorIs(t, err, ErrDenied)
	}
	b, err := s.Apply(invite.Token, 3, "B", tab)
	require.NoError(t, err)
	require.NoError(t, s.Decide(office, host, b.ID, "deny"))
	denied, err := s.Status(b.ID, 3, tab)
	require.NoError(t, err)
	require.Equal(t, "denied", denied.Status)
	_, err = s.Check(b.ID)
	require.ErrorIs(t, err, ErrDenied)
	require.NoError(t, s.Revoke(office, host))
	grant, err := s.Admit(a.ID, 2, tab)
	require.NoError(t, err)
	require.Equal(t, Grant{Key: office, Role: "viewer", UserID: 2, Name: "陈", ID: a.ID}, grant)
	require.NoError(t, s.Cancel(a.ID, 2, tab))
	_, err = s.Check(a.ID)
	require.ErrorIs(t, err, ErrDenied)
}

func TestRotateAndRecreate(t *testing.T) {
	s, invite := setup(t)
	a, err := s.Apply(invite.Token, 2, "已批准", tab)
	require.NoError(t, err)
	require.NoError(t, s.Decide(office, host, a.ID, "member"))
	b, err := s.Apply(invite.Token, 3, "待批准", tab)
	require.NoError(t, err)
	fresh, err := s.Issue(office, host, "", 60)
	require.NoError(t, err)
	_, err = s.Apply(invite.Token, 4, "", tab)
	require.ErrorIs(t, err, ErrGone)
	require.ErrorIs(t, s.Decide(office, host, b.ID, "member"), ErrConflict)
	_, err = s.Check(a.ID)
	require.NoError(t, err)
	s.Remove(office)
	s.Register(Key{RoomID: office.RoomID, Generation: "second"}, host)
	_, err = s.Preview(fresh.Token)
	require.ErrorIs(t, err, ErrGone)
	_, err = s.Check(a.ID)
	require.ErrorIs(t, err, ErrGone)
	_, err = s.Admit(a.ID, 2, tab)
	require.ErrorIs(t, err, ErrGone)
}

func TestAccountCannotFillRoomQueue(t *testing.T) {
	s, invite := setup(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	first, err := s.Apply(invite.Token, 2, "陈", tab)
	require.NoError(t, err)
	for i := 1; i < 8; i++ {
		client := fmt.Sprintf("%064x", i)
		a, err := s.Apply(invite.Token, 2, "陈", client)
		require.NoError(t, err)
		require.NoError(t, s.Cancel(a.ID, 2, client))
	}
	_, err = s.Apply(invite.Token, 2, "陈", strings.Repeat("f", 64))
	require.ErrorIs(t, err, ErrLimit)
	again, err := s.Apply(invite.Token, 2, "陈", tab)
	require.NoError(t, err)
	require.Equal(t, first, again)
	_, err = s.Apply(invite.Token, 3, "王", tab)
	require.NoError(t, err)
	now = now.Add(resultTTL)
	_, err = s.Apply(invite.Token, 2, "陈", strings.Repeat("f", 64))
	require.NoError(t, err)
}

func TestExpiryAndLimits(t *testing.T) {
	s, invite := setup(t)
	now := invite.ExpiresAt.Add(-3 * time.Minute)
	s.now = func() time.Time { return now }
	for i := range maxApplications {
		_, err := s.Apply(invite.Token, int64(i+2), "", tab)
		require.NoError(t, err)
		now = now.Add(time.Millisecond)
	}
	_, err := s.Apply(invite.Token, 999, "", tab)
	require.ErrorIs(t, err, ErrLimit)
	q, err := s.Queue(office, host)
	require.NoError(t, err)
	require.Len(t, q.Pending, maxApplications)
	require.True(t, q.Pending[0].CreatedAt.Before(q.Pending[1].CreatedAt))
	first, second := q.Pending[0].ID, q.Pending[1].ID
	require.NoError(t, s.Decide(office, host, first, "member"))
	now = invite.ExpiresAt
	_, err = s.Preview(invite.Token)
	require.ErrorIs(t, err, ErrGone)
	a, err := s.Status(second, 3, tab)
	require.NoError(t, err)
	require.Equal(t, "expired", a.Status)
	g, err := s.Check(first)
	require.NoError(t, err)
	require.Equal(t, "member", g.Role)
	now = now.Add(resultTTL)
	_, err = s.Status(second, 3, tab)
	require.ErrorIs(t, err, ErrGone)
	now = now.Add(grantIdleTTL)
	_, err = s.Check(first)
	require.ErrorIs(t, err, ErrDenied)
}

func TestConcurrentApplicantsAndDecisions(t *testing.T) {
	s, invite := setup(t)
	var wg sync.WaitGroup
	ids := make(chan string, 24)
	for i := range cap(ids) {
		wg.Go(func() {
			a, err := s.Apply(invite.Token, 2, fmt.Sprint(i), tab)
			if err != nil {
				t.Error(err)
			}
			ids <- a.ID
		})
	}
	wg.Wait()
	close(ids)
	id := <-ids
	for other := range ids {
		require.Equal(t, id, other)
	}
	winners := make(chan string, 3)
	for _, decision := range []string{"viewer", "member", "deny"} {
		wg.Go(func() {
			if err := s.Decide(office, host, id, decision); err == nil {
				winners <- decision
			} else if err != ErrConflict {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	require.Len(t, winners, 1)
}
