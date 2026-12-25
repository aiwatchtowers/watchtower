package opencode

import (
	"os"
	"testing"

	"watchtower/internal/harness/acpkit/acpkittest"
)

// The kit's fake agent is this test binary, started again.
func TestMain(m *testing.M) {
	acpkittest.Main(os.Getenv(acpkittest.EnvScenario))
	os.Exit(m.Run())
}
