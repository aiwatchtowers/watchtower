package gitpush

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/gittest"
	"watchtower/internal/workbenchgit"
)

func TestIsLocalTrouble(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		&os.PathError{Op: "write", Path: "index", Err: syscall.ENOSPC},
		fmt.Errorf("building: %w", syscall.EDQUOT),
		errors.New("git add: exit status 128: fatal: sha1 file: write error: No space left on device"),
		errors.New("fatal: Unable to create '/acme/.git/refs/remotes/origin/main.lock': File exists."),
	} {
		assert.True(t, isLocalTrouble(err), "%v", err)
	}
	for _, err := range []error{
		errors.New("looking for the pre-push hook: the pre-push hook's place .husky/_ is gone"),
		errors.New("git commit-tree: exit status 128: Author identity unknown"),
		errors.New("fatal: Authentication failed for 'https://example.com/acme/repo.git/'"),
	} {
		assert.False(t, isLocalTrouble(err), "%v", err)
	}
}

func TestCutDetail(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "short", cutDetail("  short\n"))
	assert.Equal(t, strings.Repeat("я", 2000), cutDetail(strings.Repeat("ж", 10)+strings.Repeat("я", 2000)), "the last lines, whole characters")
}

// A process that keeps git's output open for a moment longer than git itself, as
// a fork of a busy process does, is no failure: the recipe is pushed, no attempt
// is counted and the owner reads nothing about it.
func TestPush_OutputHeldOpenIsNoFailure(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	bin, _ := gitbin.Locate()
	held := gittest.LeavesOutputOpen(t, bin)
	r.git = func(string) workbenchgit.Options {
		return workbenchgit.Options{Locate: func() (string, bool) { return held, true }}
	}
	r.runner = r.newRunner()

	r.save("digest", v1)
	r.crashAt("written") // the step is a later run's
	r.run(Request{})
	p := r.wantSynced(true)
	assert.Empty(t, p.Detail)
	assert.Zero(t, p.Attempts)
	assert.Nil(t, p.NextAttemptAt)
	assert.Equal(t, v1, r.onMain("digest"))
	assert.Equal(t, p.PushedCommit, r.head())
	assert.Nil(t, r.wantLine("digest", "In Git · on main").Banner)

	r.colleague("digest", v2)
	r.save("digest", v3)
	r.run(Request{})
	r.wantState("digest", db.PushConflict)
	c, err := Compare(context.Background(), r.runner, r.path("digest"))
	require.NoError(t, err)
	assert.Equal(t, v2, *c.MainText)
}
