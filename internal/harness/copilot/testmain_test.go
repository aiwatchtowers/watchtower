package copilot

import (
	"context"
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/llmusage"
)

// TestMain installs the db schema template cache before running tests, so
// the in-memory databases the conversation tests open skip the migrations. A
// binary started as the kit's fake agent plays that instead.
func TestMain(m *testing.M) {
	acpkittest.Main(os.Getenv(acpkittest.EnvScenario))
	acpkittest.FolderServerMain()
	if os.Getenv(envDieInCall) == "" { // that child has its parent's git settings, and leaves nothing in its TMPDIR
		gittest.DisableBackgroundGit()
	}
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	loginHome = func(context.Context) (string, bool) { return "", true } // never the machine's login shell
	llmusage.SetSink(&ledgerSink{})                                      // else each call complains it has no ledger
	os.Exit(m.Run())
}
