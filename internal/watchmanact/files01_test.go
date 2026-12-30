package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// TestFILES01_WatchmanRunnerErrorsCarryNoGitText: what git and gh print, and
// the paths they ran in, stay out of Error(), which the logs print; the
// owner's text (logredact.Full) keeps them.
func TestFILES01_WatchmanRunnerErrorsCarryNoGitText(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	const secret = "acme-secret-repo"
	broken := filepath.Join(root, secret)
	require.NoError(t, os.Mkdir(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("not a gitfile\n"), 0o600))
	gone := filepath.Join(root, "acme-secret-gone")

	check := func(name string, err error, secretText string) {
		t.Helper()
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), secretText, name)
		assert.NotContains(t, err.Error(), root, name)
		assert.Contains(t, logredact.Full(err), secretText, name)
	}

	_, err := GitRead(ctx, broken, "git", "rev-parse", "HEAD")
	check("GitRead", err, secret)
	_, err = GroupRun(ctx, broken, "git", "rev-parse", "HEAD")
	check("GroupRun", err, secret)
	_, err = runGit(ctx, broken, "rev-parse", "HEAD")
	check("runGit", err, secret)
	_, err = WorktreeRoot(ctx, broken)
	check("WorktreeRoot", err, secret)
	check("EnsureHooks", EnsureHooks(ctx, broken, t.TempDir()), secret)
	// A process that cannot start in a gone folder names no path.
	for name, run := range map[string]RunFunc{"ExecRun": ExecRun, "GitRead": GitRead, "GroupRun": GroupRun} {
		_, err = run(ctx, gone, "git", "rev-parse", "HEAD")
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "acme-secret-gone", name)
	}

	_, err = ReadGuardPR(ctx, func(context.Context, string, string, ...string) ([]byte, error) {
		return GroupRun(ctx, root, "sh", "-c", "echo 'GraphQL: acme-secret-branch' >&2; exit 1")
	}, db.GuardPR{Repo: "acme/web", Number: 7})
	check("ReadGuardPR", err, "acme-secret-branch")
}

// TestFILES01_WatchmanMergeLogsNoGhText: a failed merge call logs the class
// of gh's answer, not its words.
func TestFILES01_WatchmanMergeLogsNoGhText(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.mergeErr = errors.New("HTTP 502: acme-secret-repo")
	logged := captureLog(t)
	e.run()
	assert.Contains(t, logged.String(), "gh pr merge 7 failed")
	assert.NotContains(t, logged.String(), "acme-secret")
}

// TestFILES01_WatchmanRunnerErrorsKeepTheirType: the two views hide words, not
// what callers branch on.
func TestFILES01_WatchmanRunnerErrorsKeepTheirType(t *testing.T) {
	ctx := context.Background()
	broken := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("not a gitfile\n"), 0o600))
	late, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
	defer cancel()
	runs := map[string]func(context.Context) error{
		"ExecRun": func(ctx context.Context) error {
			_, err := ExecRun(ctx, broken, "git", "rev-parse", "HEAD")
			return err
		},
		"GitRead": func(ctx context.Context) error {
			_, err := GitRead(ctx, broken, "git", "rev-parse", "HEAD")
			return err
		},
		"GroupRun": func(ctx context.Context) error {
			_, err := GroupRun(ctx, broken, "git", "rev-parse", "HEAD")
			return err
		},
		"runGit": func(ctx context.Context) error {
			_, err := runGit(ctx, broken, "rev-parse", "HEAD")
			return err
		},
	}
	for name, run := range runs {
		var ee *exec.ExitError
		assert.ErrorAs(t, run(ctx), &ee, name)
		assert.ErrorIs(t, run(late), context.DeadlineExceeded, name)
	}
}

// secretFailure is a judge call's failure whose Error() fingerprints the text.
func secretFailure() error {
	return providers.WithFailure("claude", providers.InvalidOutput,
		logredact.Errorf("claude: unreadable reply: %s", logredact.Text("acme-secret-reply")))
}

