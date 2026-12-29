package agy

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/llmusage"
)

// The kit's fake agent and the fake agy are this test binary, started again.
func TestMain(m *testing.M) {
	if dir := os.Getenv(envFakeAgy); dir != "" {
		os.Exit(runFakeAgy(dir))
	}
	acpkittest.Main(os.Getenv(acpkittest.EnvScenario))
	acpkittest.FolderServerMain()
	gittest.DisableBackgroundGit()
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	llmusage.SetSink(&ledgerSink{}) // else each call complains it has no ledger
	os.Exit(m.Run())
}
