package gitpush

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/workbenchgit"
)

const forkDetail = "git reads origin from one repository and pushes to another. Give origin one address, then press Try Again."

// onBothSides puts text on main and on the folder's branch, pushed by hand.
func (r *rig) onBothSides(slug, text string) {
	r.t.Helper()
	r.commit(slug, text)
	gitIn(r.t, r.work, "push", "-q", "origin", "main")
}

func TestPush_SendsApprovedTextNotLaterEdit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	writeFile(t, r.path("digest"), v2, 0o644)

	rep := r.run(Request{})
	assert.Equal(t, []RowResult{{Path: r.path("digest"), WorkbenchID: r.wb, Op: "write", State: "pushed", Generation: 1}}, rep.Results)
	assert.Equal(t, v1, r.onMain("digest"))
	got, err := os.ReadFile(r.path("digest"))
	require.NoError(t, err)
	assert.Equal(t, v2, string(got), "the later edit stays")

	p := r.wantState("digest", db.PushPushed)
	assert.Equal(t, r.blob(v1), p.PushedBlob)
	assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), p.PushedCommit)
	assert.Equal(t, "automations: add digest", gitIn(t, r.origin, "log", "-1", "--format=%s", "main"))
}

func TestPush_BackToHeadTextAfterOwnPush(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.onBothSides("digest", v1)
	r.save("digest", v2)
	r.run(Request{})
	require.Equal(t, v2, r.onMain("digest"))

	r.save("digest", v1)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v1, r.onMain("digest"))
}

func TestPush_BackToAbsentAfterOwnPush(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	require.Equal(t, v1, r.onMain("digest"))

	r.queueDelete("digest", false)
	r.run(Request{})
	p := r.wantState("digest", db.PushPushed)
	assert.Empty(t, r.onMain("digest"))
	assert.Empty(t, p.PushedBlob, "main has no such file now")
	assert.NotEmpty(t, p.PushedCommit)
}

func TestPush_BackToTextCommittedOnBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v2)
	r.run(Request{})
	r.commit("digest", v2)
	r.save("digest", v3)
	r.run(Request{})
	require.Equal(t, v3, r.onMain("digest"))

	r.save("digest", v2)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v2, r.onMain("digest"))
}

func TestPush_ConfirmedBranchTextIsNotSent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before func(r *rig)
		main   string
	}{
		"never pushed": {func(*rig) {}, ""},
		"pushed before": {func(r *rig) {
			r.save("digest", v1)
			r.run(Request{})
			r.wantState("digest", db.PushPushed)
		}, v1},
		"main once equal to it": {func(r *rig) {
			r.onBothSides("digest", v1)
			r.confirm("digest", v1)
			r.run(Request{})
			r.wantState("digest", db.PushPushed)
		}, v1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			tc.before(r)
			r.commit("digest", v2)
			r.confirm("digest", v2)
			r.run(Request{})
			r.wantState("digest", db.PushIdle)
			assert.Equal(t, tc.main, r.onMain("digest"))
		})
	}
}

func TestPush_SavedBranchTextIsSent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.commit("digest", v1)
	r.save("digest", v1)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v1, r.onMain("digest"))
}

func TestPush_SaveBringsBackPushedDeletion(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.onBothSides("digest", v1)
	r.save("digest", v1)
	r.queueDelete("digest", false)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	require.Empty(t, r.onMain("digest"))

	r.save("digest", v1) // HEAD still has it
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v1, r.onMain("digest"))
}

func TestPush_IdleKeepsPushedBlob(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	before := r.wantState("digest", db.PushPushed)

	r.commit("digest", v2)
	r.confirm("digest", v2)
	r.run(Request{})
	p := r.wantState("digest", db.PushIdle)
	assert.Equal(t, r.blob(v1), p.PushedBlob)
	assert.Equal(t, before.PushedCommit, p.PushedCommit)
}

func TestPush_SomebodyRevertedOursIsConflict(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.onBothSides("digest", v1)
	r.save("digest", v2)
	r.run(Request{})
	require.Equal(t, v2, r.onMain("digest"))
	r.colleague("digest", v1)

	r.save("digest", v3)
	r.run(Request{})
	p := r.wantState("digest", db.PushConflict)
	assert.Equal(t, v1, r.onMain("digest"))
	assert.Equal(t, r.blob(v2), p.PushedBlob)
	assert.Nil(t, p.NextAttemptAt)
}

func TestPush_DeleteConflict(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.onBothSides("digest", v1)
	r.save("digest", v1)
	r.colleague("digest", v2)
	r.queueDelete("digest", false)
	r.run(Request{})
	r.wantState("digest", db.PushConflict)
	assert.Equal(t, v2, r.onMain("digest"))
}

// Set aside.

func (r *rig) leaveBench() {
	_, err := r.d.Exec(`UPDATE workbench_folders SET removed_at = '2026-12-27T09:00:00Z' WHERE folder_path = ?`, r.work)
	require.NoError(r.t, err)
}

func (r *rig) onlyOnThisMac() {
	_, err := devpack.EnsureGitExclude(context.Background(), r.work, []string{devpack.AutomationsExcludeLine})
	require.NoError(r.t, err)
}

func (r *rig) wantSetAside(slug string) {
	r.t.Helper()
	r.run(Request{})
	p := r.wantState(slug, db.PushIdle)
	assert.Nil(r.t, p.NextAttemptAt)
	assert.Empty(r.t, r.onMain(slug))
}

