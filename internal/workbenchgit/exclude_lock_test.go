package workbenchgit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"watchtower/internal/devpack"
)

// Every writer of info/exclude — devpack's marked block and this package's
// one-line appends — takes the same lock, so concurrent writers never lose
// each other's lines.
func TestGitExclude_ConcurrentWritersKeepAllLines(t *testing.T) {
	repo := newRepo(t)
	common := filepath.Join(repo, ".git")
	const n = 20
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if i%2 == 0 {
				_, err := devpack.EnsureGitExclude(t.Context(), repo, []string{fmt.Sprintf("a%d/", i)})
				errs <- err
				return
			}
			errs <- ensureExcludeLine(t.Context(), common, "t", fmt.Sprintf("/b%d/", i))
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("writer: %v", err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(common, "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	count := func(want string) int {
		c := 0
		for _, l := range lines {
			if l == want {
				c++
			}
		}
		return c
	}
	for i := range n {
		want := fmt.Sprintf("/b%d/", i)
		if i%2 == 0 {
			want = fmt.Sprintf("/a%d/", i)
		}
		if got := count(want); got != 1 {
			t.Errorf("%s appears %d times, want 1:\n%s", want, got, raw)
		}
	}
	begins, ends := 0, 0
	for _, l := range lines {
		if strings.HasPrefix(l, "# >>> watchtower-project") {
			begins++
		}
		if l == "# <<< watchtower-project" {
			ends++
		}
	}
	if begins != 1 || ends != 1 {
		t.Errorf("block markers: begin %d, end %d, want 1 each:\n%s", begins, ends, raw)
	}
}

// A line already present returns before the lock: a done ctx still
// succeeds and no lock file is created.
func TestEnsureExcludeLine_AlreadyPresentTakesNoLock(t *testing.T) {
	common := filepath.Join(t.TempDir(), ".git")
	if err := os.MkdirAll(filepath.Join(common, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(common, "info", "exclude"), []byte(worktreeExcludeLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := ensureExcludeLine(cancelled, common, "session worktrees", worktreeExcludeLine); err != nil {
		t.Fatalf("present line: %v", err)
	}
	if _, err := os.Stat(filepath.Join(common, "info", "watchtower-exclude.lock")); !os.IsNotExist(err) {
		t.Fatalf("a no-op ensure must not create the lock file: %v", err)
	}
	if err := ensureExcludeLine(cancelled, common, "include staging", includeStageExcludeLine); !errors.Is(err, context.Canceled) {
		t.Fatalf("a missing line under a done ctx: err=%v, want context.Canceled", err)
	}
}
