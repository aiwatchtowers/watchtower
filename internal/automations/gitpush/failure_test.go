package gitpush

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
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
