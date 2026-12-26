package connectorpolicy

import (
	"os"
	"slices"
	"testing"
)

// NeutralGateEnvForTest gives the Bash gate neutral inputs for a test
// binary's TestMain: it pins the PATH the gate reads for the chat's child
// (childPATH; the real one runs the owner's login shell) and unsets every
// variable of the process environment the gate reads (GREP_OPTIONS, MAGIC,
// POSIXLY_CORRECT, the curl / wget hostEnv, the git gitRepoEnv) and
// CDPATH, so the developer's shell cannot flip a gate test. The process's
// own PATH is left to the caller. It panics outside a test binary.
func NeutralGateEnvForTest() {
	if !testing.Testing() {
		panic("connectorpolicy.NeutralGateEnvForTest called outside a test binary")
	}
	childPATH = func() string { return "/usr/bin:/bin" }
	for _, v := range slices.Concat([]string{"GREP_OPTIONS", "MAGIC", "CDPATH", "POSIXLY_CORRECT"}, hostEnv, gitRepoEnv) {
		if err := os.Unsetenv(v); err != nil {
			panic(err)
		}
	}
}
