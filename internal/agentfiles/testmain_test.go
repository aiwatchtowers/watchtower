package agentfiles

import (
	"os"
	"testing"

	"watchtower/internal/gittest"
)

// TestMain keeps git from leaving a process behind that writes into a temp
// folder while it is removed.
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	os.Exit(m.Run())
}
