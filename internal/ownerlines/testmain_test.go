package ownerlines

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	_ "watchtower/internal/harness/all" // the agents whose transcripts the tests read
)

// TestMain installs the db schema template cache before running tests.
func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