func TestPush_FolderLeftTheBench(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.leaveBench()
	r.wantSetAside("digest")
}

func TestPush_FolderIsLocalOnly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.onlyOnThisMac()
	r.wantSetAside("digest")
}

func TestPush_NoOriginRemote(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	gitIn(t, r.work, "remote", "remove", "origin")
	r.wantSetAside("digest")
}

func TestPush_DeletedFileStillPresent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.onBothSides("digest", v1)
	r.save("digest", v1)
	r.queueDelete("digest", true)
	r.run(Request{})
	p := r.wantState("digest", db.PushPending)
	require.NotNil(t, p.NextAttemptAt)
	assert.Equal(t, rigNow.Add(time.Minute), *p.NextAttemptAt)

	r.clock.Advance(59 * time.Second)
	r.run(Request{RetryNow: true})
	r.wantState("digest", db.PushPending)

	r.clock.Advance(time.Second)
	r.run(Request{})
	r.wantState("digest", db.PushIdle)
	assert.Equal(t, v1, r.onMain("digest"))
}

// Results.

func TestPush_ResultTable(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prepare  func(r *rig)
		runs     int
		state    string
		attempts int
		next     time.Duration // 0: none
		detail   string
	}{
		"pushed":            {func(*rig) {}, 1, db.PushPushed, 0, 0, ""},
		"already on main":   {func(r *rig) { r.colleague("digest", v1) }, 1, db.PushPushed, 0, 0, ""},
		"raced":             {func(r *rig) { writeFile(r.t, r.refLock(), "", 0o644) }, 1, db.PushPending, 1, 30 * time.Second, ""},
		"server refuses":    {(*rig).serverRefuses, 1, db.PushRefusedRemote, 0, 0, "main is protected"},
		"hook refuses":      {(*rig).hookRefuses, 1, db.PushRefusedHook, 0, 0, "acme check failed"},
		"offline":           {(*rig).offline, 1, db.PushWaitingNetwork, 1, 30 * time.Second, ""},
		"offline for long":  {(*rig).offline, 4, db.PushWaitingNetwork, 4, 30 * time.Minute, ""},
		"fails once":        {(*rig).badAddress, 1, db.PushPending, 1, 30 * time.Second, "nowhere.git"},
		"fails twice":       {(*rig).badAddress, 2, db.PushPending, 2, 2 * time.Minute, "nowhere.git"},
		"fails three times": {(*rig).badAddress, 3, db.PushRefusedSetup, 0, 0, "nowhere.git"},
		"push times out":    {(*rig).pushesTimeOut, 2, db.PushPending, 2, 2 * time.Minute, ""},
		"push times out three times": {(*rig).pushesTimeOut, 3, db.PushRefusedHook, 0, 0,
			"The repository's pre-push hook did not finish in 5 minutes."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.save("digest", v1)
			tc.prepare(r)
			for range tc.runs {
				if next := r.row("digest").NextAttemptAt; next != nil {
					r.clock.Set(*next)
				}
				require.Len(t, r.run(Request{}).Results, 1)
			}
			p := r.wantState("digest", tc.state)
			assert.Equal(t, tc.attempts, p.Attempts)
			if tc.next == 0 {
				assert.Nil(t, p.NextAttemptAt)
			} else if assert.NotNil(t, p.NextAttemptAt) {
				assert.Equal(t, r.clock.Now().Add(tc.next), *p.NextAttemptAt)
			}
			assert.Contains(t, p.Detail, tc.detail)
			assert.NotContains(t, p.Detail, "failed to push some refs")
		})
	}
}

func TestPush_RacedThreeTimesWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	tries := filepath.Join(r.root, "tries")
	r.script(filepath.Join(r.work, ".git/hooks/pre-push"), "echo try >> '"+tries+"'")
	writeFile(t, r.refLock(), "", 0o644)
	r.save("digest", v1)
	r.run(Request{})
	assert.Equal(t, "Main or the folder kept changing during the push.", r.wantState("digest", db.PushPending).Detail)
	log, err := os.ReadFile(tries)
	require.NoError(t, err)
	assert.Equal(t, 3, strings.Count(string(log), "try"))

	require.NoError(t, os.Remove(r.refLock()))
	assert.Empty(t, r.run(Request{}).Results, "not before its time")
	r.clock.Advance(30 * time.Second)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
}

func TestPush_NetworkWaitDoesNotCountAsFailures(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	next := func(state string, attempts int) {
		t.Helper()
		r.run(Request{RetryNow: true})
		assert.Equal(t, attempts, r.wantState("digest", state).Attempts)
	}
	r.offline()
	for i := range 3 {
		next(db.PushWaitingNetwork, i+1)
	}
	r.badAddress()
	next(db.PushPending, 1)
	next(db.PushPending, 2)
	r.offline()
	next(db.PushWaitingNetwork, 1)
	r.badAddress()
	next(db.PushPending, 1)
	next(db.PushPending, 2)
	next(db.PushRefusedSetup, 0)
}

