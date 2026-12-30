package watchmanact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
)

// TestFILES01_WatchmanRunnerErrorsCarryNoGitText: what git and gh print, and
// the paths they ran in, stay out of Error(), which the logs print; the
// owner's text (logredact.Full) keeps them.
func TestFILES01_WatchmanRunnerErrorsCarryNoGitText(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	const secret = "acme-secret-repo"
	broken := filepath.Join(root, secret)
	require.NoError(t, os.Mkdir(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("not a gitfile\n"), 0o600))
	gone := filepath.Join(root, "acme-secret-gone")

	check := func(name string, err error, secretText string) {
		t.Helper()
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), secretText, name)
		assert.NotContains(t, err.Error(), root, name)
		assert.Contains(t, logredact.Full(err), secretText, name)
	}

	_, err := GitRead(ctx, broken, "git", "rev-parse", "HEAD")
	check("GitRead", err, secret)
	_, err = GroupRun(ctx, broken, "git", "rev-parse", "HEAD")
	check("GroupRun", err, secret)
	_, err = runGit(ctx, broken, "rev-parse", "HEAD")
	check("runGit", err, secret)
	_, err = WorktreeRoot(ctx, broken)
	check("WorktreeRoot", err, secret)
	check("EnsureHooks", EnsureHooks(ctx, broken, t.TempDir()), secret)
	// A process that cannot start in a gone folder names no path.
	for name, run := range map[string]RunFunc{"ExecRun": ExecRun, "GitRead": GitRead, "GroupRun": GroupRun} {
		_, err = run(ctx, gone, "git", "rev-parse", "HEAD")
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "acme-secret-gone", name)
	}

	_, err = ReadGuardPR(ctx, func(context.Context, string, string, ...string) ([]byte, error) {
		return GroupRun(ctx, root, "sh", "-c", "echo 'GraphQL: acme-secret-branch' >&2; exit 1")
	}, db.GuardPR{Repo: "acme/web", Number: 7})
	check("ReadGuardPR", err, "acme-secret-branch")
}

// TestFILES01_WatchmanMergeLogsNoGhText: a failed merge call logs the class
// of gh's answer, not its words.
func TestFILES01_WatchmanMergeLogsNoGhText(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.mergeErr = errors.New("HTTP 502: acme-secret-repo")
	logged := captureLog(t)
	e.run()
	assert.Contains(t, logged.String(), "gh pr merge 7 failed")
	assert.NotContains(t, logged.String(), "acme-secret")
}
