package workbenchgit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/proctest"
)

const (
	secondText = "name: Acme\nsteps: [second]\n"
	editedText = "name: Acme\nsteps: [edited later]\n"
)

// put writes the recipe into dir, "" removes it.
func put(t *testing.T, dir, text string) {
	t.Helper()
	path := filepath.Join(dir, recipeRel)
	if text == "" {
		require.NoError(t, os.RemoveAll(path))
		return
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
}

// land builds a commit of text ("" deletes the recipe) on origin's main
// and pushes it, as the app does.
func (f *recipeRepo) land(t *testing.T, text string) MainRef {
	t.Helper()
	main := f.fetch(t)
	c, _, err := BuildRecipeCommit(context.Background(), f.options(nil),
		RecipeCommit{Rel: recipeRel, Slug: "acme", Text: []byte(text), Delete: text == "", Main: main})
	require.NoError(t, err)
	res, err := PushRecipeCommit(context.Background(), f.options(nil), c, main)
	require.NoError(t, err)
	require.Equal(t, PushOK, res.Verdict, res.Detail)
	return MainRef{Branch: main.Branch, Commit: c}
}

// save is land with the file in the folder, as after a save in the app.
func (f *recipeRepo) save(t *testing.T, text string) MainRef {
	t.Helper()
	put(t, f.dir, text)
	return f.land(t, text)
}

func stepIn(dir string, o Options, main MainRef) (bool, error) {
	o.Folder = dir
	return StepFolder(context.Background(), o, RecipeStep{Rel: recipeRel, Main: main})
}

// step is a step that must finish.
func (f *recipeRepo) step(t *testing.T, main MainRef) {
	t.Helper()
	done, err := stepIn(f.dir, f.options(nil), main)
	require.NoError(t, err)
	require.True(t, done)
}

// staged is the recipe's text in dir's index, "" when it has no entry.
func staged(t *testing.T, dir string) string {
	t.Helper()
	if gitIn(t, dir, "ls-files", "--", recipeRel) == "" {
		return ""
	}
	return gitIn(t, dir, "show", ":"+recipeRel) + "\n"
}

func head(t *testing.T, dir string) string { t.Helper(); return gitIn(t, dir, "rev-parse", "HEAD") }

// folderState is all a step could change in dir: HEAD, its branch, the index,
// and what git says about the files.
func folderState(t *testing.T, dir string) []string {
	t.Helper()
	return []string{gitIn(t, dir, "rev-parse", "HEAD", "--symbolic-full-name", "HEAD"),
		gitIn(t, dir, "ls-files", "-s"), gitIn(t, dir, "status", "--porcelain", "-uall")}
}

// tryGit is gitIn for a command that stops half-way.
func tryGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command(gitBin(t), args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	require.Error(t, err, "git %s was expected to stop: %s", strings.Join(args, " "), out)
}

func TestStep_OnMainFastForwards(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.save(t, recipeText)
	f.step(t, main)
	assert.Equal(t, main.Commit, head(t, f.dir))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
	f.step(t, main) // again changes nothing
	assert.Equal(t, main.Commit, head(t, f.dir))
}

func TestStep_OnBranchOnlyStages(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "switch", "-q", "-c", "work")
	before := head(t, f.dir)
	main := f.save(t, recipeText)
	f.step(t, main)
	assert.Equal(t, before, head(t, f.dir))
	assert.Equal(t, before, gitIn(t, f.dir, "rev-parse", "main"))
	assert.Equal(t, "A  "+recipeRel, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
}

func TestStep_DetachedHeadOnlyStages(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "switch", "-q", "--detach")
	before := head(t, f.dir)
	f.step(t, f.save(t, recipeText))
	assert.Equal(t, before, head(t, f.dir))
	assert.Equal(t, recipeText, staged(t, f.dir))
}

func TestStep_OwnersCommitsNoFastForward(t *testing.T) {
	f := newRecipeRepo(t)
	commit(t, f.dir, "mine.txt", "mine\n", "mine")
	before := head(t, f.dir)
	f.step(t, f.save(t, recipeText))
	assert.Equal(t, before, head(t, f.dir))
	assert.Equal(t, recipeText, staged(t, f.dir))
}

