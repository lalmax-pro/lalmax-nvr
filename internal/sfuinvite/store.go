// Package sfuinvite manages access to one generation of a temporary SFU room.
package sfuinvite

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrDenied   = errors.New("invitation access denied")
	ErrInvalid  = errors.New("invalid invitation request")
	ErrGone     = errors.New("invitation or meeting expired")
	ErrLimit    = errors.New("meeting application limit reached")
	ErrConflict = errors.New("host unavailable or application already resolved")
)

const (
	pendingTTL      = 5 * time.Minute
	grantIdleTTL    = 10 * time.Minute
	resultTTL       = 2 * time.Minute
	maxApplications = 128
	maxPerAccount   = 8
)

type Key struct {
	RoomID     string `json:"room_id"`
	Generation string `json:"generation"`
}
type Room struct {
	Key
	Title    string `json:"title"`
	HostName string `json:"host_name"`
}
type Invitation struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}
type Application struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Role       string    `json:"role,omitempty"`
	CanShare   bool      `json:"can_share,omitempty"`
	HostOnline bool      `json:"host_online"`
	CreatedAt  time.Time `json:"created_at"`
}
type Queue struct {
	Locked    bool          `json:"locked,omitempty"`
	Muted     bool          `json:"muted,omitempty"`
	ExpiresAt *time.Time    `json:"expires_at,omitempty"`
	Pending   []Application `json:"pending"`
	Online    bool          `json:"online"`
}
type Grant struct {
	HandRaised, MicBlocked, CameraBlocked, CoHost bool
	CameraRevision                                uint64
	MicRevision                                   uint64
	Key
	UserID          int64
	Role, Name, ID  string
	CanShare        bool
	CaptureRevision uint64
}

type meeting struct {
	locked, muted bool
	admins        map[string]administrator
	Room
	owner    string
	hosts    int
	digest   [32]byte
	expiry   time.Time
	requests map[string]*request
	blocked  map[int64]bool
	dispatch sync.Mutex
}
type request struct {
	individualMute                          bool
	hand, micBlocked, cameraBlocked, coHost bool
	cameraRevision                          uint64
	micRevision                             uint64
	Application
	user            int64
	client          [32]byte
	until           time.Time
	apply           func(Grant)
	captureRevision uint64
}

// The room manager bounds meetings and removes them on close or idle collection.
// A single lock orders admission decisions against link rotation and teardown.
type Store struct {
	mu    sync.Mutex
	rooms map[Key]*meeting
	now   func() time.Time
}

func New() *Store {
	return &Store{rooms: make(map[Key]*meeting), now: time.Now}
}

func (s *Store) Register(key Key, owner string) {
	if key.RoomID == "" || key.RoomID == "default" || key.Generation == "" || owner == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rooms[key] == nil {
		s.rooms[key] = &meeting{Room: Room{Key: key, Title: key.RoomID}, owner: owner, requests: make(map[string]*request)}
	}
}

func (s *Store) Remove(key Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rooms, key)
}

func (s *Store) Describe(key Key, principal string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.rooms[key]; m != nil {
		return m.Title, m.owner == principal
	}
	return key.RoomID, false
}

func (s *Store) owned(key Key, owner string) (*meeting, error) {
	m := s.rooms[key]
	if m == nil {
		return nil, ErrGone
	}
	if m.owner != owner {
		return nil, ErrDenied
	}
	return m, nil
}

func (s *Store) SetTitle(key Key, owner, title string) error {
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > 64 {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.owned(key, owner)
	if err != nil {
		return err
	}
	m.Title = title
	return nil
}

func (s *Store) HostJoined(key Key, principal string) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.owned(key, principal)
	if err != nil {
		return func() {}
	}
	m.hosts++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		m.hosts--
	})
}

func randomHex(size int) string {
	b := make([]byte, size)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *meeting) revoke(now time.Time) {
	m.expiry = time.Time{}
	m.blocked = nil
	m.digest = [32]byte{}
	for _, r := range m.requests {
		if r.Status == "pending" {
			r.finish("cancelled", now)
		}
	}
}