func TestPush_RefusedAgainKeepsNotifiedAt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.serverRefuses()
	r.save("digest", v1)
	r.run(Request{})
	told := r.wantState("digest", db.PushRefusedRemote)
	require.NoError(t, r.d.MarkAutomationPushNotified(told, r.clock.Now()))

	r.run(Request{RetryNow: true})
	assert.NotNil(t, r.wantState("digest", db.PushRefusedRemote).NotifiedAt, "refused again: silent")

	r.offline()
	r.run(Request{RetryNow: true})
	p := r.wantState("digest", db.PushRefusedRemote)
	assert.NotNil(t, p.NotifiedAt, "nothing was learned offline")
	assert.Contains(t, p.Detail, "main is protected")
	r.online()

	r.serverAccepts()
	r.hookRefuses()
	r.run(Request{RetryNow: true})
	assert.Nil(t, r.wantState("digest", db.PushRefusedHook).NotifiedAt, "another refusal is news")
}

func TestPush_EmptyOriginIsRefusedSetup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	gitIn(t, r.root, "init", "-q", "--bare", "empty.git")
	r.setURL(filepath.Join(r.root, "empty.git"))
	r.run(Request{})
	assert.Contains(t, r.wantState("digest", db.PushRefusedSetup).Detail, "origin has no default branch")
}

func TestPush_ForkPushURLIsRefusedSetup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	gitIn(t, r.root, "init", "-q", "--bare", "fork.git")
	gitIn(t, r.work, "remote", "set-url", "--push", "origin", filepath.Join(r.root, "fork.git"))
	r.run(Request{})
	assert.Equal(t, forkDetail, r.wantState("digest", db.PushRefusedSetup).Detail)

	gitIn(t, r.work, "remote", "set-url", "--push", "origin", r.origin)
	r.run(Request{Path: r.path("digest")})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v1, r.onMain("digest"))

	// One repository over https and over ssh: the run gets as far as the network.
	r.save("digest", v2)
	r.setURL("https://127.0.0.1:1/acme/repo.git")
	gitIn(t, r.work, "remote", "set-url", "--push", "origin", "git@127.0.0.1:acme/repo.git")
	r.run(Request{})
	r.wantState("digest", db.PushWaitingNetwork)
}

// main has a husky hook, and this checkout never ran husky's install: nobody
// can tell that the hook would run, so nothing goes out and the owner is told.
func TestPush_HookPlaceNotProvenIsRefusedSetup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	dir := r.colleagueClone()
	r.script(filepath.Join(dir, ".husky/pre-push"), "exit 0")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "husky")
	gitIn(t, dir, "push", "-q", "origin", "HEAD")
	gitIn(t, r.work, "config", "core.hooksPath", ".husky/_")
	r.save("digest", v1)
	for range 3 {
		r.run(Request{RetryNow: true})
		assert.Contains(t, r.row("digest").Detail, ".husky/pre-push")
	}
	r.wantState("digest", db.PushRefusedSetup)
	assert.Empty(t, r.onMain("digest"))
}

// A lock another git left is trouble of this moment, not of the setup.
func TestPush_LocalTroubleNeverRefusesSetup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.colleague("other", v1)
	lock := filepath.Join(r.work, ".git/refs/remotes/origin/main.lock")
	writeFile(t, lock, "", 0o644)
	for i := range 4 {
		r.run(Request{RetryNow: true})
		p := r.wantState("digest", db.PushPending)
		assert.Equal(t, i+1, p.Attempts)
		assert.Contains(t, p.Detail, "File exists")
	}
	require.NoError(t, os.Remove(lock))
	r.run(Request{RetryNow: true})
	r.wantState("digest", db.PushPushed)
}

// Due rows.

