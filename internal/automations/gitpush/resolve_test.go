package gitpush

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// The owner's three choices, over real repositories and the real index.

var (
	mine   = realRecipe("Digest", "mine")
	theirs = realRecipe("Digest", "theirs")
	newest = realRecipe("Digest", "newest")
)

// own scans the folder and confirms the recipe as it is on disk, as the app
// does.
func (r *rig) own(text string) *db.Automation {
	r.t.Helper()
	dir := filepath.Dir(r.path("digest"))
	a, err := automations.NewIndexer(r.d, r.root, r.clock).WriteRecipe(context.Background(),
		automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: r.wb}, dir, r.path("digest"), []byte(text))
	require.NoError(r.t, err)
	require.NoError(r.t, r.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash, SavedHere: true}, headBase(r.work), r.clock.Now()))
	return a
}

// wantOff: the recipe is listed, turned off and not confirmed.
func (r *rig) wantOff() {
	r.t.Helper()
	a := r.indexed()
	require.NotNil(r.t, a)
	assert.False(r.t, a.Confirmed())
	assert.False(r.t, a.Enabled)
}

// indexed is the recipe's index row, nil when it has none.
func (r *rig) indexed() *db.Automation {
	r.t.Helper()
	all, err := r.d.ListAutomations(db.AutomationFilter{Scope: "workbench"})
	require.NoError(r.t, err)
	for _, a := range all {
		if a.Path == r.path("digest") {
			return &a
		}
	}
	return nil
}

func (r *rig) onDisk() string {
	r.t.Helper()
	data, err := os.ReadFile(r.path("digest"))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(r.t, err)
	return string(data)
}

func (r *rig) wantStaged(text string) { r.t.Helper(); assert.Equal(r.t, text, r.staged()) }

// newConflict is a recipe both sides wrote; the row holds mine.
func newConflict(t *testing.T, branch string) *rig {
	t.Helper()
	r := newStepRig(t, branch)
	r.own(mine)
	r.colleague("digest", theirs)
	r.run(Request{})
	r.wantState("digest", db.PushConflict)
	return r
}

// newDeleted is a pushed recipe that was deleted here; the row is in state.
func newDeleted(t *testing.T, branch, state string) *rig {
	t.Helper()
	r := newStepRig(t, branch)
	r.own(mine)
	r.run(Request{})
	r.wantSynced(true)
	if state == db.PushIdle {
		r.onlyOnThisMac()
		r.queueDelete("digest", false)
		r.run(Request{})
		r.inGitAgain()
	} else {
		r.queueDelete("digest", false)
		r.hookRefuses()
		r.run(Request{})
		require.NoError(t, os.Remove(filepath.Join(r.work, ".git/hooks/pre-push")))
	}
	r.wantState("digest", state)
	return r
}

func (r *rig) compared() Comparison {
	r.t.Helper()
	c, err := Compare(context.Background(), r.runner, r.path("digest"))
	require.NoError(r.t, err)
	return c
}

// keepMine chooses against blob, with the row as it is now.
func (r *rig) keepMine(blob string) error {
	return r.runner.KeepMine(context.Background(), r.path("digest"), Shown{MainBlob: blob, Generation: r.row("digest").Generation})
}

// takeMain chooses main's text as Compare shows it now.
func (r *rig) takeMain() error {
	r.t.Helper()
	c := r.compared()
	return r.runner.TakeMain(context.Background(), r.path("digest"), Shown{MainBlob: c.MainBlob, Generation: c.Generation})
}
func (r *rig) restore() error { return r.runner.Restore(context.Background(), r.path("digest")) }

// pull is the owner's own pull.
func (r *rig) pull() { r.t.Helper(); gitIn(r.t, r.work, "pull", "-q", "--no-rebase", "origin", "main") }

// wantNothingToPush: neither a push nor choosing In Git again sends the text.
func (r *rig) wantNothingToPush() {
	r.t.Helper()
	before, text := r.commits(), r.onMain("digest")
	a := r.indexed()
	require.NotNil(r.t, a)
	r.runner = r.newRunner()
	r.run(Request{RetryNow: true})
	queued, err := r.d.EnqueueAutomationPushes([]int64{a.ID}, headBase(r.work), r.clock.Now())
	require.NoError(r.t, err)
	assert.Empty(r.t, queued)
	assert.Equal(r.t, before, r.commits())
	assert.Equal(r.t, text, r.onMain("digest"))
}

