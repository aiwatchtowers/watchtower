package orchestrator

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
)

// TestMain seeds each new database file the tests open under t.TempDir()
// (newToolFx, one per test and per subtest) from the migrated template:
// without it each db.Open runs the full goose migration suite, which took
// this package past 15 minutes in CI's coverage step.
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	if err := db.InitTestFileTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