func TestPush_DueRows(t *testing.T) {
	t.Parallel()
	due := func(r *rig, req Request) []string {
		r.t.Helper()
		var slugs []string
		for _, res := range r.run(req).Results {
			slugs = append(slugs, strings.TrimSuffix(filepath.Base(res.Path), ".md"))
		}
		return slugs
	}
	t.Run("the retry steps", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.offline()
		r.save("digest", v1)
		require.Equal(t, []string{"digest"}, due(r, Request{}))
		for _, wait := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
			r.clock.Advance(wait - time.Second)
			assert.Empty(t, due(r, Request{}), "before %s", wait)
			r.clock.Advance(time.Second)
			assert.Equal(t, []string{"digest"}, due(r, Request{}), "at %s", wait)
		}
	})
	t.Run("retry now", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.offline()
		r.save("digest", v1)
		due(r, Request{})
		r.online()
		assert.Equal(t, []string{"digest"}, due(r, Request{RetryNow: true}))
		r.wantState("digest", db.PushPushed)

		r.serverRefuses()
		r.save("digest", v2)
		due(r, Request{})
		r.wantState("digest", db.PushRefusedRemote)
		assert.Empty(t, due(r, Request{}))
		assert.Equal(t, []string{"digest"}, due(r, Request{RetryNow: true}))

		r.serverAccepts()
		r.hookRefuses()
		due(r, Request{RetryNow: true})
		r.wantState("digest", db.PushRefusedHook)
		assert.Empty(t, due(r, Request{RetryNow: true}), "only a new save clears a hook's refusal")
	})
	t.Run("one path", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.onBothSides("digest", v1)
		r.save("digest", v1)
		r.save("other", v1)
		r.queueDelete("digest", true)
		r.clock.Advance(time.Minute)
		due(r, Request{Path: r.path("digest")})
		r.wantState("digest", db.PushIdle)
		r.wantState("other", db.PushPending)

		require.NoError(t, os.Remove(r.path("digest")))
		assert.Empty(t, due(r, Request{RetryNow: true, Path: ""})[1:], "an idle deletion waits for the owner")
		r.wantState("digest", db.PushIdle)
		due(r, Request{Path: r.path("digest")})
		r.wantState("digest", db.PushPushed)

		_, err := r.runner.Run(context.Background(), Request{Path: r.path("unknown")})
		assert.ErrorIs(t, err, db.ErrAutomationPushNotFound)
	})
	t.Run("one path that waits for a decision", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.hookRefuses()
		r.save("hooked", v1)
		r.colleague("changed", v2)
		r.save("changed", v1)
		r.run(Request{})
		r.wantState("hooked", db.PushRefusedHook)
		r.wantState("changed", db.PushConflict)
		require.NoError(t, os.Remove(filepath.Join(r.work, ".git/hooks/pre-push")))
		for _, slug := range []string{"hooked", "changed"} {
			before := r.row(slug)
			_, err := r.runner.Run(context.Background(), Request{Path: r.path(slug)})
			require.ErrorIs(t, err, ErrNotRetryable, slug)
			assert.Equal(t, before, r.row(slug))
		}
	})
	t.Run("a refused deletion can be tried again", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.onBothSides("digest", v1)
		r.save("digest", v1)
		r.hookRefuses()
		r.queueDelete("digest", false)
		r.run(Request{})
		r.wantState("digest", db.PushRefusedHook)
		require.NoError(t, os.Remove(filepath.Join(r.work, ".git/hooks/pre-push")))
		r.run(Request{Path: r.path("digest")})
		r.wantState("digest", db.PushPushed)
		assert.Empty(t, r.onMain("digest"))
	})
	t.Run("a new save takes the folder's refused rows", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.serverRefuses()
		r.save("remote", v1)
		r.run(Request{})
		r.serverAccepts()
		r.save("setup", v1)
		_, err := r.d.Exec(`UPDATE automation_pushes SET state = 'refused_setup' WHERE path = ?`, r.path("setup"))
		require.NoError(t, err)
		elsewhere := r.folder("elsewhere", "main")
		r.approveIn(r.bench("second", elsewhere), elsewhere, "far", v1, true)
		_, err = r.d.Exec(`UPDATE automation_pushes SET state = 'refused_setup' WHERE path = ?`, recipeIn(elsewhere, "far"))
		require.NoError(t, err)
		require.Empty(t, due(r, Request{}))

		r.clock.Advance(time.Second)
		r.save("fresh", v1)
		assert.ElementsMatch(t, []string{"remote", "setup", "fresh"}, due(r, Request{}))
	})
	t.Run("the folder step", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		var steps int
		ready := false
		r.runner.Step = func(context.Context, workbenchgit.Options, workbenchgit.RecipeStep) (bool, error) {
			steps++
			return ready, nil
		}
		r.save("digest", v1)
		r.run(Request{})
		p := r.wantState("digest", db.PushPushed)
		require.False(t, p.Synced)
		require.Equal(t, 1, p.Attempts)
		assert.Equal(t, r.clock.Now().Add(30*time.Second), *p.NextAttemptAt)

		assert.Empty(t, due(r, Request{}))
		r.offline() // the step needs no network
		r.clock.Advance(30 * time.Second)
		assert.Equal(t, []string{"digest"}, due(r, Request{}))
		p = r.wantState("digest", db.PushPushed)
		assert.Equal(t, r.clock.Now().Add(2*time.Minute), *p.NextAttemptAt)
		assert.Equal(t, []string{"digest"}, due(r, Request{RetryNow: true}))
		assert.Equal(t, r.clock.Now().Add(2*time.Minute), *r.row("digest").NextAttemptAt)

		ready = true
		r.clock.Advance(2 * time.Minute)
		due(r, Request{})
		p = r.wantState("digest", db.PushPushed)
		assert.True(t, p.Synced)
		assert.Zero(t, p.Attempts)
		assert.Nil(t, p.NextAttemptAt)
		assert.Equal(t, 4, steps)
		assert.Empty(t, due(r, Request{RetryNow: true}))
	})
}

func TestPush_StepSeesWhatWasPushed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.runner.Step = func(_ context.Context, o workbenchgit.Options, s workbenchgit.RecipeStep) (bool, error) {
		assert.Equal(t, r.work, o.Folder)
		assert.Equal(t, r.blob(v1), r.row("digest").PushedBlob)
		assert.Equal(t, workbenchgit.RecipeStep{Rel: ".watchtower/automations/digest.md",
			Main: workbenchgit.MainRef{Branch: "main", Commit: gitIn(t, r.origin, "rev-parse", "main")}}, s)
		return false, assert.AnError
	}
	r.save("digest", v1)
	r.run(Request{})
	p := r.wantState("digest", db.PushPushed)
	assert.False(t, p.Synced)
	assert.Contains(t, p.Detail, assert.AnError.Error())
	r.clock.Advance(30 * time.Second)
	r.run(Request{})
	assert.Equal(t, 2, r.row("digest").Attempts, "the same main from the local ref")
}

