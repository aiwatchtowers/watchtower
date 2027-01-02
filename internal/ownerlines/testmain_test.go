package ownerlines

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
	_ "watchtower/internal/harness/all" // the agents whose transcripts the tests read
)

// TestMain installs the db schema template cache before running tests, and keeps
// git from leaving a process behind that writes into a temp folder.
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
