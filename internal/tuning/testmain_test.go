package tuning

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
	_ "watchtower/internal/harness/all" // the coach destination codec (db.RegisterCoachDestinationCodec)
)

// TestMain installs the db schema template cache: every test opens a fresh
// watchtower.db under t.TempDir(), and without the template each of those runs
// the full goose migration suite.
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	if err := db.InitTestFileTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
