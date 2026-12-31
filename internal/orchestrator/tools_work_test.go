package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/foldertools"
	"watchtower/internal/gitbin"
	"watchtower/internal/proctest"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

// workFx is a goal chat whose session works in a real repository: main with
// one commit of a.txt, b.txt and .gitignore (.env), checked out on
// wt/billing.
type workFx struct {
	*goalFx
	dir  string
	deps ToolDeps
}

func newWorkFx(t *testing.T) *workFx {
	t.Helper()
	gitOK(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	fx := &workFx{goalFx: newGoalFx(t), dir: realDir(t, t.TempDir())}
	gitRun(t, fx.dir, "init", "-q", "-b", "main")
	fx.write("a.txt", "one\ntwo\n")
	fx.write("b.txt", "one\n")
	fx.write(".gitignore", ".env\n")
	fx.commit("start")
	gitRun(t, fx.dir, "checkout", "-q", "-b", "wt/billing")
	exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, fx.dir, fx.in)
	return fx
}

func (fx *workFx) write(rel, text string) {
	fx.t.Helper()
	require.NoError(fx.t, os.WriteFile(filepath.Join(fx.dir, rel), []byte(text), 0o600))
}

func (fx *workFx) commit(subject string) {
	fx.t.Helper()
	gitRun(fx.t, fx.dir, "add", "-A")
	gitRun(fx.t, fx.dir, "commit", "-q", "--allow-empty", "-m", subject)
}

// head is the repository's current commit.
func (fx *workFx) head() string {
	fx.t.Helper()
	g, err := ToolDeps{}.gitIn(fx.dir)
	require.NoError(fx.t, err)
	sha, ok, err := g.commit(context.Background(), "HEAD")
	require.NoError(fx.t, err)
	require.True(fx.t, ok)
	return sha
}

// read calls tool from the goal chat, over a registry with fx.deps.
func (fx *workFx) read(tool string, args map[string]any) (any, error) {
	fx.t.Helper()
	reg := tools.New(fx.d)
	for _, tl := range GoalTools(fx.deps) {
		require.NoError(fx.t, reg.Register(tl))
	}
	raw, err := json.Marshal(args)
	require.NoError(fx.t, err)
	return reg.CallRead(context.Background(), tool, raw, fx.goalBinding())
}

func (fx *workFx) work() sessionWork {
	fx.t.Helper()
	out, err := fx.read("session_work", map[string]any{"session_id": fx.in})
	require.NoError(fx.t, err)
	return out.(sessionWork)
}

func (fx *workFx) file(args map[string]any) sessionFile {
	fx.t.Helper()
	args["session_id"] = fx.in
	out, err := fx.read("session_file", args)
	require.NoError(fx.t, err)
	return out.(sessionFile)
}

// refused asserts the call fails with exactly msg.
func (fx *workFx) refused(tool string, args map[string]any, msg string) {
	fx.t.Helper()
	_, err := fx.read(tool, args)
	require.EqualError(fx.t, err, msg)
}

func TestSessionWork_OutsideGoalTreeRefused(t *testing.T) {
	fx := newWorkFx(t)
	exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, fx.dir, fx.out)
	fx.refused("session_work", map[string]any{"session_id": fx.out}, notInTree(fx.out))
	fx.refused("session_file", map[string]any{"session_id": fx.out, "path": "a.txt"}, notInTree(fx.out))
	fx.refused("session_work", map[string]any{"session_id": 9999}, notInTree(9999))
}

// TestSessionReads_GoalWithNoWorkbench: a goal whose target is in no
// workbench is neither offered the two reads nor answered by them.
func TestSessionReads_GoalWithNoWorkbench(t *testing.T) {
	fx := newWorkFx(t)
	reg := tools.New(fx.d)
	for _, tl := range GoalTools(fx.deps) {
		require.NoError(t, reg.Register(tl))
	}
	names := func(b tools.Binding) (out []string) {
		list, err := reg.ListFor(b)
		require.NoError(t, err)
		for _, tl := range list {
			out = append(out, tl.Name)
		}
		return out
	}
	reads := []string{"session_work", "session_file"}
	assert.Subset(t, names(fx.goalBinding()), reads)

	bare := fx.goalBinding()
	bare.WorkbenchID, bare.WorkbenchIDFunc = 0, nil
	for _, name := range reads {
		assert.NotContains(t, names(bare), name)
		raw, err := json.Marshal(map[string]any{"session_id": fx.in})
		if name == "session_file" {
			raw, err = json.Marshal(map[string]any{"session_id": fx.in, "path": "a.txt"})
		}
		require.NoError(t, err)
		_, err = reg.CallRead(context.Background(), name, raw, bare)
		require.EqualError(t, err, "this goal's target is in no workbench", name)
	}
}

func TestSessionWork_CommitsFilesUncommitted(t *testing.T) {
	fx := newWorkFx(t)
	fx.write("a.txt", "one\n2\n3\n")
	fx.commit("feat: a")
	fx.write("c.txt", "new\n")
	fx.commit("feat: c")
	fx.commit("chore: empty")
	fx.write("b.txt", "changed\n")
	fx.write(".env", "TOKEN=x\n") // ignored: not uncommitted work

	w := fx.work()
	assert.Equal(t, fx.dir, w.Folder)
	assert.Equal(t, "wt/billing", w.Branch)
	assert.Equal(t, "main", w.BaseBranch)
	assert.Equal(t, []string{"chore: empty", "feat: c", "feat: a"}, w.Commits)
	assert.Equal(t, []workedFile{{Path: "a.txt", Added: 2, Removed: 1}, {Path: "c.txt", Added: 1}}, w.Files)
	assert.Equal(t, 2, w.FilesTotal)
	assert.Equal(t, 1, w.Uncommitted)
	assert.False(t, w.MoreCommits)
	assert.False(t, w.FolderGone)
	assert.Nil(t, w.PR)
}