// Another file main changed is dirty in the folder: git refuses the
// fast-forward, and the recipe stays staged.
func TestStep_DirtyConflictingFileKeepsStagedRecipe(t *testing.T) {
	for name, block := range map[string]func(t *testing.T, f *recipeRepo){
		"untracked": func(t *testing.T, f *recipeRepo) { writeFile(t, f.dir, "theirs.txt", "mine\n") },
		// A plain merge would overwrite an ignored file without a word.
		"ignored": func(t *testing.T, f *recipeRepo) {
			writeFile(t, f.dir, ".git/info/exclude", "theirs.txt\n")
			writeFile(t, f.dir, "theirs.txt", "mine\n")
		},
		"tracked, edited": func(t *testing.T, f *recipeRepo) {
			f.land(t, recipeText) // a base with the file, then main's change of it
			gitIn(t, f.dir, "pull", "-q", "--ff-only", Remote, "main")
			other := filepath.Join(t.TempDir(), "other")
			gitIn(t, f.dir, "clone", "-q", f.origin, other)
			commit(t, other, "theirs.txt", "newer\n", "newer")
			gitIn(t, other, "push", "-q", Remote, "main")
			writeFile(t, f.dir, "theirs.txt", "mine\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecipeRepo(t)
			f.colleaguePushes(t)
			block(t, f)
			before := head(t, f.dir)
			f.step(t, f.save(t, secondText))
			assert.Equal(t, before, head(t, f.dir))
			assert.Equal(t, secondText, staged(t, f.dir))
			assert.Equal(t, "mine\n", readFile(t, f.dir, "theirs.txt"))
		})
	}
	t.Run("an untracked folder in a file's place", func(t *testing.T) {
		f := newRecipeRepo(t)
		before := head(t, f.dir)
		f.colleaguePushes(t)
		require.NoError(t, os.Mkdir(filepath.Join(f.dir, "theirs.txt"), 0o755))
		writeFile(t, f.dir, "theirs.txt/mine", "mine\n")
		f.step(t, f.save(t, recipeText))
		assert.Equal(t, before, head(t, f.dir))
		assert.Equal(t, "mine\n", readFile(t, f.dir, "theirs.txt/mine"))
	})
}

// The owner commits on main at the last moment: git has nothing to
// fast-forward any more.
func TestStep_CommitAtTheLastMomentIsNoFailure(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.save(t, recipeText)
	o := f.options(&recorder{before: func(args []string) {
		if args[0] == "merge" {
			gitIn(t, f.dir, "commit", "-q", "--allow-empty", "-m", "mine")
		}
	}})
	done, err := stepIn(f.dir, o, main)
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, "mine", gitIn(t, f.dir, "log", "-1", "--format=%s"))
}

// A fast-forward that broke, not refused, is tried again. Here main's new
// file cannot be read.
func TestStep_BrokenFastForwardIsTriedAgain(t *testing.T) {
	f := newRecipeRepo(t)
	before := head(t, f.dir)
	f.colleaguePushes(t)
	main := f.save(t, recipeText)
	blob := gitIn(t, f.dir, "rev-parse", main.Commit+":theirs.txt")
	object := filepath.Join(f.dir, ".git/objects", blob[:2], blob[2:])
	require.NoError(t, os.Rename(object, object+".away"))
	done, err := stepIn(f.dir, f.options(nil), main)
	require.ErrorContains(t, err, "unable to read")
	assert.False(t, done)
	assert.Equal(t, before, head(t, f.dir))
	assert.Equal(t, recipeText, staged(t, f.dir))

	require.NoError(t, os.Rename(object+".away", object))
	f.step(t, main)
	assert.Equal(t, main.Commit, head(t, f.dir))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
}

// merge.autoStash would put the owner's staged work back unstaged.
func TestStep_KeepsOtherStagedWork(t *testing.T) {
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			f := newRecipeRepo(t)
			gitIn(t, f.dir, "config", "merge.autoStash", "true")
			if branch != "main" {
				gitIn(t, f.dir, "switch", "-q", "-c", branch)
			}
			main := f.save(t, recipeText)
			writeFile(t, f.dir, "README.md", "staged\n")
			writeFile(t, f.dir, "new.txt", "staged\n")
			gitIn(t, f.dir, "add", "README.md", "new.txt")
			writeFile(t, f.dir, "README.md", "edited\n")
			f.step(t, main)
			want := "MM README.md\nA  new.txt"
			if branch != "main" {
				want = "A  " + recipeRel + "\n" + want
			} else {
				assert.Equal(t, main.Commit, head(t, f.dir))
			}
			assert.Equal(t, want, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
			assert.Equal(t, "edited\n", readFile(t, f.dir, "README.md"))
		})
	}
}