func TestGitStatus_CompareShowsBothTexts(t *testing.T) {
	t.Parallel()
	r := newConflict(t, "work")
	r.edit("digest", newest) // an edit after the approval is not what would be pushed
	r.offline()
	c := r.compared()
	assert.Equal(t, Comparison{MainText: &theirs, MineText: &mine, MainBlob: r.blob(theirs), Generation: r.row("digest").Generation}, c)
	r.online()
	r.colleague("digest", "")
	r.fetch()
	assert.Equal(t, Comparison{MineText: &mine, Generation: r.row("digest").Generation}, r.compared(), "main has no such file")

	_, err := Compare(context.Background(), r.runner, r.path("other"))
	require.ErrorIs(t, err, db.ErrAutomationPushNotFound)
}

func TestResolve_KeepMineSendsTheApprovedText(t *testing.T) {
	t.Parallel()
	r := newConflict(t, "work")
	r.offline()
	require.NoError(t, r.keepMine(r.compared().MainBlob))
	p := r.wantState("digest", db.PushPending)
	assert.Equal(t, r.blob(theirs), p.PushedBlob)
	assert.Equal(t, gitIn(t, r.work, "rev-parse", "origin/main"), p.PushedCommit)
	assert.Equal(t, mine, p.RecipeText)
	r.online()
	r.run(Request{})
	r.wantSynced(true)
	assert.Equal(t, mine, r.onMain("digest"))
	require.Error(t, r.keepMine(r.blob(mine)), "there is no conflict any more")
}

// A text that is committed on the branch too would else be set aside.
func TestResolve_KeepMineSendsACommittedText(t *testing.T) {
	t.Parallel()
	r := newConflict(t, "work")
	r.commit("digest", mine)
	_, err := r.d.Exec(`UPDATE automation_pushes SET saved_here = 0`)
	require.NoError(t, err)
	require.NoError(t, r.keepMine(r.compared().MainBlob))
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, mine, r.onMain("digest"))
}

func TestResolve_KeepMineAfterMainMovedConflictsAgain(t *testing.T) {
	t.Parallel()
	t.Run("not fetched yet", func(t *testing.T) {
		t.Parallel()
		r := newConflict(t, "main")
		seen := r.compared().MainBlob
		r.colleague("digest", newest)
		require.NoError(t, r.keepMine(seen))
		r.run(Request{})
		r.wantState("digest", db.PushConflict)
		assert.Equal(t, newest, r.onMain("digest"))
		assert.Equal(t, r.blob(newest), r.compared().MainBlob)
	})
	t.Run("fetched since the panel opened", func(t *testing.T) {
		t.Parallel()
		r := newConflict(t, "main")
		seen := r.compared().MainBlob
		r.colleague("digest", newest)
		r.fetch()
		before := r.row("digest")
		require.ErrorContains(t, r.keepMine(seen), "main changed again")
		assert.Equal(t, before, r.row("digest"))
		require.NoError(t, r.keepMine(r.blob(newest)), "the owner compared once more")
	})
}

// The queue pushes over the version the owner compared, and over no other
// that git would allow for an ordinary save.
func TestResolve_KeepMineReplacesOnlyWhatWasCompared(t *testing.T) {
	t.Parallel()
	// main got newest, and the folder pulled it, while the choice waited.
	pulled := func(t *testing.T) *rig {
		r := newConflict(t, "main")
		c := r.compared()
		r.offline()
		require.NoError(t, r.keepMine(c.MainBlob))
		assert.True(t, r.row("digest").MainExact)
		r.run(Request{})
		assert.True(t, r.wantState("digest", db.PushWaitingNetwork).MainExact, "a wait keeps it")
		r.online()
		r.colleague("digest", newest)
		require.NoError(t, os.Remove(r.path("digest")))
		r.pull()
		return r
	}
	t.Run("the kept text", func(t *testing.T) {
		t.Parallel()
		r := pulled(t)
		r.run(Request{RetryNow: true})
		r.wantState("digest", db.PushConflict)
		assert.Equal(t, newest, r.onMain("digest"))
	})
	t.Run("a save after it", func(t *testing.T) {
		t.Parallel()
		r := pulled(t)
		r.own(theirs)
		assert.False(t, r.row("digest").MainExact)
		r.run(Request{RetryNow: true})
		r.wantState("digest", db.PushPushed)
		assert.Equal(t, theirs, r.onMain("digest"))
	})
	t.Run("nothing moved", func(t *testing.T) {
		t.Parallel()
		r := newConflict(t, "main")
		require.NoError(t, r.keepMine(r.compared().MainBlob))
		r.run(Request{})
		assert.False(t, r.wantState("digest", db.PushPushed).MainExact)
		assert.Equal(t, mine, r.onMain("digest"))
	})
}

