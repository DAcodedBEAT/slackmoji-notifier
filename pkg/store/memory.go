package store

import (
	"context"
	"sync"
)

// MemoryStore is an in-process EmojiStore. State is lost on restart and is
// not shared across replicas; use SQLiteStore (or a coordinated backend)
// when persistence or HA is required.
type MemoryStore struct {
	mu    sync.Mutex
	known map[string]bool
}

func NewMemory() *MemoryStore {
	return &MemoryStore{known: make(map[string]bool)}
}

func (m *MemoryStore) MarkSeen(_ context.Context, name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.known[name] {
		return false, nil
	}
	m.known[name] = true
	return true, nil
}

func (m *MemoryStore) AbsorbSeen(_ context.Context, names []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range names {
		m.known[name] = true
	}
	return nil
}

func (m *MemoryStore) MarkRemoved(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.known, name)
	return nil
}

func (m *MemoryStore) Unmark(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.known, name)
	return nil
}

func (m *MemoryStore) Close() error { return nil }