func TestStep_ForeignStagedContentIsLeft(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "switch", "-q", "-c", "work")
	main := f.save(t, recipeText)
	put(t, f.dir, editedText)
	gitIn(t, f.dir, "add", recipeRel)
	before := folderState(t, f.dir)
	f.step(t, main)
	assert.Equal(t, before, folderState(t, f.dir))
}

// The folder's branch has the first text staged when the second is pushed.
func TestStep_SecondPushReplacesTheFirstStagedText(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "switch", "-q", "-c", "work")
	f.step(t, f.save(t, recipeText))
	f.step(t, f.save(t, secondText))
	assert.Equal(t, secondText, staged(t, f.dir))

	// The same when a colleague merged main into an older branch and pushed
	// that: main's first parents no longer hold the first text.
	gitIn(t, f.dir, "reset", "-q")
	put(t, f.dir, recipeText)
	gitIn(t, f.dir, "add", recipeRel)
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, f.dir, "clone", "-q", f.origin, other)
	gitIn(t, other, "switch", "-q", "-c", "older", "HEAD~2")
	commit(t, other, "theirs.txt", "theirs\n", "theirs")
	gitIn(t, other, "merge", "-q", "--no-edit", "main")
	gitIn(t, other, "push", "-q", Remote, "older:main")
	f.step(t, f.fetch(t))
	assert.Equal(t, secondText, staged(t, f.dir))
}

// A step that comes after the owner's pull must not stage the text that a
// newer commit replaced.
func TestStep_LateStepAfterPullStagesNothing(t *testing.T) {
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			f := newRecipeRepo(t)
			late := f.land(t, recipeText)
			f.land(t, secondText)
			gitIn(t, f.dir, "switch", "-q", "-C", branch)
			commit(t, f.dir, "mine.txt", "mine\n", "mine")
			gitIn(t, f.dir, "pull", "-q", "--no-rebase", "--no-edit", Remote, "main")
			before := folderState(t, f.dir)
			f.step(t, late)
			assert.Equal(t, before, folderState(t, f.dir))
			assert.Equal(t, secondText, staged(t, f.dir))
		})
	}
}

// A colleague's change after the push is the owner's to pull.
func TestStep_GoesNoFurtherThanThePushedCommit(t *testing.T) {
	f := newRecipeRepo(t)
	pushed := f.save(t, recipeText)
	f.land(t, secondText)
	f.step(t, pushed)
	assert.Equal(t, pushed.Commit, head(t, f.dir))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
	assert.Equal(t, recipeText, readFile(t, f.dir, recipeRel))
}

func TestStep_BusyRepository(t *testing.T) {
	conflicting := func(t *testing.T, f *recipeRepo) {
		gitIn(t, f.dir, "switch", "-q", "-c", "side")
		commit(t, f.dir, "README.md", "side\n", "side")
		gitIn(t, f.dir, "switch", "-q", "main")
		commit(t, f.dir, "README.md", "ours\n", "ours")
	}
	for name, start := range map[string]func(t *testing.T, f *recipeRepo){
		"rebase": func(t *testing.T, f *recipeRepo) { conflicting(t, f); tryGit(t, f.dir, "rebase", "--merge", "side") },
		"rebase, apply backend": func(t *testing.T, f *recipeRepo) {
			conflicting(t, f)
			tryGit(t, f.dir, "rebase", "--apply", "side")
		},
		"merge":       func(t *testing.T, f *recipeRepo) { conflicting(t, f); tryGit(t, f.dir, "merge", "side") },
		"cherry-pick": func(t *testing.T, f *recipeRepo) { conflicting(t, f); tryGit(t, f.dir, "cherry-pick", "side") },
		"revert": func(t *testing.T, f *recipeRepo) {
			commit(t, f.dir, "README.md", "two\n", "two")
			commit(t, f.dir, "README.md", "three\n", "three")
			tryGit(t, f.dir, "revert", "HEAD^")
		},
		"index.lock": func(t *testing.T, f *recipeRepo) { writeFile(t, f.dir, ".git/index.lock", "") },
		"unmerged recipe": func(t *testing.T, f *recipeRepo) {
			addFile(t, f.dir, recipeRel, "name: Old\n", 0o644)
			put(t, f.dir, editedText)
			gitIn(t, f.dir, "stash", "push", "-q")
			addFile(t, f.dir, recipeRel, secondText, 0o644)
			tryGit(t, f.dir, "stash", "pop")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecipeRepo(t)
			main := f.land(t, recipeText)
			start(t, f)
			before := folderState(t, f.dir)
			done, err := stepIn(f.dir, f.options(nil), main)
			require.NoError(t, err)
			assert.False(t, done)
			assert.Equal(t, before, folderState(t, f.dir))
		})
	}
	t.Run("linked worktree", func(t *testing.T) {
		f := newRecipeRepo(t)
		main := f.land(t, recipeText)
		conflicting(t, f)
		linked := addWorktree(t, f.dir, "linked", "main")
		tryGit(t, linked, "merge", "side")
		done, err := stepIn(linked, f.options(nil), main)
		require.NoError(t, err)
		assert.False(t, done, "its own merge")
		done, err = stepIn(f.dir, f.options(nil), main)
		require.NoError(t, err)
		assert.True(t, done, "a merge in another worktree")
	})
}

