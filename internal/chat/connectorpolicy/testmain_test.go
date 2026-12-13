package connectorpolicy

import (
	"os"
	"testing"
)

// TestMain pins the PATH the gate reads for the chat's child (childPATH):
// the real one runs the owner's login shell, whose entries vary per
// machine.
func TestMain(m *testing.M) {
	childPATH = func() string { return "/usr/bin:/bin" }
	os.Exit(m.Run())
}
