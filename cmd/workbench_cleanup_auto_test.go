package cmd

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWaitCleanupLock_SaysItWaits (#2131): a free lock is taken at once and
// silently; a held one prints the notice, then waits only up to its bound.
func TestWaitCleanupLock_SaysItWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo.cleanup.lock")
	var notice bytes.Buffer
	unlock, err := waitCleanupLock(context.Background(), path, &notice, time.Second)
	if err != nil || notice.Len() != 0 {
		t.Fatalf("free lock: err %v, notice %q", err, notice.String())
	}
	defer unlock()
	if _, err := waitCleanupLock(context.Background(), path, &notice, 0); err == nil {
		t.Fatal("a held lock was taken")
	}
	if !strings.Contains(notice.String(), "waiting for another cleanup") {
		t.Fatalf("notice %q", notice.String())
	}
}

// TestCleanupRequest_PruneBuildsOnlyForAnUnnamedApply (#2131): only an
// apply that names no item asks to drop kept worktrees' build output.
func TestCleanupRequest_PruneBuildsOnlyForAnUnnamedApply(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	for name, tc := range map[string]struct {
		f    cleanupFlags
		want bool
	}{
		"plan":        {f: cleanupFlags{session: 5}},
		"apply":       {f: cleanupFlags{session: 5, apply: true}, want: true},
		"named apply": {f: cleanupFlags{session: 5, apply: true, items: []string{"branch:x"}}},
	} {
		req, err := cleanupRequest(tc.f, true, noEnv)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if req.PruneBuilds != tc.want {
			t.Errorf("%s: PruneBuilds = %v, want %v", name, req.PruneBuilds, tc.want)
		}
	}
}

// TestProj18_CleanupAutomaticFlag (#2987 §3.1): --automatic marks a session
// plan or apply as automatic (the placed session's exit cleanup), which
// obeys the workbench's cleanup mode; without it the request ignores the
// mode; a sweep (the owner's Clean Up) refuses it.
func TestProj18_CleanupAutomaticFlag(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	for name, tc := range map[string]struct {
		f    cleanupFlags
		want bool
	}{
		"plan":            {f: cleanupFlags{session: 5}},
		"automatic plan":  {f: cleanupFlags{session: 5, automatic: true}, want: true},
		"automatic apply": {f: cleanupFlags{session: 5, workbench: 2, automatic: true, apply: true, items: []string{"branch:x"}}, want: true},
		"explicit apply":  {f: cleanupFlags{session: 5, workbench: 2, apply: true, items: []string{"branch:x"}}},
	} {
		req, err := cleanupRequest(tc.f, true, noEnv)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if req.Automatic != tc.want {
			t.Errorf("%s: Automatic = %v, want %v", name, req.Automatic, tc.want)
		}
	}
	_, err := cleanupRequest(cleanupFlags{workbench: 2, sweep: true, automatic: true}, false, noEnv)
	if err == nil || !strings.Contains(err.Error(), "--automatic") {
		t.Fatalf("a sweep with --automatic: err %v, want a usage error naming the flag", err)
	}
	// An unnamed apply also prunes builds and the coach's scratch folders:
	// more than the placed session's own worktree and branch.
	_, err = cleanupRequest(cleanupFlags{session: 5, workbench: 2, apply: true, automatic: true}, true, noEnv)
	if err == nil || !strings.Contains(err.Error(), "--automatic") {
		t.Fatalf("--automatic --apply without --item: err %v, want a usage error naming the flag", err)
	}
	if workbenchCleanupCmd.Flags().Lookup("automatic") == nil {
		t.Fatal("workbench cleanup has no --automatic flag")
	}
}