// Another git takes a lock between the look and the write.
func TestStep_LockedAtTheLastMoment(t *testing.T) {
	for _, c := range []struct{ call, lock string }{
		{"update-index", "index.lock"},
		{"merge", "index.lock"},
		{"merge", "HEAD.lock"},
		{"merge", "refs/heads/main.lock"},
	} {
		t.Run(c.call+", "+c.lock, func(t *testing.T) {
			f := newRecipeRepo(t)
			before := head(t, f.dir)
			main := f.save(t, recipeText)
			lock := filepath.Join(f.dir, ".git", c.lock)
			o := f.options(&recorder{before: func(args []string) {
				if args[0] == c.call {
					require.NoError(t, os.WriteFile(lock, nil, 0o600))
				}
			}})
			done, err := stepIn(f.dir, o, main)
			require.NoError(t, err)
			assert.False(t, done)
			assert.Equal(t, before, head(t, f.dir))
			require.NoError(t, os.Remove(lock))
			f.step(t, main) // the rest of the step
			assert.Equal(t, main.Commit, head(t, f.dir))
			assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
		})
	}
}

// The owner edits the file after approving: the approved text is staged, the
// edit stays on disk.
func TestStep_EditedAfterApprovalKeepsTheEdit(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, branch := range []string{"main", "work"} {
			t.Run(branch+", existing "+strconv.FormatBool(existing), func(t *testing.T) {
				f := newRecipeRepo(t)
				if existing {
					addFile(t, f.dir, recipeRel, "name: Old\n", 0o644)
					gitIn(t, f.dir, "push", "-q", Remote, "main")
				}
				gitIn(t, f.dir, "switch", "-q", "-C", branch)
				main := f.save(t, recipeText)
				put(t, f.dir, editedText)
				f.step(t, main)
				assert.Equal(t, recipeText, staged(t, f.dir))
				assert.Equal(t, editedText, readFile(t, f.dir, recipeRel))
				if branch == "main" {
					assert.Equal(t, main.Commit, head(t, f.dir))
				}
			})
		}
	}
}

func TestStep_DeletionForceRemoves(t *testing.T) {
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			f := newRecipeRepo(t)
			addFile(t, f.dir, recipeRel, recipeText, 0o644)
			gitIn(t, f.dir, "push", "-q", Remote, "main")
			gitIn(t, f.dir, "switch", "-q", "-C", branch)
			main := f.save(t, "")
			f.step(t, main)
			assert.Empty(t, staged(t, f.dir))
			assert.NoFileExists(t, filepath.Join(f.dir, recipeRel))
			if branch == "main" {
				assert.Equal(t, main.Commit, head(t, f.dir))
			}
		})
	}
	t.Run("the file is back", func(t *testing.T) { // the index entry goes, the file stays
		f := newRecipeRepo(t)
		addFile(t, f.dir, recipeRel, recipeText, 0o644)
		gitIn(t, f.dir, "push", "-q", Remote, "main")
		gitIn(t, f.dir, "switch", "-q", "-c", "work")
		main := f.land(t, "")
		f.step(t, main)
		assert.Empty(t, staged(t, f.dir))
		assert.Equal(t, recipeText, readFile(t, f.dir, recipeRel))
	})
}

// The owner's next pull or merge finds nothing in its way.
func TestStep_ThenPullPasses(t *testing.T) {
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			f := newRecipeRepo(t)
			gitIn(t, f.dir, "switch", "-q", "-C", branch)
			f.step(t, f.save(t, recipeText))
			theirs := f.colleaguePushes(t)
			gitIn(t, f.dir, "pull", "-q", "--ff-only", Remote, "main")
			assert.Equal(t, theirs, head(t, f.dir))
			assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
		})
	}
}

