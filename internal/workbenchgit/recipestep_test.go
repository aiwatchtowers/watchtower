package workbenchgit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
				if slices.Contains(args, c.call) {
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
		if slices.Contains(args, "merge-base") && args[len(args)-2] == before { // the last look before the merge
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

// startStep runs a step until a process it started has written pids to fifo.
// Those processes are gone when the test is.
func startStep(t *testing.T, ctx context.Context, o Options, main MainRef, fifo string) (pids []int, wait func() (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	var stepped bool
	var stepErr error
	go func() {
		defer close(ended)
		stepped, stepErr = StepFolder(ctx, o, RecipeStep{Rel: recipeRel, Main: main})
	}()
	t.Cleanup(func() { cancel(); <-ended })
	opened := make(chan []byte, 1)
	go func() {
		raw, _ := os.ReadFile(fifo) // opens once the writer does
		opened <- raw
	}()
	var raw []byte
	select {
	case raw = <-opened:
	case <-ended:
		t.Fatalf("the step ended before %s was written: %v, %v", fifo, stepped, stepErr)
	}
	for _, s := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(s)
		require.NoError(t, err)
		pids = append(pids, pid)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL); proctest.WaitProcessExit(t, pid) })
	}
	return pids, func() (bool, error) { <-ended; return stepped, stepErr }
}

func newFifo(t *testing.T) string {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "fifo")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	return fifo
}

// limit is a push limit that ends when the test says so.
func limit(t *testing.T, o *Options) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	o.PushContext = func(context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} }
	return cancel
}

// The post-merge hook runs, as after the owner's own pull; one that hangs is
// ended by the limit, and the next step finds the folder fast-forwarded.
func TestStep_KillsHangingPostMergeHook(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.save(t, recipeText)
	fifo := newFifo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, ".git/hooks"), 0o755))
	script(t, filepath.Join(f.dir, ".git/hooks/post-merge"), "sleep 1000000 &\necho $$ $! > '"+fifo+"'\nwait")

	o := f.options(nil)
	end := limit(t, &o)
	pids, wait := startStep(t, context.Background(), o, main, fifo)
	require.Len(t, pids, 2)
	end()
	done, err := wait()
	require.Error(t, err)
	assert.False(t, done)
	for _, pid := range pids {
		proctest.WaitProcessExit(t, pid)
	}
	f.step(t, main) // no hook this time: nothing is left to merge
	assert.Equal(t, main.Commit, head(t, f.dir))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
	assert.NoFileExists(t, filepath.Join(f.dir, ".git/index.lock"))
}

// holdCheckout stops the fast-forward half-way: a smudge filter writes its
// pid to fifo and waits for release.
func (f *recipeRepo) holdCheckout(t *testing.T) (fifo string, release func()) {
	t.Helper()
	f.colleaguePushes(t)
	fifo = newFifo(t)
	held := newFifo(t)
	gate, err := os.OpenFile(held, os.O_RDWR, 0) // for both ways, so that no end waits for the other
	require.NoError(t, err)
	t.Cleanup(func() { _ = gate.Close() })
	smudge := filepath.Join(t.TempDir(), "smudge")
	script(t, smudge, "echo $$ > '"+fifo+"'\nread -r go < '"+held+"'\ncat")
	gitIn(t, f.dir, "config", "filter.hold.smudge", smudge)
	writeFile(t, f.dir, ".git/info/attributes", "theirs.txt filter=hold\n")
	return fifo, func() {
		_, err := gate.WriteString("go\n")
		require.NoError(t, err)
	}
}

// The app quits while git writes the files: the fast-forward still ends.
func TestStep_QuitDuringTheCheckoutFinishesIt(t *testing.T) {
	f := newRecipeRepo(t)
	fifo, release := f.holdCheckout(t)
	main := f.save(t, recipeText)
	ctx, quit := context.WithCancel(context.Background())
	defer quit()
	_, wait := startStep(t, ctx, f.options(nil), main, fifo)
	quit()
	release()
	done, err := wait()
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, main.Commit, head(t, f.dir))
	assert.NoFileExists(t, filepath.Join(f.dir, ".git/index.lock"))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
}

