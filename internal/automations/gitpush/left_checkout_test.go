package gitpush

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/db"
)

// A run killed while it checked main out for its hook leaves a half-added
// worktree, and every fetch of the repository fails on it. The next run
// removes it and pushes.
func TestPush_AfterAKilledCheckoutOfMain(t *testing.T) {
	r := newRig(t)
	common := filepath.Join(r.work, ".git")
	sum := sha256.Sum256([]byte(common))
	name := "recipe-main-" + hex.EncodeToString(sum[:8])
	entry := filepath.Join(common, "worktrees", name)
	for file, text := range map[string]string{
		"gitdir":    filepath.Join(r.runner.WorkspaceDir, scratchDir, name, ".git") + "\n",
		"commondir": "../..\n",
		"locked":    "initializing",
		"HEAD":      strings.Repeat("0", 40) + "\n",
	} {
		writeFile(t, filepath.Join(entry, file), text, 0o644)
	}
	r.colleague("other", "theirs\n") // so the fetch has something to bring
	r.save("digest", "mine\n")
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, "mine\n", r.onMain("digest"))
	assert.NoDirExists(t, entry)
}