func TestPush_IdleRowIsSynced(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(r *rig){
		"left the bench": func(r *rig) { r.save("digest", v1); r.leaveBench() },
		"local only":     func(r *rig) { r.save("digest", v1); r.onlyOnThisMac() },
		"no origin":      func(r *rig) { r.save("digest", v1); gitIn(r.t, r.work, "remote", "remove", "origin") },
		"on its branch":  func(r *rig) { r.commit("digest", v1); r.confirm("digest", v1) },
		"file present": func(r *rig) {
			r.save("digest", v1)
			r.queueDelete("digest", true)
			r.clock.Advance(time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.runner.Step = func(context.Context, workbenchgit.Options, workbenchgit.RecipeStep) (bool, error) {
				t.Error("a row set aside has nothing to step")
				return false, nil
			}
			prepare(r)
			r.run(Request{})
			assert.True(t, r.wantState("digest", db.PushIdle).Synced)
			r.clock.Advance(24 * time.Hour)
			assert.Empty(t, r.run(Request{RetryNow: true}).Results)
		})
	}
}

// Restore leaves its row idle with the folder step still to do.
func TestPush_RestoredRowTakesTheFolderStep(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.colleague("digest", v1)
	r.save("digest", v1)
	_, err := r.d.Exec(`UPDATE automation_pushes SET state = 'idle', saved_here = 0`)
	require.NoError(t, err)
	steps, ready := 0, false
	r.runner.Step = func(context.Context, workbenchgit.Options, workbenchgit.RecipeStep) (bool, error) {
		steps++
		return ready, nil
	}
	gitIn(t, r.work, "fetch", "-q", "origin")
	main := gitIn(t, r.origin, "rev-parse", "main")
	for i, wait := range []time.Duration{30 * time.Second, 2 * time.Minute} {
		r.run(Request{})
		p := r.wantState("digest", db.PushIdle)
		require.Equal(t, i+1, steps)
		assert.False(t, p.Synced)
		require.NotNil(t, p.NextAttemptAt)
		assert.Equal(t, r.clock.Now().Add(wait), *p.NextAttemptAt)
		r.clock.Advance(wait)
	}
	ready = true
	r.run(Request{})
	assert.True(t, r.wantState("digest", db.PushIdle).Synced)
	assert.Equal(t, 3, steps)
	assert.Empty(t, r.run(Request{RetryNow: true}).Results)
	assert.Equal(t, main, gitIn(t, r.origin, "rev-parse", "main"), "nothing was pushed")
}

// main's name.

func (r *rig) localMain() string {
	r.t.Helper()
	main, _, err := workbenchgit.LocalMain(context.Background(), workbenchgit.Options{Folder: r.work}, RememberedMain(r.root, r.work))
	require.NoError(r.t, err)
	return main.Branch
}

func TestPush_RetryNowLearnsMain(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "trunk")
	r.save("digest", v1)
	_, err := r.d.Exec(`DELETE FROM automation_pushes`)
	require.NoError(t, err)
	require.Empty(t, r.localMain())

	r.offline()
	r.run(Request{RetryNow: true})
	assert.Empty(t, r.localMain(), "offline changes nothing")
	r.online()
	r.run(Request{})
	assert.Empty(t, r.localMain(), "only a launch asks")

	r.run(Request{RetryNow: true})
	assert.Equal(t, "trunk", r.localMain())
	r.runner = r.newRunner() // a restart
	r.run(Request{RetryNow: true})
	assert.Equal(t, "trunk", r.localMain())

	// Renamed, and the owner's own fetch dropped the old name.
	gitIn(t, r.origin, "branch", "-m", "trunk", "release")
	gitIn(t, r.work, "fetch", "-q", "--prune", "origin")
	r.run(Request{RetryNow: true})
	assert.Equal(t, "release", r.localMain())

	// Renamed again; the old name is still here, and the next push asks.
	gitIn(t, r.origin, "branch", "-m", "release", "next")
	r.save("digest", v2)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, "next", r.localMain())
}

func TestMainBranches_BrokenFileIsEmpty(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "trunk")
	file := filepath.Join(r.root, "automation-push", "main-branches.json")
	assert.Empty(t, readMainBranches(file), "missing")
	writeFile(t, file, `{"half`, 0o600)
	assert.Empty(t, readMainBranches(file))
	assert.Empty(t, RememberedMain(r.root, r.work))

	r.save("digest", v1)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, "trunk", RememberedMain(r.root, r.work))
}

func TestMainBranches_WriteFailureDoesNotStopThePush(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	writeFile(t, filepath.Join(r.root, "automation-push", "main-branches.json", "in-the-way"), "", 0o600)
	r.save("digest", v1)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
}

// Races and crashes.

func TestPush_ManyRecipesInOneRun(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.onBothSides("gone", v1)
	r.save("gone", v1)
	r.queueDelete("gone", false)
	for _, slug := range []string{"one", "two", "three"} {
		r.clock.Advance(time.Second)
		r.save(slug, v1)
	}
	rep := r.run(Request{})
	require.Len(t, rep.Results, 4)
	for _, res := range rep.Results {
		assert.Equal(t, db.PushPushed, res.State, res.Path)
	}
	assert.Equal(t, "automations: add three\nautomations: add two\nautomations: add one\nautomations: delete gone",
		gitIn(t, r.origin, "log", "-4", "--format=%s", "main"), "one commit each, in the order they were queued")
}

