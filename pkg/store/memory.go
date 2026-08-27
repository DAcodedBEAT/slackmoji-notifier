package store

import (
	"context"
	"sync"
	"time"
)

// MemoryStore is an in-process EmojiStore. State is lost on restart and is
// not shared across replicas; use SQLiteStore (or a coordinated backend)
// when persistence or HA is required.
type MemoryStore struct {
	mu sync.Mutex
	// known maps an emoji name to when it was last marked seen. The
	// timestamp exists so Reconcile can honour its listedAt guard.
	known map[string]time.Time
	// now is the clock, swappable in tests.
	now func() time.Time
}

func NewMemory() *MemoryStore {
	return &MemoryStore{known: make(map[string]time.Time), now: time.Now}
}

func (m *MemoryStore) MarkSeen(_ context.Context, name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.known[name]; ok {
		return false, nil
	}
	m.known[name] = m.now()
	return true, nil
}

// Reconcile replaces the known set with names, preserving any entry last
// touched at or after listedAt. An empty slice is a no-op: it means the
// caller had no workspace listing to compare against, not that the
// workspace is empty.
func (m *MemoryStore) Reconcile(_ context.Context, names []string, listedAt time.Time) error {
	if len(names) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	next := make(map[string]time.Time, len(names))
	for _, name := range names {
		if seen, ok := m.known[name]; ok {
			next[name] = seen
			continue
		}
		next[name] = now
	}
	// Absent from the listing, but changed at or after the snapshot was
	// taken, so the listing simply predates it. Keep it.
	for name, seen := range m.known {
		if _, ok := next[name]; !ok && !seen.Before(listedAt) {
			next[name] = seen
		}
	}
	m.known = next
	return nil
}

func (m *MemoryStore) MarkUnknown(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.known, name)
	return nil
}

func (m *MemoryStore) Close() error { return nil }
