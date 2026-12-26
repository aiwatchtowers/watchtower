// Package secretstoretest is an in-memory sign-in store for tests.
package secretstoretest

import (
	"bytes"
	"io/fs"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"watchtower/internal/secretstore"
)

// New is an empty in-memory backend, for a TestMain. It keeps the rules of
// the real one: a row per folder, kind and account, times in UTC
// milliseconds, the caller's slices never shared.
func New() secretstore.Backend { return &memory{rows: map[rowKey]row{}} }

// Install makes a new in-memory backend the process's until the test ends.
// The backend is process-wide: a test using it never calls t.Parallel().
func Install(t testing.TB) secretstore.Backend {
	t.Helper()
	b := New()
	previous := secretstore.SetBackend(b)
	t.Cleanup(func() { secretstore.SetBackend(previous) })
	return b
}

// Has is s.Exists() for a test: an error fails it.
func Has(t testing.TB, s interface{ Exists() (bool, error) }) bool {
	t.Helper()
	has, err := s.Exists()
	if err != nil {
		t.Fatalf("Exists: %v", err)
	}
	return has
}

type rowKey struct {
	dir  string
	kind secretstore.Kind
	id   int64
}

type row struct {
	value     []byte
	updatedAt time.Time
}

type memory struct {
	mu   sync.Mutex
	rows map[rowKey]row
}

func (m *memory) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[rowKey{filepath.Clean(dir), k, id}]
	if !ok {
		return nil, time.Time{}, fs.ErrNotExist
	}
	return bytes.Clone(r.value), r.updatedAt, nil
}

func (m *memory) Has(dir string, k secretstore.Kind, id int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.rows[rowKey{filepath.Clean(dir), k, id}]
	return ok, nil
}

func (m *memory) Put(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := rowKey{filepath.Clean(dir), k, id}
	if r, ok := m.rows[key]; ok && !at.IsZero() && !r.updatedAt.Before(at.Truncate(time.Millisecond)) {
		return false, nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	m.rows[key] = row{bytes.Clone(value), at.UTC().Truncate(time.Millisecond)}
	return true, nil
}

func (m *memory) Delete(dir string, k secretstore.Kind, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, rowKey{filepath.Clean(dir), k, id})
	return nil
}