// TestSessionWork_WorktreeBase: a worktree cut from a feature branch is
// measured from its cut, not with the feature's own commits, and the answer
// says so, since the cut need not be on base_branch. A base that is gone
// changes nothing.
func TestSessionWork_WorktreeBase(t *testing.T) {
	fx := newWorkFx(t)
	start := fx.head()
	fx.commit("feature work of another")
	cut := fx.head()
	fx.commit("feat: mine")
	for base, want := range map[string][]string{
		cut:                      {"feat: mine"},
		start:                    {"feat: mine", "feature work of another"},
		strings.Repeat("ab", 20): {"feat: mine", "feature work of another"},
		"--output=x":             {"feat: mine", "feature work of another"},
	} {
		exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, base, fx.in)
		w := fx.work()
		assert.Equal(t, want, w.Commits, base)
		assert.Equal(t, "main", w.BaseBranch)
		recorded := base == cut || base == start
		assert.Equal(t, recorded, w.FromWorktreeStart, base)
		if !recorded {
			base = start // the merge-base
		}
		assert.Equal(t, base, w.BaseCommit)
	}
}

// TestSessionWork_MergedBranchKeepsItsWork: once main holds the branch, HEAD
// is its own merge-base; the work is still what came since the cut, unmarked.
func TestSessionWork_MergedBranchKeepsItsWork(t *testing.T) {
	fx := newWorkFx(t)
	start := fx.head()
	exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, start, fx.in)
	fx.write("a.txt", "one\nTWO\n")
	fx.commit("feat: mine")
	gitRun(t, fx.dir, "checkout", "-q", "main")
	gitRun(t, fx.dir, "merge", "-q", "--no-ff", "-m", "merge", "wt/billing")
	gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
	w := fx.work()
	assert.Equal(t, []string{"feat: mine"}, w.Commits)
	assert.Equal(t, []workedFile{{Path: "a.txt", Added: 1, Removed: 1}}, w.Files)
	assert.Equal(t, start, w.BaseCommit)
	assert.False(t, w.FromWorktreeStart)
	assert.Contains(t, fx.file(map[string]any{"path": "a.txt", "mode": "diff"}).Lines, "+TWO")
}

// TestSessionWork_NewerMainTakenIn: a branch that merged a newer main is not
// credited with main's commits.
func TestSessionWork_NewerMainTakenIn(t *testing.T) {
	fx := newWorkFx(t)
	exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, fx.head(), fx.in)
	fx.write("a.txt", "one\nTWO\n")
	fx.commit("feat: mine")
	gitRun(t, fx.dir, "checkout", "-q", "main")
	fx.write("b.txt", "another's\n")
	fx.commit("feat: another's")
	theirs := fx.head()
	gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
	gitRun(t, fx.dir, "merge", "-q", "-m", "take in main", "main")
	w := fx.work()
	assert.ElementsMatch(t, []string{"take in main", "feat: mine"}, w.Commits)
	assert.Equal(t, []workedFile{{Path: "a.txt", Added: 1, Removed: 1}}, w.Files)
	assert.Equal(t, theirs, w.BaseCommit)
	assert.False(t, w.FromWorktreeStart)
}

