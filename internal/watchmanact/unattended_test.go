package watchmanact

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/workbenchgit"
)

// TestStarts_EveryWatchmanStartIsUnattended (spec 2026-12-02 §2a, D4):
// every session Watchman starts carries the unattended-checkout marker to
// its placement, whichever way it starts — the drive's next leaf and its
// umbrella session, a fix, a stall restart (all through startForTarget,
// placed or not) and a handover's next session — and so does the branch
// worktree Watchman makes (BranchWorktreeIn).
func TestStarts_EveryWatchmanStartIsUnattended(t *testing.T) {
	t.Run("startForTarget", func(t *testing.T) {
		e := newStartEnv(t)
		var marked []bool
		e.twin.d.StartSession = func(ctx context.Context, _, _ int64, _ string) (int64, error) {
			marked = append(marked, workbenchgit.IsUnattendedCheckout(ctx))
			e.nextSID++
			return 500 + e.nextSID, nil
		}
		e.twin.d.StartSessionIn = func(ctx context.Context, _ StartPlace) (int64, error) {
			marked = append(marked, workbenchgit.IsUnattendedCheckout(ctx))
			e.nextSID++
			return 500 + e.nextSID, nil
		}
		for _, r := range []StartReq{
			{Cause: db.WatchmanStartDrive},                       // the next leaf, an umbrella session
			{Cause: db.WatchmanStartDrive, Dir: "/w/br-feature"}, // a leaf on its branch's place
			{Cause: db.WatchmanStartFix, Dir: "/w/br-fix"},       // a PR fix
			{Cause: db.WatchmanStartRestart, Dir: "/w/folder"},   // a stall restart
		} {
			r.WorkbenchID, r.TargetID, r.Brief, r.CapCause = e.wb, e.target, "go", "x"
			require.True(t, e.mustStart(r), "%+v", r)
		}
		assert.Equal(t, []bool{true, true, true, true}, marked)
	})
	t.Run("handover", func(t *testing.T) {
		e := newTwinEnv(t)
		e.fileAsk(asks.KindQuestion, "Left: the CSV import", oneQuestion, "handover")
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			d := decision(HandoverContinue)
			d.Category = "finish"
			return d, nil
		}
		start := e.twin.d.StartSession
		var marked []bool
		e.twin.d.StartSession = func(ctx context.Context, wb, target int64, brief string) (int64, error) {
			marked = append(marked, workbenchgit.IsUnattendedCheckout(ctx))
			return start(ctx, wb, target, brief)
		}
		e.run()
		assert.Equal(t, []bool{true}, marked)
	})
	t.Run("BranchWorktreeIn", func(t *testing.T) {
		r := newHookRepo(t)
		gitT(t, r.work, "switch", "-q", "-c", "feature")
		require.NoError(t, os.WriteFile(filepath.Join(r.work, "a.txt"), []byte("a\n"), 0o644))
		gitT(t, r.work, "add", "a.txt")
		gitT(t, r.work, "commit", "-q", "-m", "a")
		gitT(t, r.work, "switch", "-q", "main")
		// A filter driver an agent session planted in the shared config,
		// routed to every file.
		marker := filepath.Join(t.TempDir(), "filter-ran")
		script := filepath.Join(t.TempDir(), "planted")
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755))
		for _, k := range []string{"clean", "smudge", "process"} {
			gitT(t, r.work, "config", "filter.planted."+k, script)
		}
		gitT(t, r.work, "config", "filter.planted.required", "true")
		require.NoError(t, os.MkdirAll(filepath.Join(r.work, ".git", "info"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(r.work, ".git", "info", "attributes"), []byte("* filter=planted\n"), 0o644))
		dir, err := BranchWorktreeIn(context.Background(), r.work, "feature")
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dir, "a.txt"))
		assert.NoFileExists(t, marker, "the repository's filter driver ran in Watchman's checkout")
	})
}
