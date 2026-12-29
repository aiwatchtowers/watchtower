package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
// measured from its cut, not with the feature's own commits; a base that is
// gone, or is older than the merge-base with main, changes nothing.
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
		assert.Equal(t, want, fx.work().Commits, base)
	}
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
	fx.refused("session_file", map[string]any{"session_id": fx.in, "path": "none.txt", "mode": "diff"}, "no such file in the folder")
}

// ghAnswer is a RunGh that answers one PR and records the folder and branch
// it was asked for.
func ghAnswer(asked *[]string) func(context.Context, string, string, ...string) ([]byte, error) {
	return func(_ context.Context, dir, _ string, args ...string) ([]byte, error) {
		*asked = append(*asked, dir, args[2])
		return []byte(`{"number":7,"state":"OPEN","reviewDecision":"CHANGES_REQUESTED",
			"statusCheckRollup":[{"__typename":"StatusContext","context":"lint","state":"FAILURE"}],
			"comments":[{"author":{"login":"colleague"},"body":"rename it","createdAt":"2026-12-01T10:00:00Z"}]}`), nil
	}
}

func TestSessionWork_FolderGone(t *testing.T) {
	fx := newWorkFx(t)
	home := t.TempDir()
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
}

func TestSessionWork_GitKilledAtLimit(t *testing.T) {
	fx := newWorkFx(t)
	tmp := t.TempDir()
	fifo, stub := filepath.Join(tmp, "pid"), filepath.Join(tmp, "git")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\nsleep 1000000 & echo \"$$ $!\" > '"+fifo+"'; wait\n"), 0o700))
	done := make(chan struct{})
	var asked []time.Duration
	fx.deps.git, fx.deps.GitLimit, fx.deps.limit = stub, 3*time.Second, limitAfter(done, &asked)

	result := make(chan error, 1)
	go func() {
		_, err := fx.read("session_work", map[string]any{"session_id": fx.in})
		result <- err
	}()
	raw, err := os.ReadFile(fifo) // opens once the stub does, ends at its close
	require.NoError(t, err)
	pids := strings.Fields(string(raw))
	require.Len(t, pids, 2)
	group, err := strconv.Atoi(pids[0])
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
	child, err := strconv.Atoi(pids[1])
	require.NoError(t, err)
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