// TestSessionWork_BaseByHistory: the work is what main does not hold yet, or,
// once main holds all of it, everything since the worktree was cut. Known
// limits (see base): "merged, then continued" and "local main forwarded, more"
// no longer list the commits main took, "squash-merged" still does, and the
// last seven list what came in with a topic or from main, so they are not
// marked.
func TestSessionWork_BaseByHistory(t *testing.T) {
	const (
		mine, more, taken = "feat: mine", "feat: more", "take in main"
		theirs, theirs2   = "feat: another's", "feat: another's too"
	)
	for name, c := range map[string]struct {
		steps   []string
		commits []string // counted; theirs among them = b.txt is too
		since   string   // the subject of the commit counted from
		marked  bool
	}{
		"no work yet":                  {nil, nil, "start", true},
		"no default branch":            {[]string{"no main", "work"}, []string{mine}, "start", true},
		"main of another history":      {[]string{"unrelated main", "work"}, []string{mine}, "start", true},
		"main has gone nowhere":        {[]string{"work"}, []string{mine}, "start", true},
		"main went on, not taken in":   {[]string{"work", "main"}, []string{mine}, "start", true},
		"merged and stopped":           {[]string{"work", "merge"}, []string{mine}, "start", false},
		"merged, then continued":       {[]string{"work", "merge", "more"}, []string{more}, mine, false},
		"merged twice":                 {[]string{"work", "merge", "more", "merge"}, []string{more, mine}, "start", false},
		"merged, main went on":         {[]string{"work", "merge", "main"}, []string{mine}, "start", false},
		"squash-merged":                {[]string{"work", "squash"}, []string{mine}, "start", true},
		"forwarded":                    {[]string{"work", "forward"}, []string{mine}, "start", false},
		"forwarded, main went on":      {[]string{"work", "forward", "main"}, []string{mine}, "start", false},
		"local main forwarded, more":   {[]string{"origin", "work", "forward", "more"}, []string{more}, mine, false},
		"newer main merged in":         {[]string{"work", "main", "take"}, []string{taken, mine}, theirs, false},
		"newer main not on origin":     {[]string{"origin", "work", "main", "take"}, []string{taken, mine}, theirs, false},
		"newer still not on origin":    {[]string{"work", "main", "origin", "main again", "take"}, []string{taken, mine}, theirs2, false},
		"local main behind origin":     {[]string{"work", "main", "main again", "take", "origin", "main back"}, []string{taken, mine}, theirs2, false},
		"another session's main too":   {[]string{"main", "work", "take", "other session"}, []string{taken, mine}, theirs, false},
		"a topic main holds as well":   {[]string{"work", "topic", "main takes topic", "take topic"}, []string{taken, mine}, theirs, false},
		"rebased on a newer main":      {[]string{"work", "main", "rebase"}, []string{mine}, theirs, false},
		"merged crosswise":             {[]string{"work", "later", "main", "merge", "take main^"}, []string{taken, mine}, theirs, false},
		"cut from a feature, a topic":  {[]string{"other", "cut", "work", "topic", "main takes topic", "take topic"}, []string{taken, mine, theirs}, "cut", false},
		"a topic older than the cut":   {[]string{"topic", "later", "main other", "take", "cut", "work", "main takes topic", "take topic"}, []string{taken, mine, theirs}, "cut", false},
		"merged in, then merged":       {[]string{"work", "main", "take", "merge"}, []string{taken, mine, theirs}, "start", false},
		"rebased, then merged":         {[]string{"work", "main", "rebase", "merge"}, []string{mine, theirs}, "start", false},
		"rebased, main forwarded":      {[]string{"work", "main", "rebase", "forward"}, []string{mine, theirs}, "start", false},
		"merged, not on origin yet":    {[]string{"work", "main", "origin", "take", "merge"}, []string{taken, mine, theirs}, "start", false},
		"only forwarded to newer main": {[]string{"main", "take"}, []string{theirs}, "start", false},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newWorkFx(t)
			at := map[string]string{"start": fx.head()}
			exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, at["start"], fx.in)
			onMain := func(do func()) {
				gitRun(t, fx.dir, "checkout", "-q", "main")
				do()
				gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
			}
			other := func() {
				fx.write("c.txt", "from before the cut\n")
				fx.commit("feat: from before the cut")
			}
			for _, step := range c.steps {
				switch step {
				case "origin":
					gitRun(t, fx.dir, "update-ref", "refs/remotes/origin/main", "main")
				case "work":
					fx.write("a.txt", "one\nTWO\n")
					fx.commit(mine)
					at[mine] = fx.head()
				case "more":
					fx.write("a.txt", "one\nTWO\nthree\n")
					fx.commit(more)
				case "main":
					onMain(func() {
						fx.write("b.txt", "another's\n")
						fx.commit(theirs)
						at[theirs] = fx.head()
					})
				case "main again":
					onMain(func() {
						fx.write("b.txt", "another's\ntoo\n")
						fx.commit(theirs2)
						at[theirs2] = fx.head()
					})
				case "no main":
					gitRun(t, fx.dir, "branch", "-m", "main", "develop")
				case "unrelated main":
					gitRun(t, fx.dir, "checkout", "-q", "--orphan", "fresh")
					fx.commit("another start")
					gitRun(t, fx.dir, "branch", "-M", "fresh", "main")
					gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
				case "main back":
					gitRun(t, fx.dir, "update-ref", "refs/heads/main", "main^")
				case "other session": // it took main in too, and main was forwarded to it
					gitRun(t, fx.dir, "checkout", "-q", "-b", "wt/other", at["start"])
					fx.write("c.txt", "the other's\n")
					fx.commit("feat: the other session's")
					gitRun(t, fx.dir, "merge", "-q", "-m", "take in main there", "main")
					onMain(func() { gitRun(t, fx.dir, "merge", "-q", "--ff-only", "wt/other") })
				case "topic":
					gitRun(t, fx.dir, "checkout", "-q", "-b", "topic", "main")
					fx.write("b.txt", "another's\n")
					fx.commit(theirs)
					at[theirs] = fx.head()
					gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
				case "main takes topic":
					onMain(func() { gitRun(t, fx.dir, "merge", "-q", "--no-ff", "-m", "merge topic", "topic") })
				case "take topic":
					gitRun(t, fx.dir, "merge", "-q", "-m", taken, "topic")
				case "other":
					other()
				case "main other":
					onMain(other)
				case "cut": // the worktree is cut only here
					at["cut"] = fx.head()
					exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, at["cut"], fx.in)
				case "later": // git names the newer of two merge-bases first, so only --all shows the older
					t.Setenv("GIT_COMMITTER_DATE", "2099-01-01T00:00:00Z")
				case "squash":
					onMain(func() {
						gitRun(t, fx.dir, "merge", "-q", "--squash", "wt/billing")
						fx.commit("feat: mine, squashed")
					})
				case "take":
					gitRun(t, fx.dir, "merge", "-q", "-m", taken, "main")
				case "take main^":
					gitRun(t, fx.dir, "merge", "-q", "-m", taken, "main^")
				case "rebase":
					gitRun(t, fx.dir, "rebase", "-q", "main")
				case "merge":
					onMain(func() { gitRun(t, fx.dir, "merge", "-q", "--no-ff", "-m", "merge", "wt/billing") })
				case "forward":
					onMain(func() { gitRun(t, fx.dir, "merge", "-q", "--ff-only", "wt/billing") })
				default:
					t.Fatalf("no step %q", step)
				}
			}
			w := fx.work()
			assert.ElementsMatch(t, c.commits, w.Commits)
			assert.Equal(t, at[c.since], w.BaseCommit)
			assert.Equal(t, c.marked, w.FromWorktreeStart)
			for path, counted := range map[string]bool{
				"a.txt": slices.Contains(c.commits, mine) || slices.Contains(c.commits, more),
				"b.txt": slices.Contains(c.commits, theirs),
			} {
				assert.Equal(t, counted, slices.ContainsFunc(w.Files, func(f workedFile) bool { return f.Path == path }), path)
				assert.Equal(t, counted, len(fx.file(map[string]any{"path": path, "mode": "diff"}).Lines) > 0, "the diff of "+path)
			}
		})
	}
}

