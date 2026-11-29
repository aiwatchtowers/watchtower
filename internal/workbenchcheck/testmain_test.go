package workbenchcheck

import (
	"os"
	"testing"

	"watchtower/internal/gittest"
)

// TestMain keeps git's background maintenance out of the test repositories
// (see gittest.DisableBackgroundGit), and the files ref backend in them
// whatever the environment or init.defaultRefFormat names: tests write loose
// ref files by hand, and a git before 2.45 has no --ref-format to ask for.
func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	if err := os.Setenv("GIT_DEFAULT_REF_FORMAT", "files"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
