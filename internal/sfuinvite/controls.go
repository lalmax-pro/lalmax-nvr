package sfuinvite

import (
	"errors"
	"sync"
)

var ErrLocked = errors.New("meeting locked")

type administrator struct {
	principal, name string
	update          func(bool)
}

// AttachAdmin binds a live directly authenticated device. A guest grant cannot
// supply the target account or acquire NVR privileges through a transfer.
func (s *Store) AttachAdmin(key Key, id, principal, name string, update func(bool)) (func(), error) {
	var detach func()
	err := s.dispatch(key, func(m *meeting) ([]func(), error) {
		if id == "" || principal == "" || update == nil {
			return nil, ErrInvalid
		}
		if m.admins == nil {
			m.admins = make(map[string]administrator)
		}
		if _, ok := m.admins[id]; ok {
			return nil, ErrConflict
		}
		m.admins[id] = administrator{principal, name, update}
		host := m.owner == principal
		if host {
			m.hosts++
		}
		detach = sync.OnceFunc(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(m.admins, id)
			if m.owner == principal {
				m.hosts--
			}
		})
		return []func(){func() { update(host) }}, nil
	})
	return detach, err
}

func (m *meeting) transfer(id string) ([]func(), error) {
	target, ok := m.admins[id]
	if !ok || target.principal == m.owner {
		return nil, ErrConflict
	}
	m.owner = target.principal
	m.HostName = target.name
	m.hosts = 0
	var notify []func()
	for _, a := range m.admins {
		host := a.principal == m.owner
		if host {
			m.hosts++
		}
		notify = append(notify, func() { a.update(host) })
	}
	return notify, nil
}

func (s *Store) RaiseHand(id string, userID int64, client string, raised bool) error {
	g, err := s.Admit(id, userID, client)
	if err != nil {
		return err
	}
	return s.dispatch(g.Key, func(m *meeting) ([]func(), error) {
		r := m.requests[id]
		if r == nil || r.Status != "approved" || r.apply == nil {
			return nil, ErrConflict
		}
		if r.hand == raised {
			return nil, nil
		}
		r.hand = raised
		return []func(){r.notification(m.grantFor(r))}, nil
	})
}