// gitStub is ToolDeps.git for a script with body in place of git.
func gitStub(t *testing.T, body string) func() (string, bool) {
	t.Helper()
	stub := filepath.Join(t.TempDir(), "git")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	return func() (string, bool) { return stub, true }
}

// TestSessionWork_DefaultBranchReadOnce: a default branch that moves while the
// tool reads, as after a fetch, changes nothing in this answer.
func TestSessionWork_DefaultBranchReadOnce(t *testing.T) {
	fx := newWorkFx(t)
	start := fx.head()
	exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, start, fx.in)
	gitRun(t, fx.dir, "checkout", "-q", "-b", "topic")
	fx.write("b.txt", "another's\n")
	fx.commit("feat: another's")
	gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
	fx.write("a.txt", "one\nTWO\n")
	fx.commit("feat: mine")
	gitRun(t, fx.dir, "merge", "-q", "-m", "take in topic", "topic")
	git, ok := gitbin.Locate()
	require.True(t, ok)
	fx.deps.git = gitStub(t, `'`+git+`' "$@"; code=$?
case "$*" in *'refs/heads/main^{commit}'*) '`+git+`' -C '`+fx.dir+`' update-ref refs/heads/main topic;; esac
exit $code`)
	w := fx.work()
	gitRun(t, fx.dir, "merge-base", "--is-ancestor", "topic", "main") // it did move
	assert.Equal(t, start, w.BaseCommit)
	assert.True(t, w.FromWorktreeStart)
	assert.ElementsMatch(t, []string{"take in topic", "feat: mine", "feat: another's"}, w.Commits)
}

// TestSessionWork_HeadReadOnce: a commit made while the tool reads is in
// neither the commits nor the files.
func TestSessionWork_HeadReadOnce(t *testing.T) {
	fx := newWorkFx(t)
	exec(t, fx.d, `UPDATE terminal_sessions SET worktree_base = ? WHERE id = ?`, fx.head(), fx.in)
	fx.write("a.txt", "one\nTWO\n")
	fx.commit("feat: mine")
	gitRun(t, fx.dir, "checkout", "-q", "-b", "next")
	fx.write("c.txt", "more\n")
	fx.commit("feat: next")
	next := fx.head()
	gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
	git, ok := gitbin.Locate()
	require.True(t, ok)
	fx.deps.git = gitStub(t, `'`+git+`' "$@"; code=$?
case "$*" in *'HEAD^{commit}'*) '`+git+`' -C '`+fx.dir+`' update-ref refs/heads/wt/billing next;; esac
exit $code`)
	w := fx.work()
	assert.Equal(t, next, fx.head()) // it did move
	assert.Equal(t, []string{"feat: mine"}, w.Commits)
	assert.Equal(t, []workedFile{{Path: "a.txt", Added: 1, Removed: 1}}, w.Files)
}

// TestSessionReads_GitNeverFetches: a session's folder can be a partial
// clone, where git fetches a blob it lacks unless told not to.
func TestSessionReads_GitNeverFetches(t *testing.T) {
	fx := newWorkFx(t)
	fx.write("a.txt", "one\nTWO\n")
	fx.commit("feat: a")
	git, ok := gitbin.Locate()
	require.True(t, ok)
	log := filepath.Join(t.TempDir(), "log")
	fx.deps.git = gitStub(t, `echo "$GIT_NO_LAZY_FETCH,${GIT_ALLOW_PROTOCOL-unset}, $*" >> '`+log+`'; exec '`+git+`' "$@"`)
	fx.work()
	fx.file(map[string]any{"path": "a.txt", "mode": "diff"})
	raw, err := os.ReadFile(log)
	require.NoError(t, err)
	for _, command := range []string{" status ", " log ", " diff ", " ls-tree ", " merge-base "} {
		seen := false
		for line := range strings.Lines(string(raw)) {
			if strings.Contains(line, command) {
				seen = true
				assert.True(t, strings.HasPrefix(line, "1,, "), line)
			}
		}
		assert.True(t, seen, command)
	}
}

// TestSessionReads_FolderRemovedMeanwhile: git's failure in a folder that
// went away during the call is told as the folder being gone.
func TestSessionReads_FolderRemovedMeanwhile(t *testing.T) {
	fx := newWorkFx(t)
	fx.deps.git = gitStub(t, `rm -rf '`+fx.dir+`'; exit 1`)
	exec(t, fx.d, `UPDATE targets SET pr = '#12' WHERE id = ?`, fx.goal)
	w := fx.work()
	assert.Equal(t, sessionWork{Folder: fx.dir, FolderGone: true, Commits: []string{}, Files: []workedFile{}, PR: &workPR{Number: 12, Stale: true}}, w)

	fx = newWorkFx(t)
	fx.deps.git = gitStub(t, `rm -rf '`+fx.dir+`'; exit 1`)
	fx.refused("session_file", map[string]any{"session_id": fx.in, "path": "a.txt", "mode": "diff"}, "the session's folder is gone")
}

