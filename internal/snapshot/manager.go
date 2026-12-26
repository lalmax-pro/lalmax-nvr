package snapshot

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"
)

const (
	maxCacheBytes   = 32 << 20
	maxCacheEntries = 128
)

type result struct {
	data             []byte
	created, expires time.Time
}

type pending struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	data    []byte
	err     error
}

// Manager shares captures by key. Keys must distinguish sources, generations and sizes.
type Manager struct {
	slots      chan struct{}
	mu         sync.Mutex
	running    map[string]*pending
	cache      map[string]result
	cacheBytes int
}

func New(maxConcurrent int) *Manager {
	return &Manager{slots: make(chan struct{}, max(1, maxConcurrent)), running: make(map[string]*pending), cache: make(map[string]result)}
}

// Get returns read-only JPEG data. A zero TTL bypasses the cache. Concurrent
// requests can still share the same capture until its last caller leaves.
func (m *Manager) Get(ctx context.Context, key string, ttl time.Duration, capture func(context.Context) ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if saved, ok := m.cache[key]; ok && ttl > 0 && time.Now().Before(saved.expires) && time.Since(saved.created) < ttl {
		m.mu.Unlock()
		return saved.data, nil
	}
	job := m.running[key]
	if job == nil {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxCaptureTime)
		job = &pending{done: make(chan struct{}), cancel: cancel}
		m.running[key] = job
		go m.run(work, key, ttl, job, capture)
	}
	job.waiters++
	m.mu.Unlock()

	select {
	case <-ctx.Done():
		m.mu.Lock()
		job.waiters--
		if job.waiters == 0 && m.running[key] == job {
			delete(m.running, key)
			job.cancel()
		}
		m.mu.Unlock()
		return nil, ctx.Err()
	case <-job.done:
		return job.data, job.err
	}
}

func (m *Manager) run(ctx context.Context, key string, ttl time.Duration, job *pending, capture func(context.Context) ([]byte, error)) {
	defer job.cancel()
	select {
	case m.slots <- struct{}{}:
		if ctx.Err() == nil {
			job.data, job.err = capture(ctx)
		}
		<-m.slots
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		job.err = ctx.Err()
	}
	if job.err == nil && (len(job.data) == 0 || len(job.data) > maxImageBytes) {
		job.err = errors.New("invalid snapshot length")
	}
	m.mu.Lock()
	if m.running[key] == job {
		delete(m.running, key)
		if job.err == nil && ttl > 0 {
			m.save(key, job.data, ttl)
		}
	}
	close(job.done)
	m.mu.Unlock()
}

func (m *Manager) save(key string, data []byte, ttl time.Duration) {
	now := time.Now()
	for id, entry := range m.cache {
		if key == id || !now.Before(entry.expires) || len(m.cache) >= maxCacheEntries || m.cacheBytes+len(data) > maxCacheBytes {
			m.cacheBytes -= len(entry.data)
			delete(m.cache, id)
		}
	}
	m.cache[key] = result{data: bytes.Clone(data), created: now, expires: now.Add(ttl)}
	m.cacheBytes += len(data)
}