// A choice is about the two texts the panel showed.
func TestResolve_AnOlderPanelRefuses(t *testing.T) {
	t.Parallel()
	for name, choose := range map[string]func(*Runner, context.Context, string, Shown) error{
		"keep mine": (*Runner).KeepMine, "take main's": (*Runner).TakeMain,
	} {
		for change, make := range map[string]func(*rig){
			"main got another text": func(r *rig) { r.colleague("digest", newest); r.fetch() },
			"main lost the file":    func(r *rig) { r.colleague("digest", ""); r.fetch() },
			"a newer save":          func(r *rig) { r.own(newest); r.run(Request{}) },
		} {
			t.Run(name+", "+change, func(t *testing.T) {
				t.Parallel()
				r := newConflict(t, "work")
				c := r.compared()
				make(r)
				before, text := r.wantState("digest", db.PushConflict), r.onDisk()
				err := choose(r.runner, context.Background(), r.path("digest"), Shown{MainBlob: c.MainBlob, Generation: c.Generation})
				require.ErrorContains(t, err, "compare once more")
				assert.Equal(t, before, r.row("digest"))
				assert.Equal(t, text, r.onDisk())
			})
		}
	}
}

const notApproved = "changes that are not approved in the app yet"

// Take Main's replaces only a text the app knows: anything else in the file
// was never shown to the owner.
func TestResolve_TakeMainKeepsAnEditMadeOutsideTheApp(t *testing.T) {
	t.Parallel()
	deletedHere := func(t *testing.T) *rig {
		r := newDeleted(t, "work", db.PushRefusedHook)
		r.colleague("digest", theirs)
		r.run(Request{Path: r.path("digest")})
		r.wantState("digest", db.PushConflict)
		return r
	}
	goneOnMain := func(t *testing.T) *rig {
		r := newConflict(t, "work")
		r.colleague("digest", "")
		r.fetch()
		return r
	}
	for name, arrange := range map[string]func(*testing.T) *rig{
		"an edit":                    func(t *testing.T) *rig { return newConflict(t, "work") },
		"an edit, main has no file":  goneOnMain,
		"made again after a removal": deletedHere,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := arrange(t)
			r.edit("digest", newest)
			before, index := r.row("digest"), r.indexed()
			require.ErrorContains(t, r.takeMain(), notApproved)
			assert.Equal(t, newest, r.onDisk())
			assert.Equal(t, before, r.row("digest"))
			assert.Equal(t, index, r.indexed())

			// After the review the text asks for, main without the file takes
			// the new text; main's other text leads back to the comparison.
			r.own(newest)
			r.run(Request{})
			if r.onMain("digest") == newest {
				require.Equal(t, "an edit, main has no file", name)
				r.wantState("digest", db.PushPushed)
				return
			}
			r.wantState("digest", db.PushConflict)
			c := r.compared()
			require.NotNil(t, c.MineText)
			assert.Equal(t, newest, *c.MineText)
			require.NoError(t, r.takeMain())
			r.wantSynced(true)
		})
	}
	// Nothing there can be reviewed in the app: the owner moves it away.
	for name, put := range map[string]func(t *testing.T, path string){
		"a link": func(t *testing.T, path string) {
			writeFile(t, path+".kept", mine, 0o644)
			require.NoError(t, os.Symlink(path+".kept", path))
		},
		"a folder": func(t *testing.T, path string) { writeFile(t, filepath.Join(path, "kept"), mine, 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newConflict(t, "work")
			before := r.row("digest")
			require.NoError(t, os.Remove(r.path("digest")))
			put(t, r.path("digest"))
			was, err := os.Lstat(r.path("digest"))
			require.NoError(t, err)
			err = r.takeMain()
			require.ErrorContains(t, err, "is "+name+", not a recipe file. Remove or rename it, then compare again")
			require.NotContains(t, err.Error(), notApproved)
			now, err := os.Lstat(r.path("digest"))
			require.NoError(t, err)
			assert.Equal(t, was.Mode(), now.Mode())
			assert.Equal(t, before, r.row("digest"))

			require.NoError(t, os.Rename(r.path("digest"), r.path("digest")+".away"))
			require.NoError(t, r.takeMain())
			assert.Equal(t, theirs, r.onDisk())
		})
	}
	t.Run("the file is gone", func(t *testing.T) {
		t.Parallel()
		r := newConflict(t, "work")
		require.NoError(t, os.Remove(r.path("digest")))
		require.NoError(t, r.takeMain())
		assert.Equal(t, theirs, r.onDisk())
	})
}

