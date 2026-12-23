package sessionmsg

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/db"
	_ "watchtower/internal/harness/all" // the wake checks read the session kinds' caps
)

// TestMain installs the db schema template cache before running tests, so
// db.OpenTestDB clones it instead of running every migration.
func TestMain(m *testing.M) {
	// Background AI allowed, as on an answered install: tests of the pause
	// set their own state (aiconsenttest.Use).
	aiconsenttest.AllowByDefault()
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
