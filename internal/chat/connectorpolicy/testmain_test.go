package connectorpolicy

import (
	"os"
	"testing"
)

// TestMain gives the gate neutral inputs: the PATH it reads for the chat's
// child (childPATH; the real one runs the owner's login shell) and its own
// environment, so the host's PATH, GREP_OPTIONS, MAGIC, CDPATH, POSIXLY_CORRECT, CURL_HOME,
// XDG_CONFIG_HOME, WGETRC or a git variable cannot flip a test.
func TestMain(m *testing.M) {
	childPATH = func() string { return "/usr/bin:/bin" }
	if err := os.Setenv("PATH", "/usr/bin:/bin"); err != nil {
		panic(err)
	}
	for _, v := range append([]string{"GREP_OPTIONS", "MAGIC", "CDPATH", "POSIXLY_CORRECT", "CURL_HOME", "XDG_CONFIG_HOME", "WGETRC"}, gitRepoEnv...) {
		if err := os.Unsetenv(v); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}
