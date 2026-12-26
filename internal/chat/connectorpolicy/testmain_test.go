package connectorpolicy

import (
	"os"
	"testing"
)

// TestMain gives the gate neutral inputs (NeutralGateEnvForTest: the
// child's PATH and the variables the gate reads) and a fixed PATH of its
// own, so the host's shell cannot flip a test.
func TestMain(m *testing.M) {
	NeutralGateEnvForTest()
	if err := os.Setenv("PATH", "/usr/bin:/bin"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