// The limit ends a checkout that hangs, and git takes its lock along: the
// next step is not busy for ever.
func TestStep_LimitDuringTheCheckoutLeavesNoLock(t *testing.T) {
	f := newRecipeRepo(t)
	before := head(t, f.dir)
	fifo, _ := f.holdCheckout(t)
	main := f.save(t, recipeText)
	o := f.options(nil)
	end := limit(t, &o)
	pids, wait := startStep(t, context.Background(), o, main, fifo)
	end()
	done, err := wait()
	require.Error(t, err)
	assert.False(t, done)
	for _, pid := range pids {
		proctest.WaitProcessExit(t, pid)
	}
	assert.NoFileExists(t, filepath.Join(f.dir, ".git/index.lock"))
	assert.Equal(t, before, head(t, f.dir))
	assert.Equal(t, recipeText, staged(t, f.dir))
	gitIn(t, f.dir, "config", "--unset", "filter.hold.smudge")
	f.step(t, main)
	assert.Equal(t, main.Commit, head(t, f.dir))
	assert.Empty(t, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
}

// The owner committed a newer text of their own while the approved one was
// pushed: their next commit must not bring the older one back.
func TestStep_OwnersCommitOfTheRecipeIsLeft(t *testing.T) {
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			f := newRecipeRepo(t)
			main := f.land(t, recipeText)
			gitIn(t, f.dir, "switch", "-q", "-C", branch)
			addFile(t, f.dir, recipeRel, editedText, 0o644)
			before := folderState(t, f.dir)
			f.step(t, main)
			assert.Equal(t, before, folderState(t, f.dir))
			gitIn(t, f.dir, "commit", "-q", "--allow-empty", "-m", "next")
			assert.Equal(t, strings.TrimSpace(editedText), gitIn(t, f.dir, "show", "HEAD:"+recipeRel))
		})
	}
}

// Over the owner's own commit main's version is staged only when the file on
// disk is that version already.
func TestStep_OwnersCommitWithMainsFileOnDisk(t *testing.T) {
	for _, c := range []struct {
		name, main, disk string
		status           string // "M  " staged, "M " only on disk: gitIn trims the blank before it
		prepare          func(t *testing.T, f *recipeRepo)
	}{
		{name: "main's text", main: recipeText, disk: recipeText, status: "M  " + recipeRel},
		{name: "main's text in the folder's line ends", main: recipeText,
			disk: strings.ReplaceAll(recipeText, "\n", "\r\n"), status: "M  " + recipeRel,
			prepare: func(t *testing.T, f *recipeRepo) {
				writeFile(t, f.dir, ".git/info/attributes", "*.yml text eol=crlf\n")
			}},
		{name: "another text", main: recipeText, disk: secondText, status: "M " + recipeRel},
		{name: "deleted on both", main: "", disk: "", status: "D  " + recipeRel},
		{name: "deleted on main", main: "", disk: editedText},
		{name: "deleted on disk", main: recipeText, disk: "", status: "D " + recipeRel},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			if c.main == "" {
				addFile(t, f.dir, recipeRel, "name: Old\n", 0o644)
				gitIn(t, f.dir, "push", "-q", Remote, "main")
			}
			main := f.land(t, c.main)
			addFile(t, f.dir, recipeRel, editedText, 0o644)
			if c.prepare != nil {
				c.prepare(t, f)
			}
			put(t, f.dir, c.disk)
			before := head(t, f.dir)
			f.step(t, main)
			assert.Equal(t, before, head(t, f.dir))
			assert.Equal(t, c.status, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
			want := editedText
			if c.main == c.disk || c.prepare != nil {
				want = c.main
			}
			assert.Equal(t, want, staged(t, f.dir))
		})
	}
	t.Run("a link on disk", func(t *testing.T) {
		f := newRecipeRepo(t)
		main := f.land(t, recipeText)
		addFile(t, f.dir, recipeRel, editedText, 0o644)
		put(t, f.dir, "")
		require.NoError(t, os.Symlink("elsewhere", filepath.Join(f.dir, recipeRel)))
		f.step(t, main)
		assert.Equal(t, editedText, staged(t, f.dir))
	})
}

// The owner stops tracking a recipe that main has and never deleted.
func TestStep_UntrackedByTheOwnerStays(t *testing.T) {
	for _, branch := range []string{"main", "work"} {
		t.Run(branch, func(t *testing.T) {
			f := newRecipeRepo(t)
			addFile(t, f.dir, recipeRel, "name: Old\n", 0o644)
			gitIn(t, f.dir, "push", "-q", Remote, "main")
			gitIn(t, f.dir, "switch", "-q", "-C", branch)
			main := f.save(t, recipeText)
			gitIn(t, f.dir, "rm", "-q", "--cached", recipeRel)
			before := folderState(t, f.dir)
			f.step(t, main)
			assert.Equal(t, before, folderState(t, f.dir))
			assert.Equal(t, recipeText, readFile(t, f.dir, recipeRel))
		})
	}
}

