package homekit

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"sync"
	"time"
)

type Repository interface {
	ListHomeKitRecords(context.Context) (map[string]string, error)
	SaveHomeKitRecord(context.Context, string, string) error
}

// One record is an atomic unit. Resetting a PIN must also revoke every pairing
// and the old accessory identity, including across a process restart.
type record struct {
	Serial  string
	Enabled bool
	NextAID uint64
	Cameras []camera
	Port    int
	Pin     string
	SetupID string
	Keys    map[string][]byte
}

// AIDs belong to the bridge. Removing a camera must never let an old Home
// automation or snapshot request address a different camera.
type camera struct {
	Config
	AID uint64
}

func (r record) save(ctx context.Context, repo Repository) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return repo.SaveHomeKitRecord(ctx, "bridge", string(b))
}

type store struct {
	mu      sync.Mutex
	record  record
	repo    Repository
	retired bool
}

func (s *store) Get(key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.record.Keys[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return bytes.Clone(v), nil
}

func (s *store) KeysWithSuffix(suffix string) (keys []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.record.Keys {
		if strings.HasSuffix(k, suffix) {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func (s *store) Set(key string, value []byte) error {
	return s.write(func(m map[string][]byte) { m[key] = bytes.Clone(value) })
}

func (s *store) Delete(key string) error {
	return s.write(func(m map[string][]byte) { delete(m, key) })
}

func (s *store) write(change func(map[string][]byte)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return os.ErrClosed
	}
	next := s.record
	next.Keys = maps.Clone(next.Keys)
	change(next.Keys)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := next.save(ctx, s.repo); err != nil {
		return err
	}
	s.record = next
	return nil
}
