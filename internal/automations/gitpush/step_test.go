package gitpush

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

// The folder follows its pushed recipe, over real repositories.

const digestRel = ".watchtower/automations/digest.md"

// newStepRig is newRig whose runners bring the folder into step, on a branch
// of its own unless branch is main.
func newStepRig(t *testing.T, branch string) *rig {
	t.Helper()
	r := newRig(t)
	r.stepper = workbenchgit.StepFolder
	r.runner = r.newRunner()
	if branch != "main" {
		gitIn(t, r.work, "switch", "-q", "-c", branch)
	}
	return r
}

func (r *rig) head() string { r.t.Helper(); return gitIn(r.t, r.work, "rev-parse", "HEAD") }

// staged is the recipe's text in the folder's index, "" for no entry.
func (r *rig) staged() string {
	r.t.Helper()
	if gitIn(r.t, r.work, "ls-files", "--", digestRel) == "" {
		return ""
	}
	return gitIn(r.t, r.work, "show", ":"+digestRel) + "\n"
}

func (r *rig) wantSynced(synced bool) db.AutomationPush {
	r.t.Helper()
	p := r.wantState("digest", db.PushPushed)
	require.Equal(r.t, synced, p.Synced, "detail: %s", p.Detail)
	return p
}

// startRebase leaves a rebase of the folder's branch waiting for the owner.
func (r *rig) startRebase() {
	r.t.Helper()
	gitIn(r.t, r.work, "commit", "-q", "--allow-empty", "-m", "work")
	bin, _ := gitbin.Locate()
	c := exec.Command(bin, "rebase", "-q", "--exec", "false", "--keep-empty", "HEAD^")
	c.Dir = r.work
	out, err := c.CombinedOutput()
	require.Error(r.t, err, "%s", out)
	require.DirExists(r.t, filepath.Join(r.work, ".git/rebase-merge"))
}

func TestPush_FolderFollows(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	r.save("digest", v1)
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), r.head())
	r.queueDelete("digest", false)
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), r.head())
	assert.Empty(t, gitIn(t, r.work, "status", "--porcelain", "-uall"))
}

func TestPush_SecondSaveOnABranchReplacesTheStagedText(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.save("digest", v1)
	r.run(Request{})
	assert.Equal(t, v1, r.staged())
	r.save("digest", v2)
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, v2, r.staged())
}

func TestPush_ForeignStagedContentIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.save("digest", v1)
	r.at("written", func() {
		writeFile(t, r.path("digest"), v3, 0o644)
		gitIn(t, r.work, "add", digestRel)
	})
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, v3, r.staged())
}

func TestPush_CrashBeforeStepResumes(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.save("digest", v1)
	r.crashAt("written")
	r.wantSynced(false)
	assert.Empty(t, r.staged())
	before := r.commits()
	r.offline() // the next run does not push
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, v1, r.staged())
	assert.Equal(t, before, r.commits())
}

// crashStep makes the next run's step end the run when the git call named
// sub is due.
func (r *rig) crashStep(sub string) {
	r.t.Helper()
	ctx, crash := context.WithCancel(context.Background())
	defer crash()
	r.gitCallsFrom("written", func(args []string) error {
		if args[0] == sub {
			crash()
			return ctx.Err()
		}
		return nil
	})
	_, err := r.runner.Run(ctx, Request{})
	require.ErrorIs(r.t, err, context.Canceled)
	r.runner = r.newRunner()
}

func TestPush_CrashBetweenStagingAndFastForward(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	before := r.head()
	r.save("digest", v1)
	r.crashStep("merge")
	r.wantSynced(false)
	assert.Equal(t, v1, r.staged())
	assert.Equal(t, before, r.head())
	pushed := r.commits()
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), r.head())
	assert.Empty(t, gitIn(t, r.work, "status", "--porcelain", "-uall"))
	assert.Equal(t, pushed, r.commits())
}

// The step was done, but the row does not say so yet.
func TestPush_CrashBeforeSyncedIsWritten(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r := newStepRig(t, branch)
			ctx, crash := context.WithCancel(context.Background())
			defer crash()
			r.runner.Step = func(ctx context.Context, o workbenchgit.Options, s workbenchgit.RecipeStep) (bool, error) {
				done, err := workbenchgit.StepFolder(ctx, o, s)
				assert.True(t, done, "%v", err)
				crash()
				return false, ctx.Err()
			}
			r.save("digest", v1)
			_, err := r.runner.Run(ctx, Request{})
			require.ErrorIs(t, err, context.Canceled)
			r.wantSynced(false)
			head, status := r.head(), gitIn(t, r.work, "status", "--porcelain", "-uall")
			r.runner = r.newRunner()
			r.run(Request{})
			r.wantSynced(true)
			assert.Equal(t, v1, r.staged())
			assert.Equal(t, head, r.head())
			assert.Equal(t, status, gitIn(t, r.work, "status", "--porcelain", "-uall"))
		})
	}
}

