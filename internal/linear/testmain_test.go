package linear

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// TestMain installs the db schema template cache: without it every
// db.Open(":memory:") runs the full goose migration suite (~12 s under -race).
func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	secretstore.SetBackend(secretstoretest.New())
	os.Exit(m.Run())
}
