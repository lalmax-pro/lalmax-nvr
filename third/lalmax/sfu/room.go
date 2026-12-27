// Package sfu contains the media-independent state of SFU rooms.
package sfu

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/q191201771/lalmax/sfu/rtpforward"
)

var (
	ErrStaleSession         = errors.New("sfu: stale participant session")
	ErrInvalidWatchBuffer   = errors.New("sfu: invalid watch buffer")
	ErrInvalidLimits        = errors.New("sfu: invalid room limits")
	ErrPublicationLimit     = errors.New("sfu: publication limit reached")
	ErrSubscriptionLimit    = errors.New("sfu: subscription limit reached")
	ErrWatcherLimit         = errors.New("sfu: watcher limit reached")
	ErrInvalidID            = errors.New("sfu: empty identifier")
	ErrRoomExists           = errors.New("sfu: room already exists")
	ErrRoomConfigMismatch   = errors.New("sfu: existing room limits differ")
	ErrInvalidIdleTimeout   = errors.New("sfu: invalid idle timeout")
	ErrRoomNotFound         = errors.New("sfu: room not found")
	ErrRoomClosed           = errors.New("sfu: room closed")
	ErrParticipantExists    = errors.New("sfu: participant already exists")
	ErrParticipantNotFound  = errors.New("sfu: participant not found")
	ErrRoomFull             = errors.New("sfu: room full")
	ErrPublicationNotFound  = errors.New("sfu: publication not found")
	ErrSubscriptionExists   = errors.New("sfu: subscription already exists")
	ErrSubscriptionNotFound = errors.New("sfu: subscription not found")
	ErrOwnPublication       = errors.New("sfu: cannot subscribe to own publication")
)

// Key identifies a room within a namespace.
type Key struct{ Namespace, ID string }

// Participant contains identity supplied by the authorized caller.
type Participant struct {
	CameraBlocked   bool   `json:",omitempty"`
	CameraRevision  uint64 `json:",omitempty"`
	CoHost          bool   `json:",omitempty"`
	MicBlocked      bool   `json:",omitempty"`
	MicRevision     uint64 `json:",omitempty"`
	HandRaised      bool   `json:",omitempty"`
	ID, Name        string
	CaptureRevision uint64 `json:",omitempty"`
	Role            string `json:",omitempty"`
	CanShare        bool   `json:",omitempty"`
	Self            bool   `json:",omitempty"`
	Microphone      string `json:",omitempty"`
	Camera          string `json:",omitempty"`
}

// Snapshot is an independent copy of room membership at one instant.
type Snapshot struct {
	Recording              *RecordingInfo `json:",omitempty"`
	Key                    Key
	Generation             string
	Sequence               uint64
	Participants           []Participant
	Closed                 bool
	Publications           []Publication
	Subscriptions          []Subscription
	SubscriptionLimit      int `json:",omitempty"`
	VideoSubscriptionLimit int `json:",omitempty"`
}

// Manager owns room instances. Authentication is the caller's responsibility.
type Manager struct {
	mu    sync.Mutex
	rooms map[Key]*Room
}

func NewManager() *Manager { return &Manager{rooms: make(map[Key]*Room)} }

// RoomLimits specifies per-room resource limits. Zero means unlimited.
type RoomLimits struct {
	MaxParticipants               int
	MaxPublicationsPerParticipant int
	MaxSubscriptions              int
	MaxVideoSubscriptions         int
	MaxWatchers                   int
	SingleScreen                  bool
}

// Create atomically creates a room with a participant limit.
func (m *Manager) Create(key Key, limit int) (*Room, error) {
	if limit < 0 {
		return nil, ErrInvalidID
	}
	return m.CreateWithLimits(key, RoomLimits{MaxParticipants: limit})
}

// CreateWithLimits creates a room with atomic limits; zero means unlimited.
func (m *Manager) CreateWithLimits(key Key, limits RoomLimits) (*Room, error) {
	r, _, err := m.getOrCreate(key, limits, false)
	return r, err
}

