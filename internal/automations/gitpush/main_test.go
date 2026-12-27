package gitpush

import (
	"os"
	"testing"

	"watchtower/internal/gittest"
)

func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	os.Exit(m.Run())
}
