package opencode

import (
	"os"
	"testing"

	"watchtower/internal/gittest"
	"watchtower/internal/harness/acpkit/acpkittest"
)

// The kit's fake agent is this test binary, started again.
func TestMain(m *testing.M) {
	acpkittest.Main(os.Getenv(acpkittest.EnvScenario))
	acpkittest.FolderServerMain()
	gittest.DisableBackgroundGit()
	os.Exit(m.Run())
}