func TestSessionWork_Caps(t *testing.T) {
	fx := newWorkFx(t)
	for i := range 120 {
		fx.write(fmt.Sprintf("f%03d.txt", i), "x\n")
	}
	for i := range 40 {
		fx.commit(fmt.Sprintf("commit %d", i))
	}
	w := fx.work()
	require.Len(t, w.Commits, 30)
	assert.Equal(t, "commit 39", w.Commits[0], "the newest")
	assert.True(t, w.MoreCommits)
	assert.Len(t, w.Files, 100)
	assert.Equal(t, 120, w.FilesTotal)
}

func TestSessionWork_PlainCheckout(t *testing.T) {
	fx := newWorkFx(t)
	gitRun(t, fx.dir, "checkout", "-q", "main")
	w := fx.work()
	assert.Equal(t, "main", w.Branch)
	assert.Empty(t, w.Commits)
	assert.Empty(t, w.Files)

	// A repository with no commit, and a folder in no repository.
	empty := t.TempDir()
	gitRun(t, empty, "init", "-q", "-b", "main")
	exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, empty, fx.in)
	w = fx.work()
	assert.Equal(t, "main", w.Branch)
	assert.Empty(t, w.Commits)
	exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, t.TempDir(), fx.in)
	w = fx.work()
	assert.True(t, w.NoRepository)
	fx.refused("session_file", map[string]any{"session_id": fx.in, "path": "none.txt", "mode": "diff"}, "the session's folder is in no git repository")
}

// ghAnswer is a RunGh that answers one PR with no comment on a line, and
// records the folder and branch it was asked for.
func ghAnswer(asked *[]string) func(context.Context, string, string, ...string) ([]byte, error) {
	return func(_ context.Context, dir, _ string, args ...string) ([]byte, error) {
		if args[0] == "api" {
			return []byte(`[]`), nil
		}
		*asked = append(*asked, dir, args[2])
		return []byte(`{"number":7,"url":"https://github.com/acme/web/pull/7","state":"OPEN","reviewDecision":"CHANGES_REQUESTED",
			"statusCheckRollup":[{"__typename":"StatusContext","context":"lint","state":"FAILURE"}],
			"comments":[{"author":{"login":"colleague"},"body":"rename it","createdAt":"2026-12-01T10:00:00Z"}]}`), nil
	}
}

func TestSessionWork_FolderGone(t *testing.T) {
	fx := newWorkFx(t)
	home := t.TempDir()
	gitRun(t, home, "init", "-q")
	exec(t, fx.d, `UPDATE projects SET folder_path = ? WHERE id = ?`, home, fx.wb)
	exec(t, fx.d, `UPDATE terminal_sessions SET workbench_folder_id = NULL, folder_path = ?, worktree_branch = 'wt/billing' WHERE id = ?`,
		filepath.Join(home, "gone"), fx.in)
	var asked []string
	fx.deps.RunGh = ghAnswer(&asked)
	w := fx.work()
	assert.True(t, w.FolderGone)
	assert.Empty(t, w.Commits)
	assert.Equal(t, []string{home, "wt/billing"}, asked)
	assert.Equal(t, &workPR{Number: 7, State: "OPEN", ReviewDecision: "CHANGES_REQUESTED", CommentCount: 1,
		Checks:   &workChecks{State: "red", Total: 1, Failed: []string{"lint"}},
		Comments: []workComment{{Author: "colleague", At: "2026-12-01T10:00:00Z", Body: "rename it"}}}, w.PR)

	// With no worktree branch, the target's; with no folder of the workbench
	// either, only the stored PR.
	exec(t, fx.d, `UPDATE terminal_sessions SET worktree_branch = NULL WHERE id = ?`, fx.in)
	exec(t, fx.d, `UPDATE targets SET branch = 'feature/billing', pr = '#12' WHERE id = ?`, fx.goal)
	asked = nil
	fx.work()
	assert.Equal(t, []string{home, "feature/billing"}, asked)
	exec(t, fx.d, `UPDATE projects SET folder_path = ? WHERE id = ?`, filepath.Join(home, "gone"), fx.wb)
	asked = nil
	assert.Equal(t, &workPR{Number: 12, Stale: true}, fx.work().PR)
	assert.Empty(t, asked)
}

func TestSessionWork_GhFailsGivesStoredPR(t *testing.T) {
	fx := newWorkFx(t)
	stub := filepath.Join(t.TempDir(), "gh")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\necho 'cannot connect' >&2\nexit 1\n"), 0o700))
	fx.deps.RunGh = func(ctx context.Context, dir, _ string, args ...string) ([]byte, error) {
		return watchmanact.GroupRun(ctx, dir, stub, args...)
	}
	pr := fx.work().PR
	assert.Zero(t, pr.Number, "no stored PR: the failure is told, not hidden")
	assert.True(t, pr.Stale)
	assert.Contains(t, pr.Error, "cannot connect")

	exec(t, fx.d, `UPDATE targets SET pr = 'https://github.com/acme/web/pull/12' WHERE id = ?`, fx.goal)
	pr = fx.work().PR
	assert.EqualValues(t, 12, pr.Number)
	assert.True(t, pr.Stale)
	assert.Contains(t, pr.Error, "cannot connect")

	// gh answers that the branch has no PR: the stored one, with no error.
	fx.deps.RunGh = func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("no pull requests found for branch")
	}
	assert.Equal(t, &workPR{Number: 12, Stale: true}, fx.work().PR)
}