// A removal that an earlier step staged is not the owner's.
func TestStep_DeletedThenCreatedAgain(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, recipeText, 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "-c", "work")
	f.step(t, f.save(t, ""))
	assert.Equal(t, "D  "+recipeRel, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
	f.step(t, f.save(t, secondText))
	assert.Equal(t, "M  "+recipeRel, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
	assert.Equal(t, secondText, staged(t, f.dir))
}

// The owner starts a merge that stops on a conflict just before the step
// writes the index.
func TestStep_MergeStartedDuringTheStep(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.land(t, recipeText)
	gitIn(t, f.dir, "switch", "-q", "-c", "side")
	commit(t, f.dir, "README.md", "side\n", "side")
	gitIn(t, f.dir, "switch", "-q", "main")
	commit(t, f.dir, "README.md", "ours\n", "ours")
	reads := 0
	var merging []string
	o := f.options(&recorder{before: func(args []string) {
		if args[0] != "ls-files" {
			return
		}
		if reads++; reads == 2 { // the last git call before the write
			tryGit(t, f.dir, "merge", "side")
			merging = folderState(t, f.dir)
		}
	}})
	done, err := stepIn(f.dir, o, main)
	require.NoError(t, err)
	assert.False(t, done)
	require.NotEmpty(t, merging)
	assert.Equal(t, merging, folderState(t, f.dir))
}

// The owner's git takes only signed commits: that is their answer, and the
// recipe stays staged.
func TestStep_SignaturePolicyIsARefusal(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "acme@example.com", "-f", key).CombinedOutput()
	require.NoError(t, err, "%s", out)
	public := readFile(t, filepath.Dir(key), "key.pub")
	for _, c := range []struct {
		name, says, allowed string
		commit              func(t *testing.T, dir string)
	}{
		{"none", "does not have a GPG signature", "", func(t *testing.T, dir string) {
			gitIn(t, dir, "commit", "-q", "-m", "plain")
		}},
		{"untrusted", "has an untrusted GPG signature", "", func(t *testing.T, dir string) {
			gitIn(t, dir, "commit", "-q", "-S", "-m", "signed")
		}},
		{"bad", "has a bad GPG signature", "acme@example.com " + public, func(t *testing.T, dir string) {
			gitIn(t, dir, "commit", "-q", "-S", "-m", "signed")
			raw := gitIn(t, dir, "cat-file", "commit", "HEAD")
			writeFile(t, dir, ".git/forged", strings.TrimSuffix(raw, "signed")+"forged\n")
			gitIn(t, dir, "reset", "-q", "--hard", gitIn(t, dir, "hash-object", "-t", "commit", "-w", ".git/forged"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			before := head(t, f.dir)
			other := filepath.Join(t.TempDir(), "other")
			gitIn(t, f.dir, "clone", "-q", f.origin, other)
			gitIn(t, other, "config", "gpg.format", "ssh")
			gitIn(t, other, "config", "user.signingKey", key)
			put(t, other, recipeText)
			gitIn(t, other, "add", recipeRel)
			c.commit(t, other)
			gitIn(t, other, "push", "-q", Remote, "main")

			signers := filepath.Join(t.TempDir(), "signers")
			require.NoError(t, os.WriteFile(signers, []byte(c.allowed), 0o600))
			gitIn(t, f.dir, "config", "gpg.ssh.allowedSignersFile", signers)
			gitIn(t, f.dir, "config", "merge.verifySignatures", "true")
			put(t, f.dir, recipeText)
			var said string
			o := f.options(nil)
			o.Run = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
				out, code, err := DefaultRunner()(ctx, dir, stdin, name, args...)
				if args[0] == "merge" && err != nil {
					said = err.Error()
				}
				return out, code, err
			}
			done, err := stepIn(f.dir, o, f.fetch(t))
			require.NoError(t, err)
			assert.True(t, done)
			assert.Contains(t, said, c.says)
			assert.Equal(t, before, head(t, f.dir))
			assert.Equal(t, "A  "+recipeRel, gitIn(t, f.dir, "status", "--porcelain", "-uall"))
		})
	}
}

// Failures that say nothing about the owner's work are tried again.
func TestStep_FailureIsAnError(t *testing.T) {
	for _, call := range []string{"rev-parse", "ls-files", "update-index", noReplace + " merge-base", "symbolic-ref", "merge --ff-only"} {
		t.Run(call, func(t *testing.T) {
			f := newRecipeRepo(t)
			main := f.save(t, recipeText)
			done, err := stepIn(f.dir, f.options(&recorder{fail: call}), main)
			require.Error(t, err)
			assert.False(t, done)
		})
	}
}

// Main's history is read only for what neither HEAD nor the file settles: in
// a treeless partial clone the read may fetch.
func TestStep_OwnersCommitWithMainsFileReadsNoHistory(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.land(t, recipeText)
	addFile(t, f.dir, recipeRel, editedText, 0o644)
	put(t, f.dir, recipeText)
	r := &recorder{}
	done, err := stepIn(f.dir, f.options(r), main)
	require.NoError(t, err)
	require.True(t, done)
	assert.Equal(t, recipeText, staged(t, f.dir))
	history := 0
	for _, args := range r.calls {
		if args[0] == "--literal-pathspecs" && args[1] == "log" {
			history++
		}
	}
	assert.Zero(t, history, "reads of main's history")
}

// The end of the run that comes before a write starts none.
func TestStep_QuitBeforeAWriteStartsNone(t *testing.T) {
	for write, last := range map[string]string{"update-index": "ls-files", "merge": "symbolic-ref"} {
		t.Run(write, func(t *testing.T) {
			f := newRecipeRepo(t)
			main := f.save(t, recipeText)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o, reads, written := f.options(nil), 0, false
			o.Run = func(c context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
				written = written || args[0] == write
				out, code, err := execRunner(c, dir, stdin, name, args...)
				if args[0] == last {
					// The index is read twice before it is written.
					if reads++; write == "merge" || reads == 2 {
						cancel()
					}
				}
				return out, code, err
			}
			done, err := StepFolder(ctx, o, RecipeStep{Rel: recipeRel, Main: main})
			require.ErrorIs(t, err, context.Canceled)
			assert.False(t, done)
			assert.False(t, written)
			f.step(t, main) // the next run finishes
			assert.Equal(t, main.Commit, head(t, f.dir))
		})
	}
}

// Main once had a folder where the recipe is now. A file below it is not a
// version of the recipe, though a literal pathspec prints it too.
func TestStep_HistoryBelowThePathIsNotTheRecipes(t *testing.T) {
	below := recipeRel + "/inner"
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, f *recipeRepo)
		want    string
	}{
		{name: "the owner staged that file's text", want: editedText, prepare: func(t *testing.T, f *recipeRepo) {
			put(t, f.dir, editedText)
			gitIn(t, f.dir, "add", recipeRel)
		}},
		{name: "the owner untracked the recipe", want: "", prepare: func(t *testing.T, f *recipeRepo) {
			addFile(t, f.dir, recipeRel, secondText, 0o644)
			gitIn(t, f.dir, "rm", "-q", "--cached", recipeRel)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecipeRepo(t)
			addFile(t, f.dir, below, editedText, 0o644)
			gitIn(t, f.dir, "rm", "-q", "-r", recipeRel)
			gitIn(t, f.dir, "commit", "-q", "-m", "no folder")
			gitIn(t, f.dir, "push", "-q", Remote, "main")
			main := f.land(t, recipeText)
			c.prepare(t, f)
			f.step(t, main)
			assert.Equal(t, c.want, staged(t, f.dir))
		})
	}
}

// The owner committed the pushed text with a mode of their own.
func TestStep_OwnersModeIsLeft(t *testing.T) {
	f := newRecipeRepo(t)
	main := f.land(t, recipeText)
	addFile(t, f.dir, recipeRel, recipeText, 0o755)
	before := folderState(t, f.dir)
	f.step(t, main)
	assert.Equal(t, before, folderState(t, f.dir))
}

// Main itself changed the mode: the version HEAD has was main's.
func TestStep_ModeChangedOnMain(t *testing.T) {
	f := newRecipeRepo(t)
	addFile(t, f.dir, recipeRel, recipeText, 0o644)
	gitIn(t, f.dir, "push", "-q", Remote, "main")
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, f.dir, "clone", "-q", f.origin, other)
	gitIn(t, other, "update-index", "--chmod=+x", recipeRel)
	gitIn(t, other, "commit", "-q", "-m", "mode")
	gitIn(t, other, "push", "-q", Remote, "main")
	gitIn(t, f.dir, "switch", "-q", "-c", "work")
	f.step(t, f.fetch(t))
	assert.True(t, strings.HasPrefix(gitIn(t, f.dir, "ls-files", "-s", "--", recipeRel), "100755 "))
}