// GetOrCreateWithLimits atomically creates one room per key. The caller must
// authorize room creation and joining; this method provides no policy. A
// different limits configuration is rejected rather than silently ignored.
func (m *Manager) GetOrCreateWithLimits(key Key, limits RoomLimits) (*Room, bool, error) {
	return m.getOrCreate(key, limits, true)
}

func (m *Manager) getOrCreate(key Key, limits RoomLimits, allowExisting bool) (*Room, bool, error) {
	if key.Namespace == "" || key.ID == "" {
		return nil, false, ErrInvalidID
	}
	if limits.MaxParticipants < 0 || limits.MaxPublicationsPerParticipant < 0 || limits.MaxVideoSubscriptions < 0 || limits.MaxSubscriptions < 0 || limits.MaxWatchers < 0 {
		return nil, false, ErrInvalidLimits
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rooms == nil {
		m.rooms = make(map[Key]*Room)
	}
	if existing, ok := m.rooms[key]; ok {
		if !allowExisting {
			return nil, false, ErrRoomExists
		}
		if existing.limits != limits {
			return nil, false, ErrRoomConfigMismatch
		}
		return existing, false, nil
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, false, err
	}
	r := &Room{key: key, generation: hex.EncodeToString(id[:]), limit: limits.MaxParticipants, limits: limits, idleSince: time.Now(), participants: make(map[string]Participant), sessions: make(map[string]string), publications: make(map[string]Publication), subscriptions: make(map[subscriptionKey]Subscription)}
	m.rooms[key] = r
	return r, true, nil
}

// CollectedRoom identifies the exact generation removed by idle collection.
type CollectedRoom struct {
	Key        Key
	Generation string
}

// CollectIdle closes rooms that have had no participants for at least ttl.
// Callers own scheduling and must separately authorize room creation. A join
// racing collection either succeeds before collection or receives ErrRoomClosed
// and can retry against a new generation. ttl must be positive.
func (m *Manager) CollectIdle(ttl time.Duration) ([]CollectedRoom, error) {
	if ttl <= 0 {
		return nil, ErrInvalidIdleTimeout
	}
	return m.collectIdleAt(time.Now(), ttl), nil
}

// CloseIfIdle atomically checks the exact room generation and removes it only
// after it has had no participants for ttl. A concurrent join either succeeds
// first, keeping the room alive, or observes a closed room.
func (m *Manager) CloseIfIdle(key Key, generation string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidIdleTimeout
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rooms[key]
	if !ok || r.generation != generation {
		return false, ErrRoomNotFound
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(r.participants) != 0 || r.idleSince.IsZero() || time.Since(r.idleSince) < ttl {
		return false, nil
	}
	r.closeLocked()
	delete(m.rooms, key)
	return true, nil
}

func (m *Manager) collectIdleAt(now time.Time, ttl time.Duration) []CollectedRoom {
	m.mu.Lock()
	defer m.mu.Unlock()
	var collected []CollectedRoom
	for key, room := range m.rooms {
		room.mu.Lock()
		if !room.closed && len(room.participants) == 0 && !room.idleSince.IsZero() && now.Sub(room.idleSince) >= ttl {
			room.closeLocked()
			delete(m.rooms, key)
			collected = append(collected, CollectedRoom{Key: key, Generation: room.generation})
		}
		room.mu.Unlock()
	}
	return collected
}
func (m *Manager) Get(key Key) (*Room, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rooms[key]
	return r, ok
}

// Close removes and closes only the specified instance, protecting a newly
// created room from delayed cleanup of an older generation.
func (m *Manager) Close(key Key, generation string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rooms[key]
	if !ok || r.generation != generation {
		return ErrRoomNotFound
	}
	r.close()
	delete(m.rooms, key)
	return nil
}

// RecordingInfo intentionally omits the private output stream and playback credentials.
type RecordingInfo struct {
	Interrupted   bool `json:",omitempty"`
	PublicationID string
	StartedAt     int64
}

// BeginRecording reserves one recording per room generation. Its release
// function can only clear the reservation it acquired.
func (r *Room) BeginRecording(publication string) (progress func(bool), release func(), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.publications[publication]
	if !ok || !p.RTPReady || p.Kind != "video" || r.closed {
		return nil, nil, ErrPublicationNotFound
	}
	if r.recording != nil {
		return nil, nil, ErrPublicationLimit
	}
	rec := &RecordingInfo{PublicationID: publication}
	r.recording = rec
	r.notify("recording_changed")
	progress = func(writing bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !r.closed && r.recording == rec && (rec.StartedAt == 0 && writing || rec.Interrupted == writing) {
			rec.Interrupted = !writing
			if writing && rec.StartedAt == 0 {
				rec.StartedAt = time.Now().UnixMilli()
			}
			r.notify("recording_changed")
		}
	}
	return progress, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.recording == rec {
			r.recording = nil
			if !r.closed {
				r.notify("recording_changed")
			}
		}
	}, nil
}

type Room struct {
	recording        *RecordingInfo
	mu               sync.Mutex
	key              Key
	generation       string
	limit            int
	limits           RoomLimits
	closed           bool
	idleSince        time.Time
	participants     map[string]Participant
	sessions         map[string]string
	publications     map[string]Publication
	subscriptions    map[subscriptionKey]Subscription
	sequence         uint64
	watchers         map[chan Event]bool
	rtpPublications  map[string]*rtpforward.LayeredFanout
	videoFocus       map[string]string
	lowData          map[string]bool
	rtpSubscriptions map[subscriptionKey]*rtpforward.LayeredSubscriber
	senderReports    map[string]map[uint32]SenderReport
}

// Join adds a participant. Connection handlers should use JoinSession and
// LeaveSession to protect a replacement from stale disconnect callbacks.
func (r *Room) Join(p Participant) error {
	_, err := r.JoinSession(p)
	return err
}

// JoinSession returns a unique local generation for conditional cleanup. It is
// not an authentication credential and must not be used to authorize actions.
func (r *Room) JoinSession(p Participant) (string, error) {
	if p.ID == "" {
		return "", ErrInvalidID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", ErrRoomClosed
	}
	if _, ok := r.participants[p.ID]; ok {
		return "", ErrParticipantExists
	}
	if r.limit > 0 && len(r.participants) >= r.limit {
		return "", ErrRoomFull
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	session := hex.EncodeToString(id[:])
	r.sessions[p.ID] = session
	r.participants[p.ID] = p
	r.idleSince = time.Time{}
	r.notify("participant_joined")
	return session, nil
}

type ParticipantAccess struct {
	CameraBlocked, CoHost  bool
	CameraRevision         uint64
	MicBlocked, HandRaised bool
	MicRevision            uint64
	Role                   string
	CanPublish, CanShare   bool
	CaptureRevision        uint64
}

// SetSessionAccess removes disallowed publications and updates the participant
// in one event. The caller owns authorization and future publish checks.
func (r *Room) SetSessionAccess(id, session string, access ParticipantAccess) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkSessionLocked(id, session); err != nil {
		return nil, err
	}
	p := r.participants[id]
	p.CameraBlocked, p.CameraRevision, p.CoHost = access.CameraBlocked, access.CameraRevision, access.CoHost
	if access.CameraBlocked {
		p.Camera = "off"
	}
	p.MicBlocked, p.MicRevision, p.HandRaised = access.MicBlocked, access.MicRevision, access.HandRaised
	if access.MicBlocked {
		p.Microphone = "off"
	}
	p.Role, p.CanShare, p.CaptureRevision = access.Role, access.CanShare, access.CaptureRevision
	if !access.CanPublish {
		p.Microphone, p.Camera = "off", "off"
	}
	var removed []string
	for pubID, pub := range r.publications {
		if pub.ParticipantID == id && (!access.CanPublish || (pub.Source == "camera" && access.CameraBlocked) || (pub.Source == "microphone" && access.MicBlocked) || (pub.Source == "screen" && !access.CanShare)) {
			r.removePublication(pubID)
			removed = append(removed, pubID)
		}
	}
	if len(removed) > 0 || p != r.participants[id] {
		r.participants[id] = p
		r.notify("participant_updated")
	}
	return removed, nil
}

// SetSessionDevices records self-reported capture state, never permissions.
func (r *Room) SetSessionDevices(id, session, microphone, camera string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkSessionLocked(id, session); err != nil {
		return err
	}
	p := r.participants[id]
	if p.MicBlocked {
		microphone = "off"
	}
	if p.CameraBlocked {
		camera = "off"
	}
	if p.Microphone != microphone || p.Camera != camera {
		p.Microphone, p.Camera = microphone, camera
		r.participants[id] = p
		r.notify("participant_updated")
	}
	return nil
}

// Leave unconditionally removes the current participant. Connection callbacks should use LeaveSession.
func (r *Room) Leave(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leaveLocked(id, "", false)
}

// LeaveSession removes only the participant generation returned by JoinSession.
func (r *Room) LeaveSession(id, session string) error {
	if session == "" {
		return ErrInvalidID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leaveLocked(id, session, true)
}

func (r *Room) leaveLocked(id, session string, checkSession bool) error {
	if r.closed {
		return ErrRoomClosed
	}
	if _, ok := r.participants[id]; !ok {
		return ErrParticipantNotFound
	}
	if checkSession && r.sessions[id] != session {
		return ErrStaleSession
	}
	delete(r.sessions, id)
	delete(r.participants, id)
	delete(r.lowData, id)
	if len(r.participants) == 0 {
		r.idleSince = time.Now()
	}
	for key := range r.subscriptions {
		if key.participantID == id {
			r.closeRTPSubscriptionLocked(key)
			delete(r.subscriptions, key)
		}
	}
	for pubID, p := range r.publications {
		if p.ParticipantID == id {
			r.removePublication(pubID)
		}
	}
	r.notify("participant_left")
	return nil
}
func (r *Room) Snapshot() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked()
}

func (r *Room) snapshotLocked() Snapshot {
	s := Snapshot{Key: r.key, SubscriptionLimit: r.limits.MaxSubscriptions, VideoSubscriptionLimit: r.limits.MaxVideoSubscriptions, Generation: r.generation, Sequence: r.sequence, Closed: r.closed, Participants: make([]Participant, 0, len(r.participants))}
	if r.recording != nil {
		info := *r.recording
		s.Recording = &info
	}
	for _, p := range r.participants {
		s.Participants = append(s.Participants, p)
	}
	for _, p := range r.publications {
		s.Publications = append(s.Publications, p)
	}
	for _, sub := range r.subscriptions {
		s.Subscriptions = append(s.Subscriptions, sub)
	}
	return s
}
func (r *Room) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeLocked()
}

func (r *Room) closeLocked() {
	r.closed = true
	for _, fanout := range r.rtpPublications {
		fanout.Close()
	}
	clear(r.rtpPublications)
	clear(r.rtpSubscriptions)
	clear(r.videoFocus)
	clear(r.lowData)
	clear(r.senderReports)
	clear(r.participants)
	clear(r.sessions)
	clear(r.publications)
	clear(r.subscriptions)
	r.notify("room_closed")
	for ch := range r.watchers {
		close(ch)
		delete(r.watchers, ch)
	}
}

// SnapshotSession atomically validates a participant generation and captures
// room state. This internal snapshot is not visibility-filtered or authorized.
func (r *Room) SnapshotSession(participantID, session string) (Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return Snapshot{}, ErrRoomClosed
	}
	if err := r.checkSessionLocked(participantID, session); err != nil {
		return Snapshot{}, err
	}
	return r.snapshotLocked(), nil
}