// TestFILES01_WatchmanTellsTheAgentNoRawError: a judge call that keeps failing
// parks its item, and neither the answer nor the line the agent gets, nor the
// stored texts a later pass parks with, carry the error's raw text.
func TestFILES01_WatchmanTellsTheAgentNoRawError(t *testing.T) {
	const secret, safe = "acme-secret", "claude: unreadable reply"
	failing := func(context.Context, watchman.Item) (watchman.Decision, error) {
		return watchman.Decision{}, secretFailure()
	}
	// settle runs the item to its park and checks what is stored on the way.
	settle := func(t *testing.T, e *twinEnv, itemID int64) db.WatchmanItem {
		t.Helper()
		base := time.Now()
		for i := range MaxAttempts {
			e.twin.d.Clock = func() time.Time { return base.Add(time.Duration(i) * time.Hour) }
			e.run()
			it := e.item(itemID)
			assert.NotContains(t, it.Error, secret)
			assert.NotContains(t, it.ParkReason, secret)
			if it.State == "done" {
				break
			}
		}
		it := e.item(itemID)
		wantOutcome(t, it, OutcomeParked)
		assert.Contains(t, it.ParkReason, safe)
		return it
	}
	t.Run("a question's answer", func(t *testing.T) {
		e := newTwinEnv(t)
		e.decideFn = failing
		askID, itemID := e.question("Which store?")
		it := settle(t, e, itemID)
		e.wantParked(askID, itemID, safe)
		_, ans := e.askAnswer(askID)
		require.Len(t, ans.Answers, 1)
		assert.Equal(t, ParkedPrefix+it.ParkReason, ans.Answers[0].Other)
	})
	t.Run("a document review's line", func(t *testing.T) {
		e := newTwinEnv(t)
		e.decideFn = failing
		askID, itemID := e.reviewAsk(planDoc)
		e.specReview(askID, "done", "", specResult(t))
		it := settle(t, e, itemID)
		assert.Contains(t, strings.Join(e.lines(), "\n"), docParkLine(askID, it.ParkReason))
	})
	t.Run("a code review's line", func(t *testing.T) {
		e := newReviewEnv(t)
		e.decideFn = failing
		itemID := e.queueReview()
		it := settle(t, e.twinEnv, itemID)
		assert.Contains(t, strings.Join(e.lines(), "\n"), codeParkLine(it.ParkReason))
	})
}

// gitFailure is a real failure of git in a folder whose name is secret.
func gitFailure(t *testing.T, secret string) error {
	t.Helper()
	broken := filepath.Join(t.TempDir(), secret)
	require.NoError(t, os.Mkdir(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("not a gitfile\n"), 0o600))
	_, err := GitRead(context.Background(), broken, "git", "rev-parse", "HEAD")
	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)
	return err
}

// TestFILES01_WatchmanReasonKeepsGitWords: a stored reason has git's words and
// no other two-view error's, whichever wraps the other.
func TestFILES01_WatchmanReasonKeepsGitWords(t *testing.T) {
	git := gitFailure(t, "acme-git-folder")
	foreign := logredact.Errorf("provider said %s", logredact.Text("acme-secret-reply"))
	path := &fs.PathError{Op: "open", Path: "/planted-dir/planted-file", Err: fs.ErrNotExist}
	for name, tc := range map[string]struct {
		err  error
		want []string
	}{
		"git":                {git, []string{"acme-git-folder"}},
		"wrapped git":        {fmt.Errorf("reading: %w", git), []string{"reading: ", "acme-git-folder"}},
		"foreign":            {foreign, []string{"provider said ["}},
		"git and foreign":    {fmt.Errorf("%w; %w", git, foreign), []string{"acme-git-folder", "provider said ["}},
		"foreign inside git": {gitErrorf("in %s: %w", logredact.Text("acme-git-folder"), foreign), []string{"in acme-git-folder: provider said ["}},
		"git inside foreign": {logredact.Errorf("%s: %w", logredact.Text("acme-secret-reply"), git), []string{"acme-git-folder"}},
		"a file's path":      {fmt.Errorf("reading: %w", hidePaths(path)), []string{"open /planted-dir/planted-file"}},
	} {
		got := reasonText(tc.err)
		for _, w := range tc.want {
			assert.Contains(t, got, w, name)
		}
		assert.NotContains(t, got, "acme-secret", name)
	}
	assert.Empty(t, reasonText(nil))
}

// TestFILES01_WatchmanParkKeepsGitWords: a question parked on a git failure
// shows git's words on the owner's card and in the agent's answer; the log has
// none.
func TestFILES01_WatchmanParkKeepsGitWords(t *testing.T) {
	const words = "acme-git-folder"
	failure := gitFailure(t, words)
	e := newTwinEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return watchman.Decision{}, failure
	}
	askID, itemID := e.question("Which store?")
	logged := captureLog(t)
	base := time.Now()
	for i := range MaxAttempts {
		e.twin.d.Clock = func() time.Time { return base.Add(time.Duration(i) * time.Hour) }
		e.run()
		it := e.item(itemID)
		assert.Contains(t, it.Error+it.ParkReason, words)
	}
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	assert.Contains(t, it.ParkReason, words)
	e.wantParked(askID, itemID, words)
	assert.NotContains(t, logged.String(), words)
}