func TestStep_OtherWorktreesUntouched(t *testing.T) {
	f := newRecipeRepo(t)
	linked := addWorktree(t, f.dir, "linked", "main")
	other := addWorktree(t, f.dir, "other", "main")
	put(t, linked, recipeText)
	main := f.land(t, recipeText)
	bench, spare := folderState(t, f.dir), folderState(t, other)
	done, err := stepIn(linked, f.options(nil), main)
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, recipeText, staged(t, linked))
	assert.Equal(t, bench, folderState(t, f.dir))
	assert.Equal(t, spare, folderState(t, other))
}

func TestStep_TakesTheModeFromMain(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, "name: Old\n", 0o755)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "-c", "work", "HEAD^")
	f.step(t, f.save(t, recipeText))
	assert.True(t, strings.HasPrefix(gitIn(t, f.dir, "ls-files", "-s", "--", recipeRel), "100755 "))
}

// The owner switches to another branch between the staging and the
// fast-forward: it must not move that branch.
func TestStep_SwitchedBranchIsNotFastForwarded(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.save(t, recipeText)
	before := head(t, f.dir)
	o := f.options(&recorder{before: func(args []string) {
		if args[0] == "merge-base" && args[len(args)-2] == before { // the last look before the merge
			gitIn(t, f.dir, "switch", "-q", "-c", "work")
		}
	}})
	done, err := stepIn(f.dir, o, main)
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, before, gitIn(t, f.dir, "rev-parse", "work"))
	assert.Equal(t, before, gitIn(t, f.dir, "rev-parse", "main"))
	assert.Equal(t, recipeText, staged(t, f.dir))
}

// The index entry changes while main's history is read.
func TestStep_StagedMeanwhileIsLeft(t *testing.T) {
	f := newRecipeRepo(t)
	gitIn(t, f.dir, "switch", "-q", "-c", "work")
	f.step(t, f.save(t, recipeText))
	main := f.save(t, secondText)
	o := f.options(&recorder{before: func(args []string) {
		if args[0] == "--literal-pathspecs" && args[1] == "log" {
			put(t, f.dir, editedText)
			gitIn(t, f.dir, "add", recipeRel)
		}
	}})
	done, err := stepIn(f.dir, o, main)
	require.NoError(t, err)
	assert.False(t, done, "looked at again later")
	assert.Equal(t, editedText, staged(t, f.dir))
}

// The post-merge hook runs, as after the owner's own pull; one that hangs is
// ended by the limit, and the next step finds the folder fast-forwarded.
func TestStep_KillsHangingPostMergeHook(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.save(t, recipeText)
	fifo := filepath.Join(t.TempDir(), "pids")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, ".git/hooks"), 0o755))
	script(t, filepath.Join(f.dir, ".git/hooks/post-merge"), "sleep 1000000 &\necho $$ $! > '"+fifo+"'\nwait")

	ctx, cancel := context.WithCancel(context.Background())
	o := f.options(nil)
	o.PushContext = func(context.Context) (context.Context, context.CancelFunc) { return ctx, cancel }
	done := make(chan struct{})
	var stepped bool
	var stepErr error
	go func() {
		defer close(done)
		stepped, stepErr = stepIn(f.dir, o, main)
	}()
	t.Cleanup(func() { cancel(); <-done })
	opened := make(chan []byte, 1)
	go func() {
		raw, _ := os.ReadFile(fifo) // opens once the hook does
		opened <- raw
	}()
	var raw []byte
	select {
	case raw = <-opened:
	case <-done:
		t.Fatalf("the step ended before its hook ran: %v, %v", stepped, stepErr)
	}
	var pids []int
	for _, s := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(s)
		require.NoError(t, err)
		pids = append(pids, pid)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	}
	require.Len(t, pids, 2)
	cancel() // the limit
	<-done
	require.Error(t, stepErr)
	assert.False(t, stepped)
	for _, pid := range pids {
		proctest.WaitProcessExit(t, pid)
	}
	f.step(t, main) // no hook this time: nothing is left to merge
	assert.Equal(t, main.Commit, head(t, f.dir))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
	assert.NoFileExists(t, filepath.Join(f.dir, ".git/index.lock"))
}

// Failures that say nothing about the owner's work are tried again.
func TestStep_FailureIsAnError(t *testing.T) {
	for _, call := range []string{"rev-parse", "ls-files", "update-index", "merge-base", "symbolic-ref", "merge --ff-only"} {
		t.Run(call, func(t *testing.T) {
			f := newRecipeRepo(t)
			main := f.save(t, recipeText)
			done, err := stepIn(f.dir, f.options(&recorder{fail: call}), main)
			require.Error(t, err)
			assert.False(t, done)
		})
	}
}
