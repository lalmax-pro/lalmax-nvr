package sfuinvite

import (
	"sync"
	"time"
)

func (m *meeting) grantFor(r *request) Grant {
	return Grant{CameraRevision: r.cameraRevision, CameraBlocked: r.cameraBlocked, CoHost: r.coHost, HandRaised: r.hand, MicRevision: r.micRevision, MicBlocked: r.micBlocked, Key: m.Key, UserID: r.user, ID: r.ID, Role: r.Role, Name: r.Name, CanShare: r.CanShare, CaptureRevision: r.captureRevision}
}

func (s *Store) dispatch(key Key, change func(*meeting) ([]func(), error)) error {
	s.mu.Lock()
	m := s.rooms[key]
	s.mu.Unlock()
	if m == nil {
		return ErrGone
	}
	m.dispatch.Lock()
	defer m.dispatch.Unlock()
	s.mu.Lock()
	if s.rooms[key] != m {
		s.mu.Unlock()
		return ErrGone
	}
	m.prune(s.now())
	notify, err := change(m)
	s.mu.Unlock()
	for _, f := range notify {
		f()
	}
	return err
}

// Attach delivers the current grant and subsequent changes in order. An
// empty grant terminates the session. The callback may recheck authorization.
func (s *Store) Attach(key Key, id string, apply func(Grant)) (func(), error) {
	if apply == nil {
		return nil, ErrInvalid
	}
	var detach func()
	err := s.dispatch(key, func(m *meeting) ([]func(), error) {
		r := m.requests[id]
		if r == nil || r.Status != "approved" {
			return nil, ErrDenied
		}
		if r.apply != nil {
			return nil, ErrConflict
		}
		r.apply = apply
		detach = sync.OnceFunc(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			r.apply = nil
			r.hand = false
			r.coHost = false
		})
		return []func(){r.notification(m.grantFor(r))}, nil
	})
	return detach, err
}

func (r *request) notification(g Grant) func() {
	apply := r.apply
	return func() { apply(g) }
}

func (s *Store) Moderate(key Key, owner, id, action string) error {
	return s.dispatch(key, func(m *meeting) ([]func(), error) {
		if m.owner != owner {
			if _, err := s.moderator(key, owner); err != nil {
				return nil, err
			}
			switch action {
			case "lock", "unlock", "mute_all", "release_all", "lower_hand", "mute", "block_camera", "allow_share", "revoke_share":
			default:
				return nil, ErrDenied
			}
			if id != "" && (m.requests[id] == nil || m.requests[id].coHost) {
				return nil, ErrDenied
			}
		}
		if !m.online() {
			return nil, ErrConflict
		}
		switch action {
		case "transfer":
			return m.transfer(id)
		case "lock", "unlock":
			m.locked = action == "lock"
			return nil, nil
		case "mute_all", "release_all":
			m.muted = action == "mute_all"
			var notify []func()
			for _, guest := range m.requests {
				if guest.Status != "approved" || guest.individualMute || guest.micBlocked == m.muted {
					continue
				}
				guest.micBlocked = m.muted
				if m.muted {
					guest.micRevision++
				}
				if guest.apply != nil {
					notify = append(notify, guest.notification(m.grantFor(guest)))
				}
			}
			return notify, nil
		}
		r := m.requests[id]
		if r == nil {
			return nil, ErrGone
		}
		if !m.online() || r.Status != "approved" || r.apply == nil {
			return nil, ErrConflict
		}
		if action == "remove" {
			return m.removeAccount(r.user, s.now()), nil
		}
		before := m.grantFor(r)
		switch action {
		case "cohost", "revoke_cohost":
			if r.Role != "member" {
				return nil, ErrConflict
			}
			r.coHost = action == "cohost"
		case "mute", "allow_mic", "block_camera", "allow_camera":
			if r.Role != "member" {
				return nil, ErrConflict
			}
			switch action {
			case "mute":
				r.individualMute = true
				if !r.micBlocked {
					r.micRevision++
				}
				r.micBlocked = true
			case "allow_mic":
				r.individualMute = false
				r.micBlocked = false
			case "block_camera":
				if !r.cameraBlocked {
					r.cameraRevision++
				}
				r.cameraBlocked = true
			case "allow_camera":
				r.cameraBlocked = false
			}
		case "viewer":
			r.coHost = false
			if r.Role != "viewer" {
				r.captureRevision++
			}
			r.Role = "viewer"
			r.CanShare = false
		case "member":
			r.individualMute = false
			r.hand = false
			r.micBlocked = false
			r.Role = "member"
		case "lower_hand":
			r.hand = false
		case "allow_share", "revoke_share":
			if r.Role != "member" {
				return nil, ErrConflict
			}
			r.CanShare = action == "allow_share"
		default:
			return nil, ErrInvalid
		}
		after := m.grantFor(r)
		if before == after {
			return nil, nil
		}
		return []func(){r.notification(after)}, nil
	})
}

func (m *meeting) removeAccount(user int64, now time.Time) []func() {
	if m.blocked == nil {
		m.blocked = make(map[int64]bool)
	}
	m.blocked[user] = true
	var notify []func()
	for _, r := range m.requests {
		if r.user != user || (r.Status != "approved" && r.Status != "pending") {
			continue
		}
		r.finish("removed", now)
		if r.apply != nil {
			notify = append(notify, r.notification(Grant{}))
		}
	}
	return notify
}
