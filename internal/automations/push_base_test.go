package automations_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/gitbin"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	bin, ok := gitbin.Locate()
	require.True(t, ok)
	c := exec.Command(bin, append([]string{"-c", "user.name=Acme", "-c", "user.email=acme@example.com"}, args...)...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func TestHeadPushBase(t *testing.T) {
	ctx := context.Background()
	folder := t.TempDir()
	path := filepath.Join(automations.WorkbenchDir(folder), "digest.md")
	base := func() db.PushBase { return automations.HeadPushBase(ctx, automations.ScopeWorkbench, path) }
	assert.Equal(t, db.NoPushBase, base(), "no repository")
	gitIn(t, folder, "init", "-q", "-b", "main")
	assert.Equal(t, db.NoPushBase, base(), "no commit yet")
	gitIn(t, folder, "commit", "-q", "--allow-empty", "-m", "one")
	assert.Equal(t, gitIn(t, folder, "rev-parse", "HEAD"), string(base()))
	assert.Equal(t, db.NoPushBase, automations.HeadPushBase(ctx, automations.ScopePersonal, path), "a personal recipe is never pushed")
	require.NoError(t, os.WriteFile(filepath.Join(folder, ".git", "HEAD"), []byte("broken\n"), 0o644))
	assert.Equal(t, db.NoPushBase, base(), "git refuses the repository")
}

// The base counts only while the folder holds the text the owner was shown.
func TestShownPushBase(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(automations.WorkbenchDir(folder), "digest.md")
	write := func(text string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
	}
	gitIn(t, folder, "init", "-q", "-b", "main")
	write("one\n")
	gitIn(t, folder, "add", "-A")
	gitIn(t, folder, "commit", "-q", "-m", "one")
	head := db.PushBase(gitIn(t, folder, "rev-parse", "HEAD"))
	shown := func(text string) db.PushBase {
		return automations.ShownPushBase(context.Background(),
			&db.Automation{Scope: "workbench", Path: path, ContentHash: automations.ContentHash([]byte(text))})
	}
	assert.Equal(t, head, shown("one\n"))
	assert.Equal(t, db.NoPushBase, shown("older\n"), "a pull brought a text the owner did not see")
	write("edited\n")
	assert.Equal(t, head, shown("edited\n"), "an edit that is not committed")
	require.NoError(t, os.Remove(path))
	assert.Equal(t, head, shown("one\n"), "the file is gone, HEAD holds the shown text")
	assert.Equal(t, db.NoPushBase, shown("older\n"), "the file is gone, HEAD holds another text")
}