// TestSessionWork_GhFailsGivesCachedPR: with no answer from gh, the state
// cached for the session's folder stands in, by the target's PR or by the
// branch.
func TestSessionWork_GhFailsGivesCachedPR(t *testing.T) {
	fx := newWorkFx(t)
	folder, err := fx.d.SessionFolderID(context.Background(), fx.in)
	require.NoError(t, err)
	cache := func(ref, state string, number int64) {
		require.NoError(t, fx.d.UpsertPRState(db.PRState{WorkbenchID: fx.wb, FolderID: folder, Ref: ref, State: state,
			PRNumber: sql.NullInt64{Int64: number, Valid: number > 0}, CheckedAt: "2026-12-01T10:00:00Z"}))
	}
	var answer error
	fx.deps.RunGh = func(context.Context, string, string, ...string) ([]byte, error) { return nil, answer }
	stale := func(number int64, state string) {
		t.Helper()
		answer = errors.New("offline")
		pr := fx.work().PR
		assert.Contains(t, pr.Error, "offline")
		pr.Error = ""
		assert.Equal(t, &workPR{Number: number, State: state, Stale: true}, pr)
	}
	stale(0, "")
	cache("branch:wt/billing", "none", 0)
	stale(0, "")
	cache("branch:wt/billing", "open", 9)
	stale(9, "OPEN")
	answer = errors.New("no pull requests found for branch")
	assert.Nil(t, fx.work().PR, "gh answered: the branch has none now")

	exec(t, fx.d, `UPDATE targets SET pr = '#12' WHERE id = ?`, fx.goal)
	stale(12, "")
	cache("pr:12", "unknown", 12)
	stale(12, "")
	cache("pr:12", "merged", 12)
	stale(12, "MERGED")
}

