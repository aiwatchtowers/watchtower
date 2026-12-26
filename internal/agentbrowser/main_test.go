package agentbrowser

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
	_ "watchtower/internal/harness/all" // the terminal_sessions kind validator (db.RegisterKindValidator)
)

// The tests open fresh database files: they are seeded from the migrated
// template.
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	if err := db.InitTestFileTemplate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