func TestPush_SaveDuringPushStaysPending(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.at("pushed", func() { r.save("digest", v2) })
	rep := r.run(Request{})
	p := r.wantState("digest", db.PushPending)
	assert.Equal(t, v2, p.RecipeText)
	assert.Equal(t, r.blob(v1), p.PushedBlob)
	assert.Equal(t, []RowResult{{Path: p.Path, WorkbenchID: r.wb, Op: "write", State: "pending", Generation: 2}}, rep.Results)

	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v2, r.onMain("digest"))
}

func TestPush_ResumesAfterCrash(t *testing.T) {
	t.Parallel()
	t.Run("built", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.save("digest", v1)
		status := gitIn(t, r.work, "status", "--porcelain")
		r.crashAt("built")
		assert.Empty(t, r.onMain("digest"))
		assert.Equal(t, status, gitIn(t, r.work, "status", "--porcelain"))
		r.wantState("digest", db.PushPending)
		r.run(Request{})
		r.wantState("digest", db.PushPushed)
		assert.Equal(t, v1, r.onMain("digest"))
	})
	t.Run("pushed", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.save("digest", v1)
		r.crashAt("pushed")
		require.Equal(t, v1, r.onMain("digest"))
		r.wantState("digest", db.PushPending)
		commits := r.commits()
		r.run(Request{})
		p := r.wantState("digest", db.PushPushed)
		assert.Equal(t, r.blob(v1), p.PushedBlob)
		assert.Equal(t, commits, r.commits())
	})
	t.Run("written", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.save("digest", v1)
		r.crashAt("written")
		require.False(t, r.wantState("digest", db.PushPushed).Synced)
		r.run(Request{})
		assert.True(t, r.wantState("digest", db.PushPushed).Synced)
	})
}

func TestPush_ChecksTheGenerationRightBeforePushing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.at("built", func() { r.save("digest", v2) })
	r.run(Request{})
	assert.Empty(t, r.onMain("digest"), "the old text stays here")
	assert.Equal(t, int64(2), r.wantState("digest", db.PushPending).Generation)
	r.run(Request{})
	assert.Equal(t, v2, r.onMain("digest"))
}

func TestPush_WorkbenchMergeDuringPushKeepsTheBlob(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	merged := r.bench("merged", filepath.Join(r.root, "merged"))
	r.save("digest", v1)
	r.at("pushed", func() {
		for _, q := range []string{`UPDATE automation_pushes SET workbench_id = ?`, `UPDATE workbench_folders SET workbench_id = ?, position = 7 WHERE folder_path LIKE '%/work'`} {
			_, err := r.d.Exec(q, merged)
			require.NoError(t, err)
		}
	})
	r.run(Request{})
	p := r.wantState("digest", db.PushPending)
	assert.Equal(t, merged, p.WorkbenchID)
	assert.Equal(t, r.blob(v1), p.PushedBlob)
	assert.NotEmpty(t, p.PushedCommit)

	commits := r.commits()
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, commits, r.commits())
}

func TestPush_RowGoneDuringPush(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.at("pushed", func() {
		_, err := r.d.Exec(`DELETE FROM automation_pushes`)
		require.NoError(t, err)
	})
	assert.Empty(t, r.run(Request{}).Results)
	assert.Equal(t, v1, r.onMain("digest"))
}

func TestPush_TwoClonesPushTheSameRepository(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	clone := r.folder("clone", "main")
	gitIn(t, clone, "pull", "-q", "origin", "main")
	second := r.bench("second", clone)
	r.save("digest", v1)
	r.clock.Advance(time.Second)
	r.approveIn(second, clone, "other", v1, true)
	r.clock.Advance(time.Second)
	r.approveIn(second, clone, "digest", v2, true)
	r.at("built", func() { r.colleague("third", v3) }) // and somebody else is first
	r.run(Request{})

	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v1, r.onMain("digest"))
	assert.Equal(t, v1, r.onMain("other"))
	assert.Equal(t, v3, r.onMain("third"))
	p, err := r.d.GetAutomationPush(recipeIn(clone, "digest"))
	require.NoError(t, err)
	assert.Equal(t, db.PushConflict, p.State, "never over the other clone's text")
}

func TestPush_SecondProcessIsBusy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	var rep Report
	var err error
	r.at("built", func() { rep, err = r.newRunner().Run(context.Background(), Request{RetryNow: true}) })
	r.run(Request{})
	require.NoError(t, err)
	assert.Equal(t, Report{Busy: true, Results: []RowResult{}}, rep)
	r.wantState("digest", db.PushPushed)
}

func TestPush_StoppedRunLeavesTheRow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	before := r.row("digest")
	ctx, stop := context.WithCancel(context.Background())
	r.at("built", stop)
	_, err := r.runner.Run(ctx, Request{})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, before, r.row("digest"))
	assert.Empty(t, r.onMain("digest"))
}

// Section 1 is checked again directly before git push.
func TestPush_FolderChangesDuringTheRun(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*rig){
		"only on this Mac": (*rig).onlyOnThisMac,
		"off the bench":    (*rig).leaveBench,
	} {
		for _, raced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, raced %v", name, raced), func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.save("digest", v1)
				r.at("built", func() {
					if raced {
						r.colleague("other", v3)
					}
					change(r)
				})
				r.run(Request{})
				r.wantState("digest", db.PushIdle)
				assert.Empty(t, r.onMain("digest"))
			})
		}
	}
}