func TestPush_BusyFolderStaysPushedAndUnsynced(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	writeFile(t, filepath.Join(r.work, ".git/index.lock"), "", 0o600)
	r.save("digest", v1)
	r.run(Request{})
	p := r.wantSynced(false)
	assert.Empty(t, p.Detail, "nothing is wrong")
	assert.Equal(t, v1, r.onMain("digest"))
}

func TestPush_LongRebaseBacksOff(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.startRebase()
	r.save("digest", v1)
	r.run(Request{})
	pushed := r.commits()
	r.offline() // the step does not need origin
	for i, wait := range []time.Duration{30 * time.Second, 2 * time.Minute, 2 * time.Minute} {
		p := r.wantSynced(false)
		require.Equal(t, i+1, p.Attempts)
		require.NotNil(t, p.NextAttemptAt)
		assert.Equal(t, r.clock.Now().Add(wait), *p.NextAttemptAt)
		assert.Empty(t, r.staged())
		r.clock.Advance(wait - time.Second)
		assert.Empty(t, r.run(Request{}).Results, "not before its time")
		r.clock.Advance(time.Second)
		if i < 2 {
			r.run(Request{})
		}
	}
	gitIn(t, r.work, "rebase", "--continue")
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, v1, r.staged())
	assert.Equal(t, pushed, r.commits())
}

func TestPush_StepErrorBacksOff(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.runner.Step = func(context.Context, workbenchgit.Options, workbenchgit.RecipeStep) (bool, error) {
		return false, assert.AnError
	}
	r.save("digest", v1)
	for i, wait := range []time.Duration{30 * time.Second, 2 * time.Minute, 2 * time.Minute} {
		r.run(Request{})
		p := r.wantSynced(false)
		assert.Equal(t, i+1, p.Attempts)
		assert.Contains(t, p.Detail, assert.AnError.Error())
		require.NotNil(t, p.NextAttemptAt)
		assert.Equal(t, r.clock.Now().Add(wait), *p.NextAttemptAt)
		r.clock.Advance(wait)
	}
	r.runner = r.newRunner()
	r.run(Request{})
	assert.Empty(t, r.wantSynced(true).Detail)
	assert.Equal(t, v1, r.staged())
}

func TestPush_AlreadyOnMainStillSteps(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.colleague("digest", v1)
	before := r.commits()
	r.save("digest", v1)
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, before, r.commits())
	assert.Equal(t, v1, r.staged())
}

// The folder leaves In Git, or the bench, once main has the recipe.
func TestPush_FolderLeftDuringThePushIsNotStepped(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(*rig){
		"only on this Mac": (*rig).onlyOnThisMac,
		"off the bench":    (*rig).leaveBench,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStepRig(t, "main")
			before := r.head()
			r.save("digest", v1)
			r.at("pushed", func() { leave(r) })
			r.run(Request{})
			r.wantSynced(true)
			assert.Equal(t, v1, r.onMain("digest"))
			assert.Empty(t, r.staged())
			assert.Equal(t, before, r.head())
		})
	}
}

// A colleague changed the same recipe before the late step: the folder goes
// to the app's own push, not to a text the owner did not pull.
func TestPush_LateStepGoesToThePushedCommit(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	r.save("digest", v1)
	r.crashAt("written")
	r.colleague("digest", v2)
	gitIn(t, r.work, "fetch", "-q", "origin")
	r.run(Request{})
	assert.Equal(t, r.wantSynced(true).PushedCommit, r.head())
	assert.Equal(t, v1, r.staged())
}

func TestPush_SaveDuringTheStepStaysPending(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.runner.Step = func(ctx context.Context, o workbenchgit.Options, s workbenchgit.RecipeStep) (bool, error) {
		r.save("digest", v2)
		return workbenchgit.StepFolder(ctx, o, s)
	}
	r.save("digest", v1)
	r.run(Request{})
	p := r.wantState("digest", db.PushPending)
	assert.Equal(t, v2, p.RecipeText)
	assert.Equal(t, r.blob(v1), p.PushedBlob)
	assert.Zero(t, p.Attempts)
	r.runner = r.newRunner()
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, v2, r.onMain("digest"))
	assert.Equal(t, v2, r.staged())
}

