package main

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfubridge"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/q191201771/lalmax/sfu"
)

var nvrSFURoomLimits = sfu.RoomLimits{MaxParticipants: 32, MaxPublicationsPerParticipant: 4, MaxSubscriptions: 1280, MaxVideoSubscriptions: 256, MaxWatchers: 32, SingleScreen: true}

// nvrSFURoomAdmin owns the set of NVR rooms. The default room is retained for
// existing clients; additional rooms are explicit, bounded, and ephemeral.
type nvrSFURoomAdmin struct {
	mu        sync.Mutex
	manager   *sfu.Manager
	policy    *nvrSFUPolicy
	entries   map[string]*sfu.Room
	closed    bool
	bridges   *nvrSFUBridgeRouter
	newBridge func(context.Context, *sfu.Room) (nvrRoomBridge, error)
}

func newNVRSFURoomAdmin(m *sfu.Manager, room *sfu.Room, policy *nvrSFUPolicy) *nvrSFURoomAdmin {
	return &nvrSFURoomAdmin{manager: m, policy: policy, entries: map[string]*sfu.Room{"default": room}}
}
func validNVRSFURoomID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
func (a *nvrSFURoomAdmin) authorize(ctx context.Context, principal string) error {
	if err := a.policy.check(ctx, principal); err != nil {
		return sfubridge.ErrDenied
	}
	return nil
}
func (a *nvrSFURoomAdmin) resolve(id string) (sfu.Key, string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	room, ok := a.entries[id]
	if !ok || a.closed {
		return sfu.Key{}, "", false
	}
	snap := room.Snapshot()
	return snap.Key, snap.Generation, true
}
func (a *nvrSFURoomAdmin) MediaReady() bool {
	engine, ok := a.policy.app.mediaEngine.(*media.EmbeddedLalmax)
	if !ok {
		return false
	}
	server := engine.Server()
	return server != nil && server.Ready()
}

func (a *nvrSFURoomAdmin) ListRooms(ctx context.Context, principal string) ([]sfu.Snapshot, error) {
	if err := a.authorize(ctx, principal); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, sfubridge.ErrClosed
	}
	out := make([]sfu.Snapshot, 0, len(a.entries))
	for _, r := range a.entries {
		out = append(out, r.Snapshot())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key.ID < out[j].Key.ID })
	return out, nil
}
func (a *nvrSFURoomAdmin) CreateRoom(ctx context.Context, principal, id string) (sfu.Snapshot, error) {
	if err := a.authorize(ctx, principal); err != nil {
		return sfu.Snapshot{}, err
	}
	if !validNVRSFURoomID(id) {
		return sfu.Snapshot{}, sfu.ErrInvalidID
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return sfu.Snapshot{}, sfubridge.ErrClosed
	}
	if _, exists := a.entries[id]; exists {
		return sfu.Snapshot{}, sfu.ErrRoomExists
	}
	if len(a.entries) >= 32 {
		return sfu.Snapshot{}, sfubridge.ErrLimit
	}
	room, err := a.manager.CreateWithLimits(sfu.Key{Namespace: nvrSFURoom.Namespace, ID: id}, nvrSFURoomLimits)
	if err != nil {
		return sfu.Snapshot{}, err
	}
	if a.newBridge != nil {
		registry, err := a.newBridge(ctx, room)
		if err != nil {
			_ = a.manager.Close(room.Snapshot().Key, room.Snapshot().Generation)
			return sfu.Snapshot{}, err
		}
		if err := a.bridges.add(room, registry); err != nil {
			_ = a.manager.Close(room.Snapshot().Key, room.Snapshot().Generation)
			if registry != nil {
				_ = registry.Close(ctx)
			}
			return sfu.Snapshot{}, err
		}
	}
	a.entries[id] = room
	snap := room.Snapshot()
	if a.policy.invites != nil {
		a.policy.invites.Register(sfuinvite.Key{RoomID: id, Generation: snap.Generation}, principal)
	}
	return snap, nil
}

func (a *nvrSFURoomAdmin) forgetRoom(id, generation string) {
	delete(a.entries, id)
	if a.policy != nil && a.policy.invites != nil && id != nvrSFURoom.ID {
		a.policy.invites.Remove(sfuinvite.Key{RoomID: id, Generation: generation})
	}
}

func (a *nvrSFURoomAdmin) CloseRoom(ctx context.Context, principal, id, generation string) error {
	if err := a.authorize(ctx, principal); err != nil {
		return err
	}
	if !validNVRSFURoomID(id) || generation == "" || id == "default" {
		return sfu.ErrInvalidID
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return sfubridge.ErrClosed
	}
	room, ok := a.entries[id]
	if !ok || room.Snapshot().Generation != generation {
		a.mu.Unlock()
		return sfu.ErrRoomNotFound
	}
	if err := a.manager.Close(sfu.Key{Namespace: nvrSFURoom.Namespace, ID: id}, generation); err != nil {
		a.mu.Unlock()
		return err
	}
	a.forgetRoom(id, generation)
	a.mu.Unlock()
	if a.bridges != nil {
		return a.bridges.remove(ctx, room)
	}
	return nil
}
func (a *nvrSFURoomAdmin) closeAll() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	var result error
	for id, room := range a.entries {
		snap := room.Snapshot()
		if err := a.manager.Close(snap.Key, snap.Generation); err != nil {
			result = err
		}
		a.forgetRoom(id, snap.Generation)
	}
	return result
}

// collectIdle excludes the compatibility room. The manager decides whether a
// join or collection wins under the room lock; bridge cleanup follows removal.
func (a *nvrSFURoomAdmin) collectIdle(ctx context.Context, ttl time.Duration) error {
	if ttl <= 0 {
		return sfu.ErrInvalidIdleTimeout
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return sfubridge.ErrClosed
	}
	var removed []*sfu.Room
	var result error
	for id, room := range a.entries {
		if id == "default" {
			continue
		}
		snap := room.Snapshot()
		collected, err := a.manager.CloseIfIdle(snap.Key, snap.Generation, ttl)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if collected {
			a.forgetRoom(id, snap.Generation)
			removed = append(removed, room)
		}
	}
	a.mu.Unlock()
	for _, room := range removed {
		if a.bridges != nil {
			result = errors.Join(result, a.bridges.remove(ctx, room))
		}
	}
	return result
}