func TestPush_DeletedFileComesBackDuringTheRun(t *testing.T) {
	t.Parallel()
	for _, raced := range []bool{false, true} {
		t.Run(fmt.Sprintf("raced %v", raced), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.onBothSides("digest", v1)
			r.save("digest", v1)
			r.queueDelete("digest", false)
			r.at("built", func() {
				if raced {
					r.colleague("other", v3)
				}
				writeFile(t, r.path("digest"), v1, 0o644)
			})
			r.run(Request{})
			assert.Equal(t, v1, r.onMain("digest"))
			p := r.wantState("digest", db.PushPending)
			require.NotNil(t, p.NextAttemptAt)
			assert.Equal(t, rigNow.Add(time.Minute), *p.NextAttemptAt)
		})
	}
}

// A race that ends without another push: main holds the text by now, and the
// folder is local.
func TestPush_ChecksTheFolderOnEveryTry(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.runner.after = func(p string) error {
		switch p {
		case "built":
			r.colleague("digest", v1)
		case "pushed":
			r.onlyOnThisMac()
		}
		return nil
	}
	r.run(Request{})
	r.wantState("digest", db.PushIdle)
}

// duringCheckout runs do while main is checked out for its pre-push hook, and
// returns how many limits the runs took: the checkout one, the push another.
func (r *rig) duringCheckout(do func()) *int {
	r.t.Helper()
	dir := r.colleagueClone()
	r.script(filepath.Join(dir, "scripts/hooks/pre-push"), "exit 0")
	gitIn(r.t, dir, "add", "-A")
	gitIn(r.t, dir, "commit", "-q", "-m", "hook")
	gitIn(r.t, dir, "push", "-q", "origin", "HEAD")
	gitIn(r.t, r.work, "config", "core.hooksPath", "scripts/hooks")
	limits := 0
	r.runner.GitOptions = func(folder string) workbenchgit.Options {
		return workbenchgit.Options{Folder: folder, PushContext: func(ctx context.Context) (context.Context, context.CancelFunc) {
			if limits++; limits == 1 {
				do()
			}
			return context.WithCancel(ctx)
		}}
	}
	return &limits
}

// The checkout of main for its hook can take minutes.
func TestPush_ChangeDuringTheCheckoutOfMainIsSeen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	limits := r.duringCheckout(r.onlyOnThisMac)
	r.save("digest", v1)
	r.run(Request{})
	assert.Equal(t, 1, *limits)
	r.wantState("digest", db.PushIdle)
	assert.Empty(t, r.onMain("digest"))
}

// A text that was only confirmed stays on its branch, also when it is
// committed there after the comparison: a commit does not touch the row.
func TestPush_ConfirmedTextCommittedDuringTheRun(t *testing.T) {
	t.Parallel()
	for name, when := range map[string]func(*rig, func()){
		"commit built":           func(r *rig, do func()) { r.at("built", do) },
		"main being checked out": func(r *rig, do func()) { r.duringCheckout(do) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			when(r, func() { r.commit("digest", v1) })
			before := r.commits()
			r.confirm("digest", v1)
			r.run(Request{})
			r.wantState("digest", db.PushIdle)
			assert.Equal(t, before, r.commits(), "main is unchanged")
		})
	}
}

// gitCalls lets see look at every git call of the run after "built"; its
// error is returned in place of the call.
func (r *rig) gitCalls(see func(args []string) error) { r.gitCallsFrom("built", see) }

// gitCallsFrom is gitCalls after point, up to the next one.
func (r *rig) gitCallsFrom(point string, see func(args []string) error) {
	armed := false
	r.runner.after = func(p string) error {
		armed = p == point
		return nil
	}
	r.runner.GitOptions = func(string) workbenchgit.Options {
		return workbenchgit.Options{Run: func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
			if armed {
				if err := see(args); err != nil {
					return nil, -1, err
				}
			}
			return workbenchgit.DefaultRunner()(ctx, dir, stdin, name, args...)
		}}
	}
}

// What the owner does while the last check reads git is seen.
func TestPush_FolderChangesDuringTheLastCheck(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*rig){
		"only on this Mac": (*rig).onlyOnThisMac,
		"off the bench":    (*rig).leaveBench,
	} {
		for _, call := range []string{"hash-object", "--diff-filter=D"} { // the comparison, the folder's state
			t.Run(name+", "+call, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				r.save("digest", v1)
				changed := false
				r.gitCalls(func(args []string) error {
					if !changed && slices.Contains(args, call) {
						changed = true
						change(r)
					}
					return nil
				})
				r.run(Request{})
				assert.True(t, changed)
				r.wantState("digest", db.PushIdle)
				assert.Empty(t, r.onMain("digest"))
			})
		}
	}
}

// duringLastComparison runs do once, when the last comparison has read HEAD
// and turns to the index.
func (r *rig) duringLastComparison(do func()) {
	done := false
	r.gitCalls(func(args []string) error {
		if !done && slices.Contains(args, "ls-files") && slices.Contains(args, "-s") {
			done = true
			do()
		}
		return nil
	})
	r.t.Cleanup(func() { assert.True(r.t, done, "the last comparison was not seen") })
}

func TestPush_ConfirmedTextCommittedDuringTheLastComparison(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.confirm("digest", v1)
	before := r.commits()
	r.duringLastComparison(func() { r.commit("digest", v1) })
	r.run(Request{})
	r.wantState("digest", db.PushIdle)
	assert.Equal(t, before, r.commits(), "main is unchanged")
}

