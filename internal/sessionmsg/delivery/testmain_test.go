package delivery

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	_ "watchtower/internal/harness/all" // the session kinds' caps, the hook-plugin kinds a lost mark belongs to
)

// TestMain installs the db schema template cache before running tests, so
// db.OpenTestDB clones it instead of running every migration.
func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