// Both folders of the bench have a digest.md; the second one's is stored
// under another slug.
func TestResolve_SameFileNameInTwoFolders(t *testing.T) {
	t.Parallel()
	second := func(t *testing.T) *rig {
		r := newStepRig(t, "main")
		home := r.work
		r.work = r.folder("other", "main")
		r.fetch()
		gitIn(t, r.work, "reset", "-q", "--hard", "origin/main")
		_, err := r.d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 1, 'owner', 'other')`, r.wb, r.work)
		require.NoError(t, err)
		r.approveIn(r.wb, home, "digest", v1, false)
		_, err = r.d.Exec(`DELETE FROM automation_pushes`)
		require.NoError(t, err)
		r.own(mine)
		require.Equal(t, "other/digest", r.indexed().Slug)
		return r
	}
	t.Run("take main's", func(t *testing.T) {
		t.Parallel()
		r := second(t)
		r.colleague("digest", theirs)
		r.run(Request{})
		r.wantState("digest", db.PushConflict)
		require.NoError(t, r.takeMain())
		assert.Equal(t, theirs, r.onDisk())
		r.wantSynced(true)
	})
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		r := second(t)
		r.run(Request{})
		r.wantSynced(true)
		r.queueDelete("digest", false)
		r.hookRefuses()
		r.run(Request{})
		r.wantState("digest", db.PushRefusedHook)
		require.NoError(t, r.restore())
		assert.Equal(t, mine, r.onDisk())
		assert.True(t, r.wantState("digest", db.PushIdle).Synced)
		r.wantOff()
	})
}

func TestResolve_TakeMainNeedsConfirmation(t *testing.T) {
	t.Parallel()
	r := newConflict(t, "work")
	require.True(t, r.indexed().Confirmed())
	require.NoError(t, r.takeMain())
	assert.Equal(t, theirs, r.onDisk())
	p := r.wantSynced(true)
	assert.Equal(t, r.blob(theirs), p.PushedBlob)
	assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), p.PushedCommit)
	r.wantStaged(theirs)
	assert.False(t, r.indexed().Confirmed())
	r.wantLine("digest", "In Git · on main")
	r.wantNothingToPush()
}

// The approval hash leaves the name out: the automation stays confirmed, but
// nobody approved this text here.
func TestResolve_TakeMainOfANameAloneIsNoPushCandidate(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.own(mine)
	r.colleague("digest", realRecipe("Renamed", "mine"))
	r.run(Request{})
	r.wantState("digest", db.PushConflict)
	require.NoError(t, r.takeMain())
	require.True(t, r.indexed().Confirmed())
	r.wantNothingToPush()
}

func TestResolve_TakeMainWithoutAFileOnMain(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "main")
	r.own(mine)
	r.run(Request{})
	r.own(newest)
	r.colleague("digest", "")
	r.run(Request{})
	r.wantState("digest", db.PushConflict)
	require.NoError(t, r.takeMain())
	assert.NoFileExists(t, r.path("digest"))
	assert.Nil(t, r.indexed())
	assert.Empty(t, r.wantSynced(true).PushedBlob)
	assert.Empty(t, gitIn(t, r.work, "status", "--porcelain", "-uall"))
	assert.Nil(t, r.status("digest"))
}

func TestResolve_TakeMainThenPullPasses(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r := newConflict(t, branch)
			require.NoError(t, r.takeMain())
			r.pull()
			assert.Equal(t, theirs, r.onDisk())
			assert.Empty(t, gitIn(t, r.work, "status", "--porcelain", "-uall"))
		})
	}
}

func TestResolve_DeletedRecipe(t *testing.T) {
	t.Parallel()
	conflict := func(t *testing.T) *rig {
		r := newDeleted(t, "work", db.PushRefusedHook)
		r.colleague("digest", theirs)
		r.run(Request{Path: r.path("digest")})
		r.wantState("digest", db.PushConflict)
		return r
	}
	t.Run("keep mine", func(t *testing.T) {
		t.Parallel()
		r := conflict(t)
		c := r.compared()
		assert.Nil(t, c.MineText, "Deleted")
		require.NoError(t, r.keepMine(c.MainBlob))
		assert.Equal(t, db.PushOpDelete, r.wantState("digest", db.PushPending).Op)
		r.run(Request{})
		r.wantSynced(true)
		assert.Empty(t, r.onMain("digest"))
	})
	t.Run("take main's", func(t *testing.T) {
		t.Parallel()
		r := conflict(t)
		require.NoError(t, r.takeMain())
		assert.Equal(t, theirs, r.onDisk())
		r.wantOff()
		assert.Equal(t, db.PushOpWrite, r.wantSynced(true).Op)
		assert.False(t, r.wantLine("digest", "In Git · on main").Deleted)
		r.wantNothingToPush()
	})
	for _, state := range []string{db.PushIdle, db.PushRefusedHook} {
		t.Run("restore from "+state, func(t *testing.T) {
			t.Parallel()
			r := newDeleted(t, "work", state)
			before := r.row("digest")
			require.NoError(t, r.restore())
			assert.Equal(t, mine, r.onDisk())
			r.wantOff()
			p := r.wantState("digest", db.PushIdle)
			assert.Equal(t, db.PushOpWrite, p.Op)
			assert.False(t, p.SavedHere)
			assert.True(t, p.Synced)
			assert.Equal(t, before.PushedBlob, p.PushedBlob)
			assert.Equal(t, before.PushedCommit, p.PushedCommit)
			r.wantStaged(mine)
			r.wantLine("digest", "In Git · on main")
			r.wantNothingToPush()
		})
	}
	t.Run("only the choices its state offers", func(t *testing.T) {
		t.Parallel()
		r := conflict(t)
		require.Error(t, r.restore())
		assert.NoFileExists(t, r.path("digest"))
		r = newDeleted(t, "work", db.PushIdle)
		require.ErrorIs(t, r.takeMain(), db.ErrAutomationPushChanged)
		require.ErrorIs(t, r.keepMine(r.blob(mine)), db.ErrAutomationPushChanged)
		assert.NoFileExists(t, r.path("digest"))
	})
}

func TestResolve_RestoreRefusesExistingFile(t *testing.T) {
	t.Parallel()
	r := newDeleted(t, "work", db.PushIdle)
	before := r.row("digest")
	r.edit("digest", newest)
	require.ErrorContains(t, r.restore(), "another file")
	assert.Equal(t, newest, r.onDisk())
	assert.Equal(t, before, r.row("digest"))

	// One that appears while main is fetched is seen too.
	require.NoError(t, os.Remove(r.path("digest")))
	r.duringFetch(func() { r.edit("digest", newest) })
	require.ErrorContains(t, r.restore(), "another file")
	assert.Equal(t, newest, r.onDisk())
	assert.Equal(t, before, r.row("digest"))
}

// duringFetch runs do right after git fetched main.
func (r *rig) duringFetch(do func()) {
	r.runner.GitOptions = func(string) workbenchgit.Options {
		return workbenchgit.Options{Run: func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
			out, code, err := workbenchgit.DefaultRunner()(ctx, dir, stdin, name, args...)
			for _, a := range args {
				if a == "fetch" && do != nil {
					do()
					do = nil
				}
			}
			return out, code, err
		}}
	}
}

// A choice that loses to a save keeps the save.
func TestResolve_SaveWins(t *testing.T) {
	t.Parallel()
	r := newDeleted(t, "work", db.PushIdle)
	r.duringFetch(func() { r.own(newest) })
	require.ErrorIs(t, r.restore(), db.ErrAutomationPushChanged)
	assert.Equal(t, newest, r.onDisk())
	assert.Equal(t, newest, r.wantState("digest", db.PushPending).RecipeText)

	r = newConflict(t, "work")
	r.at("file", func() { r.own(newest) })
	require.ErrorIs(t, r.takeMain(), db.ErrAutomationPushChanged)
	assert.Equal(t, newest, r.wantState("digest", db.PushPending).RecipeText)
	assert.Equal(t, newest, r.onDisk())
	assert.Empty(t, r.staged())
}

func TestResolve_RestoreThenPullPasses(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r := newDeleted(t, branch, db.PushIdle)
			r.colleague("notes", v1) // main moved, the recipe did not
			require.NoError(t, r.restore())
			r.pull()
			assert.Equal(t, mine, r.onDisk())
			assert.Empty(t, gitIn(t, r.work, "status", "--porcelain", "-uall"))
		})
	}
}

func TestResolve_RestoreAfterColleaguesEditIsConflict(t *testing.T) {
	t.Parallel()
	for _, state := range []string{db.PushIdle, db.PushRefusedHook} {
		for _, branch := range []string{"main", "work"} {
			t.Run(state+", "+branch, func(t *testing.T) {
				t.Parallel()
				r := newDeleted(t, branch, state)
				r.colleague("digest", theirs)
				head, staged, before := r.head(), r.staged(), r.row("digest")
				require.NoError(t, r.restore())
				p := r.wantState("digest", db.PushConflict)
				assert.Equal(t, db.PushOpWrite, p.Op)
				require.NotNil(t, p.NotifiedAt, "the owner is looking at it")
				assert.Equal(t, before.PushedBlob, p.PushedBlob)
				assert.Equal(t, mine, r.onDisk())
				assert.Equal(t, head, r.head())
				assert.Equal(t, staged, r.staged())
				s := r.wantLine("digest", "In Git · differs from main")
				assert.Equal(t, []string{"compare"}, s.Banner.Buttons)
				assert.False(t, s.NeedsNotice)

				r.own(newest)
				r.run(Request{})
				r.wantState("digest", db.PushConflict)
				assert.Equal(t, theirs, r.onMain("digest"))
			})
		}
	}
}

// Reading main's text for the panel may take the network's time: the conflict
// is recorded before it, and stays when it fails.
func TestConflict_IsRecordedBeforeMainsTextIsRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		arrange func(*testing.T) *rig
		act     func(*rig) error
	}{
		"restore": {
			func(t *testing.T) *rig { return newDeleted(t, "work", db.PushIdle) },
			(*rig).restore,
		},
		"push": {
			func(t *testing.T) *rig {
				r := newStepRig(t, "work")
				r.own(mine)
				return r
			},
			func(r *rig) error { r.run(Request{}); return nil },
		},
	} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the read fails: %v", name, fails), func(t *testing.T) {
				t.Parallel()
				r := tc.arrange(t)
				r.colleague("digest", theirs)
				var during []db.AutomationPush
				r.runner.GitOptions = func(string) workbenchgit.Options {
					var o workbenchgit.Options
					o.Run = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
						if slices.Contains(args, "cat-file") && slices.Contains(args, "blob") {
							during = append(during, r.row("digest"))
							if fails {
								return nil, -1, assert.AnError
							}
						}
						return workbenchgit.DefaultRunner()(ctx, dir, stdin, name, args...)
					}
					return o
				}
				require.NoError(t, tc.act(r))
				require.Len(t, during, 1)
				assert.Equal(t, db.PushConflict, during[0].State)
				assert.Equal(t, during[0], r.row("digest"))
				assert.Equal(t, mine, r.onDisk())
			})
		}
	}
}

func TestResolve_RestoreOfflineChangesNothing(t *testing.T) {
	t.Parallel()
	r := newDeleted(t, "work", db.PushIdle)
	r.offline()
	before := r.row("digest")
	require.ErrorContains(t, r.restore(), "network")
	assert.NoFileExists(t, r.path("digest"))
	assert.Equal(t, before, r.row("digest"))
}

func TestResolve_CrashAfterTheFileIsWritten(t *testing.T) {
	t.Parallel()
	killed := func(point string) error {
		if point == "file" {
			return assert.AnError
		}
		return nil
	}
	t.Run("take main's", func(t *testing.T) {
		t.Parallel()
		r := newConflict(t, "work")
		r.runner.after = killed
		require.ErrorIs(t, r.takeMain(), assert.AnError)
		assert.Equal(t, theirs, r.onDisk())
		r.wantLine("digest", "In Git · differs from main")
		r.runner.after = nil
		require.NoError(t, r.takeMain())
		r.wantSynced(true)
		r.wantStaged(theirs)
	})
	for _, state := range []string{db.PushIdle, db.PushRefusedHook} {
		t.Run("restore from "+state, func(t *testing.T) {
			t.Parallel()
			r := newDeleted(t, "work", state)
			r.runner.after = killed
			require.ErrorIs(t, r.restore(), assert.AnError)
			s := r.wantLine("digest", "In Git · on main")
			assert.False(t, s.Deleted)
			assert.Nil(t, s.Banner)
			assert.False(t, s.NeedsNotice)
			r.wantOff()
			r.runner.after = nil
			r.clock.Advance(deleteGrace)
			r.run(Request{Path: r.path("digest")})
			p := r.wantState("digest", db.PushIdle)
			assert.Equal(t, db.PushOpDelete, p.Op)
			assert.Equal(t, mine, r.onMain("digest"))
			require.NoError(t, r.restore(), "its own text is no other file")
			assert.Equal(t, db.PushOpWrite, r.row("digest").Op)
		})
	}
}

// Killed between the row and the step: the next run finishes it.
func TestResolve_CrashBeforeTheStep(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		arrange func(*testing.T) *rig
		choose  func(*rig) error
		text    string
	}{
		"take main's": {func(t *testing.T) *rig { return newConflict(t, "work") }, (*rig).takeMain, theirs},
		"restore":     {func(t *testing.T) *rig { return newDeleted(t, "work", db.PushIdle) }, (*rig).restore, mine},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := tc.arrange(t)
			gitIn(t, r.work, "rm", "-q", "--cached", "--ignore-unmatch", digestRel)
			r.runner.after = func(point string) error {
				if point == "written" {
					return assert.AnError
				}
				return nil
			}
			require.ErrorIs(t, tc.choose(r), assert.AnError)
			assert.False(t, r.row("digest").Synced)
			r.runner = r.newRunner()
			r.run(Request{})
			assert.True(t, r.row("digest").Synced)
			r.wantStaged(tc.text)
		})
	}
}

// The verb does not wait for a push that runs (plan decision 4).
func TestResolve_BeatsARunningPush(t *testing.T) {
	t.Parallel()
	restoreAt := func(t *testing.T, point string) *rig {
		r := newDeleted(t, "work", db.PushRefusedHook)
		r.at(point, func() {
			other := r.newRunner()
			require.NoError(t, other.Restore(context.Background(), r.path("digest")))
		})
		r.run(Request{Path: r.path("digest")})
		assert.Equal(t, mine, r.onDisk())
		return r
	}
	t.Run("before it is sent", func(t *testing.T) {
		t.Parallel()
		r := restoreAt(t, "built")
		assert.Equal(t, mine, r.onMain("digest"))
		assert.Equal(t, db.PushOpWrite, r.wantState("digest", db.PushIdle).Op)
		r.wantLine("digest", "In Git · on main")
	})
	t.Run("after it was sent", func(t *testing.T) {
		t.Parallel()
		r := restoreAt(t, "pushed")
		assert.Empty(t, r.onMain("digest"))
		p := r.wantState("digest", db.PushConflict)
		assert.Empty(t, p.PushedBlob)
		assert.Equal(t, gitIn(t, r.origin, "rev-parse", "main"), p.PushedCommit)
		r.wantLine("digest", "In Git · differs from main")
	})
}

// Restore is recorded while git push sends the deletion, after the last look at
// the row: main loses the recipe all the same. The file is back, the card says
// that main differs, no later run deletes it again, and Keep Mine brings it
// back to main: the same end as a Restore after the deletion was sent.
func TestResolve_RestoreWhileItsDeletionIsSent(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r := newDeleted(t, branch, db.PushRefusedHook)
			restored := 0
			r.runner.GitOptions = func(string) workbenchgit.Options {
				return workbenchgit.Options{Run: func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
					if restored == 0 && slices.Contains(args, "push") && slices.Contains(args, "--porcelain") {
						restored++
						require.NoError(t, r.newRunner().Restore(context.Background(), r.path("digest")))
					}
					return workbenchgit.DefaultRunner()(ctx, dir, stdin, name, args...)
				}}
			}
			r.run(Request{Path: r.path("digest")})
			require.Equal(t, 1, restored)
			assert.Empty(t, r.onMain("digest"), "the deletion was under way")

			wantKept := func() {
				t.Helper()
				assert.Equal(t, mine, r.onDisk())
				r.wantOff()
				st := r.wantLine("digest", "In Git · differs from main")
				assert.False(t, st.Deleted)
				assert.True(t, st.NeedsNotice, "Restore ended well, so nobody told the owner")
				require.NotNil(t, st.Banner)
				assert.Equal(t, []string{"compare"}, st.Banner.Buttons)
			}
			wantKept()
			commits := r.commits()
			r.clock.Advance(time.Hour)
			r.run(Request{RetryNow: true})
			assert.Equal(t, commits, r.commits(), "nothing is deleted a second time")
			wantKept()

			c := r.compared()
			assert.Nil(t, c.MainText)
			assert.Equal(t, mine, *c.MineText)
			require.NoError(t, r.keepMine(c.MainBlob))
			r.run(Request{})
			assert.Equal(t, mine, r.onMain("digest"))
			r.wantLine("digest", "In Git · on main")
		})
	}
}

func (r *rig) wantTriedLater(state string) {
	r.t.Helper()
	p := r.wantState("digest", state)
	assert.False(r.t, p.Synced)
	require.NotNil(r.t, p.NextAttemptAt)
	assert.Equal(r.t, r.clock.Now().Add(30*time.Second), *p.NextAttemptAt)
}

func TestResolve_BusyFolderIsSteppedLater(t *testing.T) {
	t.Parallel()
	t.Run("take main's", func(t *testing.T) {
		t.Parallel()
		r := newConflict(t, "work")
		r.startRebase()
		require.NoError(t, r.takeMain())
		r.wantTriedLater(db.PushPushed)
		gitIn(t, r.work, "rebase", "--abort")
		r.clock.Advance(time.Minute)
		r.run(Request{})
		r.wantSynced(true)
		r.wantStaged(theirs)
	})
	// The later step goes no further than the text Restore checked.
	for name, moved := range map[string]bool{"restore": false, "restore, then main got another text": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeleted(t, "main", db.PushIdle)
			gitIn(t, r.work, "rm", "-q", "--cached", digestRel)
			gitIn(t, r.work, "commit", "-q", "-m", "without the recipe")
			gitIn(t, r.work, "reset", "-q", "HEAD^^") // before the recipe
			r.startRebase()
			require.NoError(t, r.restore())
			r.wantTriedLater(db.PushIdle)
			gitIn(t, r.work, "rebase", "--abort")
			if moved {
				r.colleague("digest", newest)
				r.fetch()
			}
			head := r.head()
			r.clock.Advance(time.Minute)
			r.run(Request{})
			assert.True(t, r.wantState("digest", db.PushIdle).Synced)
			assert.Equal(t, head, r.head())
			if !moved {
				r.wantStaged(mine)
				return
			}
			assert.Empty(t, r.staged())
			r.own(theirs)
			r.run(Request{})
			r.wantState("digest", db.PushConflict)
			assert.Equal(t, newest, r.onMain("digest"))
		})
	}
}