func (s *Store) Issue(key Key, owner, hostName string, minutes int) (Invitation, error) {
	if minutes != 15 && minutes != 30 && minutes != 60 {
		return Invitation{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.owned(key, owner)
	if err != nil {
		return Invitation{}, err
	}
	now := s.now()
	m.revoke(now)
	token := randomHex(32)
	m.digest = sha256.Sum256([]byte(token))
	m.expiry = now.Add(time.Duration(minutes) * time.Minute)
	m.HostName = hostName
	return Invitation{Token: token, ExpiresAt: m.expiry}, nil
}

func (s *Store) Revoke(key Key, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.owned(key, owner)
	if err != nil {
		return err
	}
	m.revoke(s.now())
	return nil
}

func (s *Store) invited(token string, now time.Time) (*meeting, error) {
	if len(token) != 64 {
		return nil, ErrInvalid
	}
	digest := sha256.Sum256([]byte(token))
	for _, m := range s.rooms {
		if m.expiry.After(now) && m.digest == digest {
			return m, nil
		}
	}
	return nil, ErrGone
}

func (s *Store) Preview(token string) (Room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.invited(token, s.now())
	if err != nil {
		return Room{}, err
	}
	return m.Room, nil
}

func (r *request) finish(status string, now time.Time) {
	r.Status = status
	r.Role = ""
	r.CanShare = false
	r.until = now.Add(resultTTL)
}

func (m *meeting) prune(now time.Time) {
	for id, r := range m.requests {
		if r.until.After(now) {
			continue
		}
		if r.Status == "pending" || r.Status == "approved" {
			r.finish("expired", now)
		} else {
			delete(m.requests, id)
		}
	}
}

func (m *meeting) application(a Application) Application {
	a.HostOnline = m.online()
	return a
}

func (s *Store) Queue(key Key, owner string) (Queue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.moderator(key, owner)
	if err != nil {
		return Queue{}, err
	}
	now := s.now()
	m.prune(now)
	q := Queue{Locked: m.locked, Muted: m.muted, Online: m.online(), Pending: []Application{}}
	if m.expiry.After(now) {
		expires := m.expiry
		q.ExpiresAt = &expires
	}
	for _, r := range m.requests {
		if r.Status == "pending" {
			q.Pending = append(q.Pending, m.application(r.Application))
		}
	}
	sort.Slice(q.Pending, func(i, j int) bool { return q.Pending[i].CreatedAt.Before(q.Pending[j].CreatedAt) })
	return q, nil
}

func (s *Store) Apply(token string, userID int64, name, client string) (Application, error) {
	if userID <= 0 {
		return Application{}, ErrDenied
	}
	if len(client) != 64 {
		return Application{}, ErrInvalid
	}
	if _, err := hex.DecodeString(client); err != nil {
		return Application{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	m, err := s.invited(token, now)
	if err != nil {
		return Application{}, err
	}
	if m.blocked[userID] {
		return Application{}, ErrDenied
	}
	m.prune(now)
	digest := sha256.Sum256([]byte(client))
	count := 0
	for _, r := range m.requests {
		if r.user != userID {
			continue
		}
		count++
		if r.client == digest && (r.Status == "pending" || r.Status == "approved") {
			return m.application(r.Application), nil
		}
	}
	if m.locked {
		return Application{}, ErrLocked
	}
	if !m.online() {
		return Application{}, ErrConflict
	}
	if count >= maxPerAccount || len(m.requests) >= maxApplications {
		return Application{}, ErrLimit
	}
	until := now.Add(pendingTTL)
	if until.After(m.expiry) {
		until = m.expiry
	}
	a := Application{ID: randomHex(16), Name: name, Status: "pending", CreatedAt: now}
	m.requests[a.ID] = &request{Application: a, user: userID, client: digest, until: until}
	return m.application(a), nil
}

func (s *Store) Decide(key Key, owner, id, decision string) error {
	if decision != "member" && decision != "viewer" && decision != "deny" {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.moderator(key, owner)
	if err != nil {
		return err
	}
	now := s.now()
	m.prune(now)
	r := m.requests[id]
	if r == nil {
		return ErrGone
	}
	if r.Status != "pending" || !m.online() {
		return ErrConflict
	}
	if decision == "deny" {
		r.finish("denied", now)
	} else {
		r.Status = "approved"
		r.Role = decision
		r.micBlocked = m.muted
		r.until = now.Add(grantIdleTTL)
	}
	return nil
}

func (s *Store) find(id string) (*meeting, *request, error) {
	now := s.now()
	for _, m := range s.rooms {
		if r := m.requests[id]; r != nil {
			if !r.until.After(now) {
				m.prune(now)
				if m.requests[id] == nil {
					return nil, nil, ErrGone
				}
			}
			return m, r, nil
		}
	}
	return nil, nil, ErrGone
}

func (s *Store) applicant(id string, userID int64, client string) (*meeting, *request, error) {
	m, r, err := s.find(id)
	if err != nil {
		return nil, nil, err
	}
	if userID != r.user || sha256.Sum256([]byte(client)) != r.client {
		return nil, nil, ErrDenied
	}
	return m, r, nil
}

func (s *Store) Status(id string, userID int64, client string) (Application, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, r, err := s.applicant(id, userID, client)
	if err != nil {
		return Application{}, err
	}
	return m.application(r.Application), nil
}

func (s *Store) Cancel(id string, userID int64, client string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, r, err := s.applicant(id, userID, client)
	if err != nil {
		return err
	}
	if r.Status == "pending" || r.Status == "approved" {
		r.finish("cancelled", s.now())
	}
	return nil
}

func (s *Store) grant(m *meeting, r *request) (Grant, error) {
	if r.Status != "approved" {
		return Grant{}, ErrDenied
	}
	r.until = s.now().Add(grantIdleTTL)
	return m.grantFor(r), nil
}

func (s *Store) Admit(id string, userID int64, client string) (Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, r, err := s.applicant(id, userID, client)
	if err != nil {
		return Grant{}, err
	}
	return s.grant(m, r)
}

// Check is for trusted signaling paths after Admit verified both account and client.
func (s *Store) Check(id string) (Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, r, err := s.find(id)
	if err != nil {
		return Grant{}, err
	}
	return s.grant(m, r)
}

// Helpers below are called with the store mutex held. A delegated role is
// scoped to the current attached application and never an NVR principal.
func (m *meeting) online() bool {
	if m.hosts > 0 {
		return true
	}
	for _, r := range m.requests {
		if r.Status == "approved" && r.coHost && r.apply != nil {
			return true
		}
	}
	return false
}
func (s *Store) moderator(key Key, principal string) (*meeting, error) {
	m, err := s.owned(key, principal)
	if err == nil || !strings.HasPrefix(principal, "assist:") {
		return m, err
	}
	m = s.rooms[key]
	if m == nil {
		return nil, ErrGone
	}
	r := m.requests[strings.TrimPrefix(principal, "assist:")]
	if r == nil || !r.until.After(s.now()) || !r.coHost || r.Role != "member" || r.Status != "approved" || r.apply == nil {
		return nil, ErrDenied
	}
	return m, nil
}

// Assist verifies the account and browser binding, then authorizes the operation
// again under the room lock so a detached or revoked device cannot act.
func (s *Store) Assist(id string, user int64, client, operation, target, action string) (Queue, error) {
	g, err := s.Admit(id, user, client)
	if err != nil {
		return Queue{}, err
	}
	if !g.CoHost {
		return Queue{}, ErrDenied
	}
	principal := "assist:" + g.ID
	switch operation {
	case "queue":
		return s.Queue(g.Key, principal)
	case "decide":
		return Queue{}, s.Decide(g.Key, principal, target, action)
	case "moderate":
		return Queue{}, s.Moderate(g.Key, principal, target, action)
	default:
		return Queue{}, ErrDenied
	}
}
