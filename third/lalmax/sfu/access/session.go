// Package access wraps Room control operations with a mandatory policy check.
// It does not authenticate credentials. The caller must supply a trusted
// principal and must not expose raw Room methods to untrusted clients.
package access

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/q191201771/lalmax/sfu"
)

var (
	ErrDenied  = errors.New("sfu access denied")
	ErrInvalid = errors.New("sfu access: invalid input")
	ErrClosed  = errors.New("sfu access: session closed")
)

type Operation string

const (
	Join         Operation = "join"
	Publish      Operation = "publish"
	Unpublish    Operation = "unpublish"
	Subscribe    Operation = "subscribe"
	Unsubscribe  Operation = "unsubscribe"
	ManageBridge Operation = "manage_bridge"
	Devices      Operation = "devices"
)

// Request carries server-side identity and scope to a trusted policy provider.
// Principal must come from authenticated server state, not a client field.
type Request struct {
	Principal      string
	Room           sfu.Key
	RoomGeneration string
	ParticipantID  string
	Operation      Operation
	PublicationID  string
	Kind           string
	Source         string
	Codec          string
	TargetGroup    string
}

// Authorizer must fail closed and is called on every control operation.
type Authorizer interface {
	Authorize(context.Context, Request) error
}
type Session struct {
	mu            sync.Mutex
	room          *sfu.Room
	policy        Authorizer
	scope         Request
	generation    string
	closed        bool
	incoming      map[string]*incomingBinding
	outgoing      map[string]*outgoingBinding
	bridges       map[string]*bridgeBinding
	trackMappings map[string]string
}

// RoomGeneration identifies the immutable room instance to which this
// authenticated session joined; it does not expose participant credentials.
func (s *Session) RoomGeneration() string { return s.scope.RoomGeneration }

// RoomKey is the room scope checked during the session's authorized join.
func (s *Session) RoomKey() sfu.Key { return s.scope.Room }

// OutgoingActive reports whether this session still owns the media binding.
func (s *Session) OutgoingActive(publicationID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.outgoing[publicationID] != nil
}

// SubscriptionLayer returns the RID selected for one active Room subscription.
func (s *Session) SubscriptionLayer(publicationID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}
	return s.room.SubscriptionLayer(s.scope.ParticipantID, s.generation, publicationID)
}

// JoinRoom checks policy before allocating a participant. The policy must be
// trusted and the principal authenticated before calling this function.
func JoinRoom(ctx context.Context, room *sfu.Room, policy Authorizer, principal string, participant sfu.Participant) (*Session, error) {
	if ctx == nil || room == nil || policy == nil || principal == "" || participant.ID == "" {
		return nil, ErrInvalid
	}
	snap := room.Snapshot()
	req := Request{Principal: principal, Room: snap.Key, RoomGeneration: snap.Generation, ParticipantID: participant.ID, Operation: Join}
	if err := authorize(ctx, policy, req); err != nil {
		return nil, err
	}
	generation, err := room.JoinSession(participant)
	if err != nil {
		return nil, err
	}
	return &Session{room: room, policy: policy, scope: req, generation: generation}, nil
}
func authorize(ctx context.Context, policy Authorizer, req Request) error {
	if ctx == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := policy.Authorize(ctx, req); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrDenied
	}
	return ctx.Err()
}

// withPolicy serializes operations and cleanup so a session cannot be used
// after Close. A slow policy does not hold the Room lock.
func (s *Session) withPolicy(ctx context.Context, req Request, run func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	req.Principal = s.scope.Principal
	req.Room = s.scope.Room
	req.RoomGeneration = s.scope.RoomGeneration
	req.ParticipantID = s.scope.ParticipantID
	if err := authorize(ctx, s.policy, req); err != nil {
		return err
	}
	return run()
}
func (s *Session) Publish(ctx context.Context, kind, source, codec string) (sfu.Publication, error) {
	var p sfu.Publication
	err := s.withPolicy(ctx, Request{Operation: Publish, Kind: kind, Source: source, Codec: codec}, func() error {
		var err error
		p, err = s.room.PublishSession(s.scope.ParticipantID, s.generation, kind, source, codec)
		return err
	})
	return p, err
}
func (s *Session) Unpublish(ctx context.Context, id string) error {
	return s.withPolicy(ctx, Request{Operation: Unpublish, PublicationID: id}, func() error {
		err := s.room.UnpublishSession(s.scope.ParticipantID, s.generation, id)
		if err == nil {
			s.stopPublicationLocked(id)
		}
		return err
	})
}
func (s *Session) stopPublicationLocked(id string) {
	s.forgetPublicationMappingLocked(id)
	for key, binding := range s.incoming {
		if strings.HasPrefix(key, id+"\x00") {
			binding.cancel()
		}
	}
}

// SetAccess serializes trusted policy changes with publication and incoming
// track binding. Authorization of subsequent requests stays with the policy.
func (s *Session) SetAccess(access sfu.ParticipantAccess) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	removed, err := s.room.SetSessionAccess(s.scope.ParticipantID, s.generation, access)
	for _, id := range removed {
		s.stopPublicationLocked(id)
	}
	return err
}

func (s *Session) SetDevices(ctx context.Context, microphone, camera string) error {
	return s.withPolicy(ctx, Request{Operation: Devices}, func() error {
		return s.room.SetSessionDevices(s.scope.ParticipantID, s.generation, microphone, camera)
	})
}

func (s *Session) Subscribe(ctx context.Context, id string) error {
	return s.withPolicy(ctx, Request{Operation: Subscribe, PublicationID: id}, func() error { return s.room.SubscribeSession(s.scope.ParticipantID, s.generation, id) })
}
func (s *Session) SetLowData(ctx context.Context, enabled bool) error {
	return s.withPolicy(ctx, Request{Operation: Subscribe}, func() error {
		return s.room.SetLowData(s.scope.ParticipantID, s.generation, enabled)
	})
}

func (s *Session) SetVideoFocus(ctx context.Context, id string) error {
	return s.withPolicy(ctx, Request{Operation: Subscribe, PublicationID: id}, func() error {
		return s.room.SetVideoFocus(s.scope.ParticipantID, s.generation, id)
	})
}

func (s *Session) Unsubscribe(ctx context.Context, id string) error {
	return s.withPolicy(ctx, Request{Operation: Unsubscribe, PublicationID: id}, func() error {
		err := s.room.UnsubscribeSession(s.scope.ParticipantID, s.generation, id)
		if err == nil {
			if binding := s.bridges[id]; binding != nil {
				delete(s.bridges, id)
				binding.cancel()
			}
			if binding := s.outgoing[id]; binding != nil {
				delete(s.outgoing, id)
				binding.cancel()
			}
		}
		return err
	})
}

// Close always permits cleanup even if authorization has been revoked.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	clear(s.trackMappings)
	for _, binding := range s.incoming {
		binding.cancel()
	}
	for _, binding := range s.outgoing {
		binding.cancel()
	}
	for _, binding := range s.bridges {
		binding.cancel()
	}
	err := s.room.LeaveSession(s.scope.ParticipantID, s.generation)
	if errors.Is(err, sfu.ErrRoomClosed) || errors.Is(err, sfu.ErrParticipantNotFound) || errors.Is(err, sfu.ErrStaleSession) {
		return nil
	}
	return err
}