// Restore leaves the row idle: the folder goes back to what main holds, which
// is the last pushed text when main refused the one that was deleted.
func TestPush_RestoredRowGetsMainsText(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	r.own(mine)
	r.run(Request{})
	pushed := r.wantSynced(true)
	r.hookRefuses()
	r.own(newest)
	r.run(Request{})
	r.wantState("digest", db.PushRefusedHook)
	r.queueDelete("digest", false)
	r.run(Request{})
	r.wantState("digest", db.PushRefusedHook)
	r.colleague("notes", v1) // main moved, the recipe did not

	r.runner.after = func(point string) error { // the first step comes in a later run
		if point == "written" {
			return assert.AnError
		}
		return nil
	}
	require.ErrorIs(t, r.restore(), assert.AnError)
	assert.False(t, r.wantState("digest", db.PushIdle).Synced)
	assert.Equal(t, pushed.PushedCommit, r.head())
	r.runner = r.newRunner()
	r.run(Request{})

	p := r.wantState("digest", db.PushIdle)
	assert.True(t, p.Synced)
	assert.Equal(t, newest, p.RecipeText)
	assert.Equal(t, newest, r.onDisk())
	assert.Equal(t, mine, r.staged(), "main's text, not the row's")
	assert.Equal(t, r.blob(mine), p.PushedBlob)
	assert.Equal(t, pushed.PushedCommit, p.PushedCommit)
	assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), r.head())
}

// main no longer has the pushed commit, or this Mac does not know: the late
// step must not bring it back.
func TestPush_LateStepOfAWithdrawnCommitTouchesNothing(t *testing.T) {
	t.Parallel()
	for name, withdraw := range map[string]func(r *rig, before string){
		"origin's main was reset": func(r *rig, before string) {
			gitIn(r.t, r.origin, "update-ref", "refs/heads/main", before)
			gitIn(r.t, r.work, "fetch", "-q", "origin")
		},
		"origin/main is gone": func(r *rig, _ string) {
			gitIn(r.t, r.work, "update-ref", "-d", "refs/remotes/origin/main")
		},
	} {
		for _, branch := range []string{"main", "work"} {
			t.Run(name+", "+branch, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, branch)
				before := gitIn(t, r.origin, "rev-parse", "main")
				r.save("digest", v1)
				r.crashAt("written")
				withdraw(r, before)
				head, status := r.head(), gitIn(t, r.work, "status", "--porcelain", "-uall")
				r.run(Request{})
				assert.Empty(t, r.wantSynced(true).Detail)
				assert.Empty(t, r.staged())
				assert.Equal(t, head, r.head())
				assert.Equal(t, status, gitIn(t, r.work, "status", "--porcelain", "-uall"))
			})
		}
	}
}

// A clone of one branch does not learn from its push where main is now, so
// main may well have the commit. It cannot be told from one that was taken
// back, and a late step touches nothing.
func TestPush_LateStepWithoutARefspecForMainTouchesNothing(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	gitIn(t, r.work, "config", "remote.origin.fetch", "+refs/heads/other:refs/remotes/origin/other")
	before := r.head()
	r.save("digest", v1)
	r.crashAt("written")
	require.NotEqual(t, r.wantSynced(false).PushedCommit, gitIn(t, r.work, "rev-parse", "origin/main"))
	r.run(Request{})
	r.wantSynced(true)
	assert.Empty(t, r.staged())
	assert.Equal(t, before, r.head())

	r.save("digest", v2) // the step directly after a push does not ask
	r.run(Request{})
	assert.Equal(t, v2, r.staged())
}

// That main could not be read says nothing about the commit.
func TestPush_LateStepReadErrorIsTriedAgain(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.save("digest", v1)
	r.crashAt("written")
	r.runner.GitOptions = func(string) workbenchgit.Options {
		return workbenchgit.Options{Run: func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
			if slices.Contains(args, "merge-base") {
				return nil, -1, assert.AnError
			}
			return workbenchgit.DefaultRunner()(ctx, dir, stdin, name, args...)
		}}
	}
	r.run(Request{})
	assert.Contains(t, r.wantSynced(false).Detail, assert.AnError.Error())
	assert.Empty(t, r.staged())
}
