package sessionstart

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/logredact"
	"watchtower/internal/workbenchgit"
)

// TestPlacement_UnattendedCtxBlanksPlantedFilter (spec 2026-12-02 §2a): the
// unattended-checkout marker Watchman sets on its start's ctx reaches the
// placement through Start, so the session's worktree is made without the
// filter driver an agent planted in the repository's config. An owner's
// start (no marker) still runs it, as before.
func TestPlacement_UnattendedCtxBlanksPlantedFilter(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unattended bool
	}{{"watchman", true}, {"owner", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			// A process command only when the checkout must not run it: the
			// planted script does not speak git's filter protocol.
			marker := plantFilter(t, w.folder, tc.unattended)
			ctx := context.Background()
			if tc.unattended {
				ctx = workbenchgit.WithUnattendedCheckout(ctx)
			}
			tid := w.target("Fix the bug")
			res, err := Start(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "worktree"})
			require.NoError(t, err)
			w.launched(res.SessionID)
			r := w.row(res.SessionID)
			require.NotEmpty(t, r.branch, "the session got its worktree")
			assert.Equal(t, "hi\n", readText(t, filepath.Join(r.folder, "README.md")))
			if tc.unattended {
				assert.NoFileExists(t, marker, "the repository's filter driver ran in Watchman's checkout")
			} else {
				assert.FileExists(t, marker, "the owner's start no longer runs the repository's filter")
			}
		})
	}
}

// plantFilter names a filter driver in dir's own config, routes every file
// to it and returns the marker its run leaves.
func plantFilter(t *testing.T, dir string, process bool) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.Join(t.TempDir(), "planted")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755))
	keys := []string{"clean", "smudge"}
	if process {
		keys = append(keys, "process")
	}
	set := func(k, v string) {
		cmd := exec.Command("git", "config", k, v)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	for _, k := range keys {
		set("filter.planted."+k, script)
	}
	set("filter.planted.required", "true")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("* filter=planted\n"), 0o644))
	return marker
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// TestPlacement_UnattendedStartFailsWithoutItsWorktree (#2568 X1): a
// Watchman start whose worktree cannot be made — the folder is no git
// repository, or the unattended guard refuses a repository whose config
// includes another file — fails with the reason and never launches in the
// shared folder; the owner's start keeps the folder fallback.
func TestPlacement_UnattendedStartFailsWithoutItsWorktree(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unattended bool
		include    bool
	}{
		{"watchman, no repository", true, false},
		{"watchman, guard refusal", true, true},
		{"owner, no repository", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			wb := w.wb
			if tc.include {
				// The refusal names the key, and this key carries a path.
				cmd := exec.Command("git", "config", "includeIf.gitdir:/planted-dir/planted-file.path", filepath.Join(t.TempDir(), "other"))
				cmd.Dir = w.folder
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", out)
			} else {
				plain, err := w.db.CreateWorkbench("plain", t.TempDir())
				require.NoError(t, err)
				wb = plain
			}
			ctx := context.Background()
			if tc.unattended {
				ctx = workbenchgit.WithUnattendedCheckout(ctx)
			}
			res, err := Start(ctx, w.deps(), handlers.StartRequest{Workbench: wb, Brief: "go", Place: "worktree"})
			if !tc.unattended {
				require.NoError(t, err)
				w.launched(res.SessionID)
				assert.True(t, strings.HasPrefix(w.notice(res.SessionID), "Started in the folder: "), w.notice(res.SessionID))
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "worktree")
			r := w.row(res.SessionID)
			assert.True(t, r.failed, "the row is failed")
			assert.NotEmpty(t, r.agentError)
			assert.Equal(t, logredact.Full(err), w.notice(res.SessionID), "the row keeps the whole reason")
			assert.True(t, strings.HasPrefix(logredact.Full(err), r.agentError), "agent_error is its clipped start")
			if tc.include {
				// FILES-01: what a log line prints (%v) names no path; the
				// row and the owner's card (logredact.Full) keep it.
				assert.NotContains(t, fmt.Sprintf("%v", err), "planted")
				assert.Contains(t, w.notice(res.SessionID), "planted-dir/planted-file")
				// The method watchmanact's stored reasons look for.
				var words interface{ GitWords() string }
				require.ErrorAs(t, err, &words)
				assert.Contains(t, words.GitWords(), "planted-dir/planted-file")
			}
			assert.Empty(t, r.branch)
			assert.Empty(t, w.list(), "nothing launched in the shared folder")
		})
	}
}
