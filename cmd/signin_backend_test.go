package cmd

import (
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// testSignIns is the sign-in store of the cmd tests: the sealed table of a
// workspace that has a database file, as in the shipped binary, and memory
// for a workspace whose test keeps its database in memory (db.OpenTestDB).
type testSignIns struct{ table, memory secretstore.Backend }

func newTestSignIns() secretstore.Backend {
	return testSignIns{db.NewSecretBackend(fixedTestKey{}), secretstoretest.New()}
}

func (s testSignIns) in(dir string) secretstore.Backend {
	if _, err := os.Stat(filepath.Join(dir, "watchtower.db")); err == nil {
		return s.table
	}
	return s.memory
}

func (s testSignIns) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	return s.in(dir).Get(dir, k, id)
}

func (s testSignIns) Has(dir string, k secretstore.Kind, id int64) (bool, error) {
	return s.in(dir).Has(dir, k, id)
}

func (s testSignIns) Put(dir string, k secretstore.Kind, id int64, value []byte, unlessNewer time.Time) (bool, error) {
	return s.in(dir).Put(dir, k, id, value, unlessNewer)
}

func (s testSignIns) Delete(dir string, k secretstore.Kind, id int64) error {
	return s.in(dir).Delete(dir, k, id)
}