func TestPush_RecipesIgnoredDuringTheLastComparison(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	before := r.commits()
	r.duringLastComparison(func() { writeFile(t, filepath.Join(r.work, ".gitignore"), ".watchtower/\n", 0o644) })
	r.run(Request{})
	r.wantState("digest", db.PushIdle)
	assert.Equal(t, before, r.commits(), "main is unchanged")
}

// Every try finds another HEAD than the one it compared with: nobody else
// pushed to main.
func TestPush_FolderThatKeepsChangingWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	before := r.commits()
	r.gitCalls(func(args []string) error {
		if slices.Contains(args, "ls-files") && slices.Contains(args, "-s") {
			gitIn(t, r.work, "commit", "-q", "--allow-empty", "-m", "work")
		}
		return nil
	})
	r.run(Request{})
	p := r.wantState("digest", db.PushPending)
	assert.Equal(t, 1, p.Attempts)
	assert.Equal(t, "Main or the folder kept changing during the push.", p.Detail)
	assert.Equal(t, before, r.commits(), "main is unchanged")
}

func TestPush_GitThatDidNotStartIsNoSetupFailure(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.gitCalls(func(args []string) error {
		if slices.Contains(args, "push") {
			return &os.PathError{Op: "fork/exec", Path: "git", Err: syscall.EMFILE}
		}
		return nil
	})
	for i := range 3 {
		r.run(Request{RetryNow: true})
		assert.Equal(t, i+1, r.wantState("digest", db.PushPending).Attempts)
	}
}

func TestPush_MainResetDuringTheRunStaysReset(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.colleague("leaked", v3)
	r.save("digest", v1)
	r.at("built", func() { gitIn(t, r.origin, "update-ref", "refs/heads/main", "main~1") })
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, v1, r.onMain("digest"))
	assert.Empty(t, r.onMain("leaked"), "the removed commit is not brought back")
}

func TestPush_NetworkFailureOfThePushWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	for i := range 3 {
		r.online()
		r.at("built", r.offline)
		r.run(Request{RetryNow: true})
		assert.Equal(t, i+1, r.wantState("digest", db.PushWaitingNetwork).Attempts)
	}
	r.online()
	r.run(Request{RetryNow: true})
	r.wantState("digest", db.PushPushed)
}

// What the other side says about its own disk is no trouble of this Mac.
func TestPush_ServersWordsAreNoLocalTrouble(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	for range 3 {
		r.online()
		r.at("built", func() { r.setURL(filepath.Join(r.root, "disk quota exceeded.git")) })
		r.run(Request{RetryNow: true})
		assert.Contains(t, r.row("digest").Detail, "disk quota exceeded")
	}
	r.wantState("digest", db.PushRefusedSetup)
}

// The run fetched main for an earlier row; a colleague pushed since.
func TestPush_ConflictIsReadFromAFreshMain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.colleague("zeta", v1)
	r.save("alpha", v1)
	r.clock.Advance(time.Second)
	r.save("zeta", v2)
	r.hookRefuses() // alpha's push leaves the fetched main in place
	r.at("built", func() { r.colleague("zeta", v2) })
	r.run(Request{})
	r.wantState("alpha", db.PushRefusedHook)
	r.wantState("zeta", db.PushPushed)
}

func TestPush_FolderIsNoLongerAtItsPath(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]func(t *testing.T, root string){
		"missing": func(t *testing.T, root string) {
			require.NoError(t, os.Rename(filepath.Join(root, "nest/work"), filepath.Join(root, "moved")))
		},
		"a file": func(t *testing.T, root string) {
			require.NoError(t, os.Rename(filepath.Join(root, "nest/work"), filepath.Join(root, "moved")))
			writeFile(t, filepath.Join(root, "nest/work"), "", 0o644)
		},
		"a link": func(t *testing.T, root string) {
			require.NoError(t, os.Rename(filepath.Join(root, "nest/work"), filepath.Join(root, "moved")))
			require.NoError(t, os.Symlink(filepath.Join(root, "far/work"), filepath.Join(root, "nest/work")))
		},
		"a link above it": func(t *testing.T, root string) {
			require.NoError(t, os.Rename(filepath.Join(root, "nest"), filepath.Join(root, "moved")))
			require.NoError(t, os.Symlink(filepath.Join(root, "far"), filepath.Join(root, "nest")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			nested := r.folder("nest/work", "main")
			gitIn(t, nested, "pull", "-q", "origin", "main")
			r.approveIn(r.bench("second", nested), nested, "digest", v1, true)
			other := filepath.Join(r.root, "other.git")
			gitIn(t, r.root, "clone", "-q", "--bare", r.origin, other)
			gitIn(t, r.root, "clone", "-q", other, "far/work")
			before := gitIn(t, other, "rev-parse", "main")

			move(t, r.root)
			r.run(Request{})
			p, err := r.d.GetAutomationPush(recipeIn(nested, "digest"))
			require.NoError(t, err)
			assert.Equal(t, db.PushIdle, p.State, p.Detail)
			assert.Equal(t, before, gitIn(t, other, "rev-parse", "main"), "another repository was pushed to")
			assert.Empty(t, r.onMain("digest"))
		})
	}
}
