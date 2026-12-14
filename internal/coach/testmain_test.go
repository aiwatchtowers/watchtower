package coach

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
)

// TestMain installs the db schema template cache: every test opens a fresh
// watchtower.db under t.TempDir(), and without the template each of those runs
// the full goose migration suite. It also installs the destination codec the
// way internal/harness/all's init does (this package's tests cannot import
// it: all imports coach).
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit() // the repository file tests create git repositories
	db.RegisterCoachDestinationCodec(DestinationCodec())
	if err := db.InitTestFileTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
