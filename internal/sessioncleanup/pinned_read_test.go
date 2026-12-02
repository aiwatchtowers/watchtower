package sessioncleanup

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestGitArgv_PinnedContentReadBlanksThePinnedDirsFilters (#2414 item 10,
// fix round 1): a repository-wide read the repository pass pins to the
// locked git dir lists the filter drivers it blanks from that same git dir
// — its config and config.worktree — not from the folder's repository.
func TestGitArgv_PinnedContentReadBlanksThePinnedDirsFilters(t *testing.T) {
	t.Parallel()
	bin := gitBinOrSkip(t)
	folder := t.TempDir()
	gitIn(t, folder, "init", "-q")
	gitIn(t, folder, "config", "filter.folders.clean", "touch /nonexistent/f")
	pinned := t.TempDir()
	gitIn(t, pinned, "init", "-q")
	gitIn(t, pinned, "config", "filter.pinned.clean", "touch /nonexistent/p")
	gitIn(t, pinned, "config", "extensions.worktreeConfig", "true")
	gitIn(t, pinned, "config", "--worktree", "filter.pinned-wt.clean", "touch /nonexistent/w")
	gitDir := filepath.Join(pinned, ".git")

	args := []string{"diff", "--no-ext-diff", "--no-textconv", "a", "b"}
	argv, err := gitArgv(withBackgroundWrites(context.Background(), gitDir), folder, bin, args)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"-c filter.pinned.clean=", "-c filter.pinned-wt.clean=", "-c core.hooksPath=/dev/null"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "filter.folders") {
		t.Errorf("argv %q blanks the folder's filter, not the pinned dir's", joined)
	}
	if !strings.HasSuffix(joined, " --git-dir="+gitDir+" "+strings.Join(args, " ")) {
		t.Errorf("argv %q is not pinned", joined)
	}
}