// TestSessionWork_NoRepositoryNoGh: in a folder that is no repository gh is
// not asked; the stored PR stands in, with no error.
func TestSessionWork_NoRepositoryNoGh(t *testing.T) {
	fx := newWorkFx(t)
	plain := t.TempDir()
	if gitbin.InsideRepository(plain) {
		t.Skip("the temp dir is inside a repository")
	}
	exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ?, worktree_branch = 'wt/billing' WHERE id = ?`, plain, fx.in)
	exec(t, fx.d, `UPDATE targets SET pr = '#12' WHERE id = ?`, fx.goal)
	folder, err := fx.d.SessionFolderID(context.Background(), fx.in)
	require.NoError(t, err)
	require.NoError(t, fx.d.UpsertPRState(db.PRState{WorkbenchID: fx.wb, FolderID: folder, Ref: "pr:12", State: "merged",
		PRNumber: sql.NullInt64{Int64: 12, Valid: true}, CheckedAt: "2026-12-01T10:00:00Z"}))
	fx.deps.RunGh = func(context.Context, string, string, ...string) ([]byte, error) {
		t.Error("gh ran")
		return nil, nil
	}
	w := fx.work()
	assert.True(t, w.NoRepository)
	assert.Equal(t, &workPR{Number: 12, State: "MERGED", Stale: true}, w.PR)
}

// TestSessionWork_NoGitNoGh: gh would run the git that is not there, which
// on a new Mac opens the install dialog.
func TestSessionWork_NoGitNoGh(t *testing.T) {
	fx := newWorkFx(t)
	home := t.TempDir()
	gitRun(t, home, "init", "-q")
	exec(t, fx.d, `UPDATE projects SET folder_path = ? WHERE id = ?`, home, fx.wb)
	exec(t, fx.d, `UPDATE terminal_sessions SET workbench_folder_id = NULL, folder_path = ?, worktree_branch = 'wt/billing' WHERE id = ?`,
		filepath.Join(home, "gone"), fx.in)
	fx.deps.git = func() (string, bool) { return "", false }
	fx.deps.RunGh = func(context.Context, string, string, ...string) ([]byte, error) {
		t.Error("gh ran")
		return nil, nil
	}
	assert.Equal(t, &workPR{Stale: true, Error: gitbin.ErrUnavailable.Error()}, fx.work().PR)
}

// limitAfter is ToolDeps.limit that ends each command's time when done is
// closed, and records the limits asked for.
func limitAfter(done <-chan struct{}, asked *[]time.Duration) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	return func(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
		*asked = append(*asked, limit)
		ctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-done:
				cancel()
			case <-ctx.Done():
			}
		}()
		return ctx, cancel
	}
}

func TestSessionWork_GhSlowIsCut(t *testing.T) {
	fx := newWorkFx(t)
	done := make(chan struct{})
	var asked []time.Duration
	fx.deps.limit = limitAfter(done, &asked)
	fx.deps.RunGh = func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
		close(done)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	assert.Equal(t, &workPR{Stale: true, Error: "gh did not answer within 15s"}, fx.work().PR)
	assert.Equal(t, 15*time.Second, asked[len(asked)-1])
	assert.Equal(t, 10*time.Second, asked[0])

	// Only the second read is late: the PR stands, with a mark.
	done = make(chan struct{})
	fx.deps.limit = limitAfter(done, &asked)
	var branches []string
	answer := ghAnswer(&branches)
	fx.deps.RunGh = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if args[0] != "api" {
			return answer(ctx, dir, name, args...)
		}
		close(done)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	pr := fx.work().PR
	assert.EqualValues(t, 7, pr.Number)
	assert.False(t, pr.Stale)
	assert.Len(t, pr.Comments, 1)
	assert.Equal(t, "gh did not answer within 15s", pr.LineCommentsError)
}

func TestSessionWork_GitKilledAtLimit(t *testing.T) {
	fx := newWorkFx(t)
	tmp := t.TempDir()
	fifo := filepath.Join(tmp, "pid")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	done := make(chan struct{})
	var asked []time.Duration
	fx.deps.git = gitStub(t, `sleep 1000000 & echo "$$ $!" > '`+fifo+`'; wait`)
	fx.deps.GitLimit, fx.deps.limit = 3*time.Second, limitAfter(done, &asked)

	result := make(chan error, 1)
	go func() {
		_, err := fx.read("session_work", map[string]any{"session_id": fx.in})
		result <- err
	}()
	_, child := proctest.StubPIDs(t, fifo, result)
	close(done)
	require.EqualError(t, <-result, "git symbolic-ref did not answer within 3s")
	proctest.WaitProcessExit(t, child)
	assert.Equal(t, []time.Duration{3 * time.Second}, asked)
}

// TestSessionWork_GitError: a repository git cannot read is an error with
// git's text, never an empty answer.
func TestSessionWork_GitError(t *testing.T) {
	fx := newWorkFx(t)
	require.NoError(t, os.WriteFile(filepath.Join(fx.dir, ".git", "index"), []byte("DIRC half"), 0o600))
	_, err := fx.read("session_work", map[string]any{"session_id": fx.in})
	require.ErrorContains(t, err, "git status")
	require.ErrorContains(t, err, "index")
}

func TestSessionFile_Paging(t *testing.T) {
	fx := newWorkFx(t)
	var text strings.Builder
	for i := range 900 {
		fmt.Fprintf(&text, "line %d\n", i)
	}
	fx.write("long.txt", text.String())
	page := fx.file(map[string]any{"path": "long.txt"})
	require.Len(t, page.Lines, 400)
	assert.Equal(t, "line 0", page.Lines[0])
	assert.True(t, page.More)
	assert.Equal(t, 400, page.NextOffset)
	page = fx.file(map[string]any{"path": "long.txt", "offset": 400})
	require.Len(t, page.Lines, 400)
	assert.Equal(t, "line 400", page.Lines[0])
	assert.True(t, page.More)
	page = fx.file(map[string]any{"path": "long.txt", "offset": 800, "mode": "content"})
	assert.Len(t, page.Lines, 100)
	assert.False(t, page.More)
	assert.Zero(t, page.NextOffset)
	assert.Empty(t, fx.file(map[string]any{"path": "long.txt", "offset": 5000}).Lines)

	// Long lines end a page sooner, with no line lost.
	fx.write("wide.txt", strings.Repeat(strings.Repeat("x", 1000)+"\n", 100))
	page = fx.file(map[string]any{"path": "wide.txt"})
	assert.Len(t, page.Lines, 65)
	assert.True(t, page.More)
	assert.Equal(t, 65, page.NextOffset)

	for msg, args := range map[string]map[string]any{
		"mode must be content or diff": {"path": "a.txt", "mode": "blame"},
		"offset must be 0 or more":     {"path": "a.txt", "offset": -1},
		"path is empty":                {"path": ""},
	} {
		args["session_id"] = fx.in
		fx.refused("session_file", args, msg)
	}
}

func TestSessionFile_Diff(t *testing.T) {
	fx := newWorkFx(t)
	fx.write("a.txt", "one\nTWO\n")
	fx.write("b.txt", "other\n")
	fx.commit("feat: a")
	fx.write("a.txt", "one\nTWO\nthree\n") // not committed: in the diff too
	page := fx.file(map[string]any{"path": "a.txt", "mode": "diff"})
	text := strings.Join(page.Lines, "\n")
	assert.Contains(t, text, "-two\n+TWO\n+three")
	assert.NotContains(t, text, "b.txt")
	assert.False(t, page.More)

	fx.write("b.txt", strings.Repeat("x\n", 900))
	page = fx.file(map[string]any{"path": "b.txt", "mode": "diff"})
	assert.Len(t, page.Lines, 400)
	assert.True(t, page.More)
	page = fx.file(map[string]any{"path": "b.txt", "mode": "diff", "offset": 800})
	assert.Len(t, page.Lines, 106) // 5 lines of header, -one, 900 added
	assert.False(t, page.More)

	fx.write("untracked.txt", "x\n")
	assert.Empty(t, fx.file(map[string]any{"path": "untracked.txt", "mode": "diff"}).Lines)
	gitRun(t, fx.dir, "branch", "-D", "main")
	fx.refused("session_file", map[string]any{"session_id": fx.in, "path": "a.txt", "mode": "diff"}, "there is no base branch to compare with")
}

// TestSessionFile_DiffThroughLink: git is given the file the sandbox judged,
// not the link that led to it.
func TestSessionFile_DiffThroughLink(t *testing.T) {
	fx := newWorkFx(t)
	require.NoError(t, os.Symlink("a.txt", filepath.Join(fx.dir, "link.txt")))
	fx.commit("a link")
	fx.write("a.txt", "one\nTWO\n")
	assert.Contains(t, fx.file(map[string]any{"path": "link.txt", "mode": "diff"}).Lines, "+TWO")
}

// TestSessionFile_DiffOfDeletedFile: a deleted file has a diff, for a path
// that could be read if it were there.
func TestSessionFile_DiffOfDeletedFile(t *testing.T) {
	fx := newWorkFx(t)
	gitRun(t, fx.dir, "checkout", "-q", "main")
	require.NoError(t, os.Mkdir(filepath.Join(fx.dir, "sub"), 0o700))
	fx.write("sub/c.txt", "gone\n")
	fx.write("secret.txt", "TOKEN\n")
	require.NoError(t, os.Mkdir(filepath.Join(fx.dir, "a blob b"), 0o700))
	fx.write("a blob b/d.txt", "unjudged\n")
	fx.commit("more")
	gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
	gitRun(t, fx.dir, "merge", "-q", "main")
	fx.write(".gitignore", ".env\nsecret.txt\n")
	require.NoError(t, os.RemoveAll(filepath.Join(fx.dir, "sub")))
	require.NoError(t, os.RemoveAll(filepath.Join(fx.dir, "a blob b")))
	require.NoError(t, os.Remove(filepath.Join(fx.dir, "secret.txt")))
	require.NoError(t, os.Remove(filepath.Join(fx.dir, "a.txt")))
	for path, line := range map[string]string{"a.txt": "-two", "sub/c.txt": "-gone"} {
		page := fx.file(map[string]any{"path": path, "mode": "diff"})
		assert.Contains(t, page.Lines, line)
		assert.Contains(t, page.Lines, "+++ /dev/null")
		_, err := fx.read("session_file", map[string]any{"session_id": fx.in, "path": path})
		require.EqualError(t, err, "no such file in the folder")
	}
	fx.refused("session_file", map[string]any{"session_id": fx.in, "path": "never.txt", "mode": "diff"}, "no such file in the folder, now or at the base")
	for _, dir := range []string{"sub", "a blob b"} {
		fx.refused("session_file", map[string]any{"session_id": fx.in, "path": dir, "mode": "diff"}, "the path is not a file at the base")
	}

	// .gitignore rules once the deletion is staged: until then git tracks the
	// file, and a tracked file is readable there too.
	gitRun(t, fx.dir, "add", "-A")
	_, err := fx.read("session_file", map[string]any{"session_id": fx.in, "path": "secret.txt", "mode": "diff"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "TOKEN")
	assert.Contains(t, fx.file(map[string]any{"path": "a.txt", "mode": "diff"}).Lines, "-two")
}

// TestSessionFile_SecretListRefused: a file of the list of credentials is
// refused though git does not ignore it, there or deleted.
func TestSessionFile_SecretListRefused(t *testing.T) {
	fx := newWorkFx(t)
	gitRun(t, fx.dir, "checkout", "-q", "main")
	fx.write(".netrc", "TOKEN\n")
	fx.commit("a credential")
	gitRun(t, fx.dir, "checkout", "-q", "wt/billing")
	gitRun(t, fx.dir, "merge", "-q", "main")
	t.Setenv("HOME", fx.dir)
	refused := func(modes ...string) {
		t.Helper()
		for _, mode := range modes {
			_, err := fx.read("session_file", map[string]any{"session_id": fx.in, "path": ".netrc", "mode": mode})
			require.ErrorContains(t, err, "a credentials file, which is never shown", mode)
		}
	}
	refused("content", "diff")
	require.NoError(t, os.Remove(filepath.Join(fx.dir, ".netrc")))
	refused("diff")
}

// TestLinePage: a page is the same however git's output is cut into writes,
// and a line without end is not held whole.
func TestLinePage(t *testing.T) {
	long := strings.Repeat("я", foldertools.MaxLineChars*10)
	text := "one\n\n" + long + "\nlast"
	for _, size := range []int{1, 7, len(text)} {
		page := linePage{skip: 1}
		for rest := text; rest != ""; {
			n := min(size, len(rest))
			_, err := page.Write([]byte(rest[:n]))
			require.NoError(t, err)
			assert.LessOrEqual(t, len(page.line), lineBytes)
			rest = rest[n:]
		}
		page.end()
		require.Len(t, page.lines, 3)
		assert.Empty(t, page.lines[0])
		assert.True(t, strings.HasSuffix(page.lines[1], "я…"))
		assert.LessOrEqual(t, utf8.RuneCountInString(page.lines[1]), foldertools.MaxLineChars+1)
		assert.Equal(t, "last", page.lines[2])
		assert.False(t, page.more)
	}
	var page linePage
	_, err := page.Write([]byte(strings.Repeat("x\n", fileLines)))
	require.NoError(t, err)
	assert.False(t, page.more)
	_, err = page.Write([]byte("x"))
	require.ErrorIs(t, err, errPageFull)
	assert.True(t, page.more)
	assert.Len(t, page.lines, fileLines)
}

func TestSessionFile_EscapeAndSecretRefused(t *testing.T) {
	fx := newWorkFx(t)
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "x"), []byte("outside"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(outside, "x"), filepath.Join(fx.dir, "link")))
	fx.write(".env", "TOKEN=x\n")
	for _, mode := range []string{"content", "diff"} {
		for _, path := range []string{"../x", "link", ".env", filepath.Join(outside, "x")} {
			out, err := fx.read("session_file", map[string]any{"session_id": fx.in, "path": path, "mode": mode})
			require.Error(t, err, "%s %s", mode, path)
			assert.Nil(t, out)
			assert.NotContains(t, err.Error(), "TOKEN")
		}
	}
}

func TestSessionFile_FolderGone(t *testing.T) {
	fx := newWorkFx(t)
	for _, folder := range []string{filepath.Join(fx.dir, "gone"), filepath.Join(fx.dir, "a.txt")} {
		exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, folder, fx.in)
		for _, mode := range []string{"content", "diff"} {
			fx.refused("session_file", map[string]any{"session_id": fx.in, "path": "a.txt", "mode": mode}, "the session's folder is gone")
		}
	}
}