// TestFILES01_WatchmanFixParkReason: a merge item whose fix session has no
// place or does not start parks with git's words on its card, and with the
// safe view of any other two-view error; the log has neither.
func TestFILES01_WatchmanFixParkReason(t *testing.T) {
	const words = "acme-git-folder"
	foreign := logredact.Errorf("exit status 128: %s", logredact.Text("fatal: acme-secret-repo"))
	for name, broken := range map[string]func(e *fixStartEnv, err error){
		"no place":      func(e *fixStartEnv, err error) { e.gh.makeErr = err },
		"start failing": func(e *fixStartEnv, err error) { e.startErr = err },
	} {
		for kind, err := range map[string]error{"git": gitFailure(t, words), "foreign": foreign} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				e := newFixStartEnv(t)
				e.exec(`UPDATE terminal_sessions SET kind = 'gone-agent' WHERE id = ?`, e.session)
				broken(e, err)
				logged := captureLog(t)
				for range MaxAttempts {
					e.run()
					e.advance(StartRetryAfter)
				}
				e.advance(fixWaitMax)
				e.run()
				it := e.full(e.itemID)
				require.Equal(t, OutcomeParked, it.Outcome)
				assert.Contains(t, it.ParkReason, "exit status 128")
				assert.Equal(t, kind == "git", strings.Contains(it.ParkReason, words), it.ParkReason)
				assert.NotContains(t, it.ParkReason, "acme-secret")
				assert.Contains(t, logged.String(), "exit status 128", "the failure is logged")
				assert.NotContains(t, logged.String(), "acme-")
			})
		}
	}
}

// TestFILES01_WatchmanGuardErrorsCarryNoPath: the wait for a lock and the
// refusal of a repository name a local path only for the owner.
func TestFILES01_WatchmanGuardErrorsCarryNoPath(t *testing.T) {
	r := newArmingRig(t)
	require.NoError(t, r.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: r.session, ArmedAt: time.Now(), ArmedBy: "cli"}))
	hooksLock := filepath.Join(r.ws, "watchman", "hooks.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(hooksLock), 0o755))
	var unlocks []func()
	for _, path := range []string{SidecarPath(r.ws) + ".lock", hooksLock} {
		unlock, err := fsutil.LockFile(context.Background(), path)
		require.NoError(t, err)
		unlocks = append(unlocks, unlock)
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := RefreshSidecar(stopped, r.ws, r.d)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), r.ws)
	assert.Contains(t, logredact.Full(err), r.ws)
	_, err = lockHooks(stopped, r.ws)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), r.ws)
	assert.Contains(t, logredact.Full(err), hooksLock)

	logged := captureLog(t)
	restoreHooks(stopped, r.ws, r.d, map[string]bool{r.work: true})
	ensureArmedHooks(stopped, r.ws, r.d, &watchmangoal.SyncResult{})
	assert.Contains(t, logged.String(), "the git hooks were not restored")
	assert.Contains(t, logged.String(), "were not installed")
	assert.NotContains(t, logged.String(), r.ws)
	for _, unlock := range unlocks {
		unlock()
	}

	_, err = runGit(context.Background(), r.work, "config", "core.worktree", r.work)
	require.NoError(t, err)
	err = GuardFolder(context.Background(), r.ws, r.d, r.work)
	var unsupported *GuardUnsupportedError
	require.ErrorAs(t, err, &unsupported)
	assert.NotContains(t, err.Error(), unsupported.Repo)
	assert.Contains(t, logredact.Full(err), unsupported.Repo)
}

// TestFILES01_WatchmanHooksRecordShowsTheOwner: an unreadable record of a
// worktree's previous hooks names its file and why for the owner only.
func TestFILES01_WatchmanHooksRecordShowsTheOwner(t *testing.T) {
	ctx := context.Background()
	r := newArmingRig(t)
	require.NoError(t, EnsureHooks(ctx, r.work, r.ws))
	top, err := WorktreeRoot(ctx, r.work)
	require.NoError(t, err)
	rec, err := filepath.Glob(filepath.Join(r.ws, "watchman", "hooks-prev", "*"))
	require.NoError(t, err)
	require.Len(t, rec, 1)
	require.NoError(t, os.WriteFile(rec[0], []byte("{}"), 0o600))
	err = restoreHooksLocked(ctx, top, r.ws)
	require.ErrorIs(t, err, ErrHooksRecordUnreadable)
	assert.NotContains(t, err.Error(), rec[0])
	assert.Contains(t, logredact.Full(err), rec[0])
}
