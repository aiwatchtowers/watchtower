package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
)

// testSignIns is the sign-in store of the cmd tests: the sealed table of a
// workspace that has a database file, as in the shipped binary, and memory
// for a workspace whose test keeps its database in memory (db.OpenTestDB).
type testSignIns struct {
	table, memory secretstore.Backend

	mu sync.Mutex
	// inMemory are the folders with a sign-in saved in memory: a database
	// file made there later would hide it, so a call after that panics.
	inMemory map[string]bool
}

func newTestSignIns() secretstore.Backend {
	return &testSignIns{table: db.NewSecretBackend(fixedTestKey{}), memory: secretstoretest.New(), inMemory: map[string]bool{}}
}

func (s *testSignIns) in(dir string, saving bool) secretstore.Backend {
	dir = filepath.Clean(dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "watchtower.db")); err == nil {
		if s.inMemory[dir] {
			panic(fmt.Sprintf("test sign-ins: %s got its database file after a sign-in was saved there; create the database first", dir))
		}
		return s.table
	}
	if saving {
		s.inMemory[dir] = true
	}
	return s.memory
}

func (s *testSignIns) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	return s.in(dir, false).Get(dir, k, id)
}

func (s *testSignIns) Has(dir string, k secretstore.Kind, id int64) (bool, error) {
	return s.in(dir, false).Has(dir, k, id)
}

func (s *testSignIns) Put(dir string, k secretstore.Kind, id int64, value []byte, unlessNewer time.Time) (bool, error) {
	return s.in(dir, true).Put(dir, k, id, value, unlessNewer)
}

func (s *testSignIns) Delete(dir string, k secretstore.Kind, id int64) error {
	return s.in(dir, false).Delete(dir, k, id)
}

// A database file made after a save would lose the sign-in in silence.
func TestTestSignInsRefuseALateDatabase(t *testing.T) {
	dir := t.TempDir()
	s := newTestSignIns()
	kind := secretstore.Kinds()[0]
	if _, err := s.Put(dir, kind, 1, []byte("v"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "watchtower.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a sign-in saved before the database file is hidden without a word")
		}
	}()
	_, _ = s.Has(dir, kind, 1)
}

// lockedTestKey is the key source while the Mac is locked.
type lockedTestKey struct{}

func (lockedTestKey) Existing(string) ([]byte, error) { return nil, dbkey.ErrLocked }
func (lockedTestKey) ForNew(string) ([]byte, error)   { return nil, dbkey.ErrLocked }

// lockTestKey is the shipped sign-in store with its key locked, until unlock
// or the test's end: what was saved in a database file (tableFixture) stays
// there. Never with t.Parallel().
func lockTestKey(t *testing.T) (unlock func()) {
	t.Helper()
	prevSecrets := secretBackend
	secretBackend = func() secretstore.Backend { return db.NewSecretBackend(lockedTestKey{}) }
	prev := secretstore.SetBackend(secretBackend())
	var once sync.Once
	unlock = func() {
		once.Do(func() {
			secretBackend = prevSecrets
			secretstore.SetBackend(prev)
		})
	}
	t.Cleanup(unlock)
	return unlock
}

// signInConfig is a workspace with every source on and no network.
func signInConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := wiringTestConfig(t)
	cfg.Calendar.Enabled, cfg.Gmail.Enabled, cfg.Linear.Enabled = true, true, true
	orig := newSlackClientForToken
	t.Cleanup(func() { newSlackClientForToken = orig })
	newSlackClientForToken = func(token string) *watchtowerslack.Client {
		return watchtowerslack.NewClientWithAPIURLUnlimited(token, "://offline/")
	}
	return cfg
}

// signInFixture is signInConfig with the database and sign-ins in memory.
func signInFixture(t *testing.T) (*config.Config, *db.DB) {
	t.Helper()
	secretstoretest.Install(t)
	return signInConfig(t), db.OpenTestDB(t)
}

// tableFixture is signInConfig with a database file and the shipped sign-in
// store on it: a test of a locked key needs both (lockTestKey).
func tableFixture(t *testing.T) (*config.Config, *db.DB) {
	t.Helper()
	cfg := signInConfig(t)
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return cfg, database
}
