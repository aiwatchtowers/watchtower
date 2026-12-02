package watchmanact

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitRead runs git with the hardened read config: a checkout whose config
// names a signature program for log reads never runs it.
func TestGitRead_IgnoresTheCheckoutsCommands(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir)
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "gpg.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755)) // #nosec G306 -- test script
	// A signed-looking commit: log.showSignature would hand it to gpg.program.
	tree := gitOutput(t, dir, "rev-parse", "HEAD^{tree}")
	obj := "tree " + tree + "\nauthor t <t@example.com> 1700000000 +0000\ncommitter t <t@example.com> 1700000000 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n junk\n -----END PGP SIGNATURE-----\n\nsigned\n"
	sha := gitOutputIn(t, dir, obj, "hash-object", "-t", "commit", "-w", "--stdin")
	gitCmd(t, dir, "update-ref", "refs/heads/main", sha)
	gitCmd(t, dir, "config", "log.showSignature", "true")
	gitCmd(t, dir, "config", "gpg.program", script)
	out, err := GitRead(context.Background(), dir, "git", "log", "--format=%s", "-n", "1")
	require.NoError(t, err)
	assert.Equal(t, "signed", strings.TrimSpace(string(out)))
	_, statErr := os.Stat(marker)
	assert.True(t, errors.Is(statErr, os.ErrNotExist), "the checkout's gpg.program must not run")
	// The same read through plain ExecRun does run it (the hole GitRead closes).
	_, _ = ExecRun(context.Background(), dir, "git", "log", "--format=%s", "-n", "1")
	_, statErr = os.Stat(marker)
	require.NoError(t, statErr, "the fixture must reach gpg.program without the hardened args")

	_, err = GitRead(context.Background(), dir, "git", "rev-parse", "--verify", "--quiet", "refs/heads/nope")
	var ec interface{ ExitCode() int }
	require.ErrorAs(t, err, &ec, "the exit code is kept")
	assert.Equal(t, 1, ec.ExitCode())
}

// The background git reads go through ReadRun, not Run.
func TestTwinReads_GoThroughReadRun(t *testing.T) {
	var reads []string
	tw := NewTwin(TwinDeps{
		Run: func(context.Context, string, string, ...string) ([]byte, error) {
			return nil, errors.New("a git read must not use Run")
		},
		ReadRun: func(_ context.Context, _, name string, args ...string) ([]byte, error) {
			reads = append(reads, name+" "+strings.Join(args, " "))
			if args[0] == "worktree" {
				return []byte("worktree /r\nbranch refs/heads/feature/x\n"), nil
			}
			return []byte("abc\n"), nil
		},
	})
	ctx := context.Background()
	dir, err := tw.branchCheckout(ctx, "/r", "feature/x")
	require.NoError(t, err)
	assert.Equal(t, "/r", dir)
	_, err = tw.localMain(ctx, "/r", "main")
	require.NoError(t, err)
	in, err := IsAncestor(ctx, tw.read, "/r", "a", "b")
	require.NoError(t, err)
	assert.True(t, in)
	assert.Equal(t, []string{"git worktree list --porcelain", "git rev-parse --verify refs/remotes/origin/main^{commit}",
		"git merge-base --is-ancestor a b"}, reads)
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	return gitOutputIn(t, dir, "", args...)
}

func gitOutputIn(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(stdin)
	out, err := cmd.Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}
