package workbenchfolders

import (
	"os"
	"testing"

	"watchtower/internal/gittest"
	_ "watchtower/internal/harness/all" // the terminal_sessions kind validator (db.RegisterKindValidator)
)

// TestMain keeps git's background maintenance out of the repositories the
// tests create (gittest.DisableBackgroundGit).
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	os.Exit(m.Run())
}
