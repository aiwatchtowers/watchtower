package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/gitbin"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionstart"
	"watchtower/internal/workbenchgit"
)

// cleanupFixture is a workbench bound to a repository on main, pushed to a
// bare "origin" (origin/HEAD set), and one claude session of it that
// started an hour ago. The process scan is faked empty and LaunchServices
// is off; git, the database and sizes are real.
type cleanupFixture struct {
	t        *testing.T
	database *db.DB
	base     string
	repo     string
	wb       int64
	session  int64
	git      string
	// results replaces the result store when set.
	results sessioncleanup.ResultStore
}

type noCleanupProcs struct{}

func (noCleanupProcs) Scan(context.Context) ([]sessioncleanup.Proc, error)    { return nil, nil }
func (noCleanupProcs) Terminate(sessioncleanup.Proc, ...syscall.Signal) error { return nil }

type failingCleanupResults struct{}

func (failingCleanupResults) SaveCleanupResult(context.Context, int64, string, string) error {
	return errors.New("database is locked")
}

// mtimeBirth stands in for the filesystem birth time (darwin-only) with the
// mtime of the admin dir's commondir file, which `git worktree add` writes
// once and nothing rewrites. Not the admin dir's own mtime: every file git
// later writes there (index, logs/HEAD, ORIG_HEAD, ...) moves it, so it
// trails the worktree's real birth (#684).
func mtimeBirth(adminDir string) (time.Time, bool) {
	fi, err := os.Stat(filepath.Join(adminDir, "commondir"))
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func newCleanupFixture(t *testing.T) *cleanupFixture {
	t.Helper()
	bin, ok := gitbin.Locate()
	if !ok {
		t.Skip("git is not available")
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		t.Setenv(k, v)
	}
	unsetTerminalSessionEnv(t)
	f := &cleanupFixture{t: t, database: writeActionsConfig(t), git: bin}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	// The cleanup reads Claude Code's subagent records (auto cleanup spec
	// 2026-11-10 §2a) where the session feed does (agentsClaudeDir): an
	// empty projects directory of the fixture's own, never the developer's,
	// and never a missing one (that is a note).
	claudeDir := filepath.Join(base, "claude-home")
	require.NoError(t, os.MkdirAll(filepath.Join(claudeDir, "projects"), 0o755))
	prevClaudeDir := agentsClaudeDir
	agentsClaudeDir = func() string { return claudeDir }
	t.Cleanup(func() { agentsClaudeDir = prevClaudeDir })
	f.base, f.repo = base, filepath.Join(base, "repo")
	f.gitIn(base, "init", "-q", "--bare", "-b", "main", "remote.git")
	f.gitIn(base, "init", "-q", "-b", "main", "repo")
	f.commit(f.repo, "README.md")
	f.gitIn(f.repo, "remote", "add", "origin", filepath.Join(base, "remote.git"))
	f.gitIn(f.repo, "push", "-q", "-u", "origin", "main")
	f.gitIn(f.repo, "remote", "set-head", "origin", "main")
	f.wb, err = f.database.CreateWorkbench("acme", f.repo)
	require.NoError(t, err)
	f.session = f.addSession(f.wb)
	orig := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := orig(d)
		deps.Procs, deps.LS, deps.WorktreeBirth = noCleanupProcs{}, nil, mtimeBirth
		if f.results != nil {
			deps.Results = f.results
		}
		return deps
	}
	t.Cleanup(func() { cleanupDeps = orig })
	return f
}

// addSession adds a claude session of workbench wb that started an hour
// ago, before anything the test creates.
func (f *cleanupFixture) addSession(wb int64) int64 {
	f.t.Helper()
	start := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	res, err := f.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, created_at)
		VALUES (?, 'claude', 'cleanup test', ?, ?, ?)`, wb, f.repo, "c-"+start+strconv.FormatInt(wb, 10), start)
	require.NoError(f.t, err)
	id, err := res.LastInsertId()
	require.NoError(f.t, err)
	return id
}

func (f *cleanupFixture) gitIn(dir string, args ...string) {
	f.t.Helper()
	c := exec.Command(f.git, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	require.NoError(f.t, err, "git %v: %s", args, out)
}

func (f *cleanupFixture) commit(dir, name string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(dir, name), []byte("work\n"), 0o644))
	f.gitIn(dir, "add", name)
	f.gitIn(dir, "commit", "-q", "-m", "change "+name)
}

// pushedWorktree adds a worktree on a new branch carrying one pushed
// commit, recorded in the session's ledger: nothing in it is at risk.
func (f *cleanupFixture) pushedWorktree(name, branch string) string {
	f.t.Helper()
	root := filepath.Join(f.base, name)
	f.gitIn(f.repo, "worktree", "add", "-q", "-b", branch, root, "main")
	f.commit(root, name+".txt")
	f.gitIn(root, "push", "-q", "origin", branch)
	_, err := f.database.RecordSessionWorktree(context.Background(), nil, f.session, root, branch,
		db.AgentStateStamp(time.Now()))
	require.NoError(f.t, err)
	return root
}

// unsetTerminalSessionEnv removes $WATCHTOWER_TERMINAL_SESSION_ID for the
// test: only an absent variable means "no caller" (an empty one is refused).
// t.Setenv registers the restore of the original value.
func unsetTerminalSessionEnv(t *testing.T) {
	t.Helper()
	t.Setenv(terminalSessionEnv, "")
	require.NoError(t, os.Unsetenv(terminalSessionEnv))
}

func (f *cleanupFixture) sessionArg() string { return strconv.FormatInt(f.session, 10) }

func runCleanupCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, errOut, err := runWorkbench(t, append([]string{"cleanup"}, args...)...)
	return out + errOut, err
}

func decodeCleanup(t *testing.T, out string) sessioncleanup.Result {
	t.Helper()
	var res sessioncleanup.Result
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	return res
}

func cleanupItem(t *testing.T, res sessioncleanup.Result, key string) sessioncleanup.Item {
	t.Helper()
	for _, it := range res.Items {
		if it.Key == key {
			return it
		}
	}
	t.Fatalf("no item %s in %+v", key, res.Items)
	return sessioncleanup.Item{}
}

func requireExitCode(t *testing.T, err error, code int) {
	t.Helper()
	var ec *exitCodeError
	require.ErrorAs(t, err, &ec)
	assert.Equal(t, code, ec.code, "%v", err)
}

func (f *cleanupFixture) storedResult() sql.NullString {
	f.t.Helper()
	var stored sql.NullString
	require.NoError(f.t, f.database.QueryRow(`SELECT cleanup_result FROM terminal_sessions WHERE id = ?`, f.session).Scan(&stored))
	return stored
}

func TestCleanupCmd_PlanIsDefaultAndJSONShape(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--json")
	require.NoError(t, err, out)

	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	for _, k := range []string{"session_id", "workbench_id", "mode", "sweep", "items", "removed_bytes",
		"removed_bytes_known", "summary", "result_saved", "result_error"} {
		assert.Contains(t, raw, k)
	}
	items, ok := raw["items"].([]any)
	require.True(t, ok, "items is an array: %s", out)
	require.NotEmpty(t, items)
	for _, k := range []string{"key", "kind", "name", "branch", "bytes", "bytes_known", "action", "reason",
		"detail", "done", "error"} {
		assert.Contains(t, items[0], k)
	}

	res := decodeCleanup(t, out)
	assert.Equal(t, sessioncleanup.ModePlan, res.Mode)
	assert.Equal(t, f.session, res.SessionID)
	assert.Equal(t, f.wb, res.WorkbenchID)
	assert.False(t, res.Sweep)
	assert.True(t, res.RemovedBytesKnown)
	assert.False(t, res.ResultSaved)
	wt := cleanupItem(t, res, "worktree:"+root)
	assert.Equal(t, sessioncleanup.ActionRemove, wt.Action, "%+v", wt)
	assert.False(t, wt.Done)
	assert.Equal(t, sessioncleanup.ActionRemove, cleanupItem(t, res, "branch:feat/x").Action)
	assert.Contains(t, res.Summary, "to remove")
	// A plan writes nothing.
	assert.DirExists(t, root)
	assert.False(t, f.storedResult().Valid)
}

func TestCleanupJSON_EmptyPlanHasEmptyItems(t *testing.T) {
	f := newCleanupFixture(t)

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"items": []`)
	assert.NotContains(t, out, `"items": null`)
	res := decodeCleanup(t, out)
	assert.Equal(t, "nothing to clean up", res.Summary)
}

func TestCleanupCmd_SessionFromEnv(t *testing.T) {
	f := newCleanupFixture(t)
	t.Setenv(terminalSessionEnv, f.sessionArg())

	out, err := runCleanupCmd(t, "--json")
	require.NoError(t, err, out)
	res := decodeCleanup(t, out)
	assert.Equal(t, f.session, res.SessionID)
	assert.Equal(t, f.wb, res.WorkbenchID)
}

// Every refused invocation is exit 2 and does nothing.
func TestCleanupCmd_NoSessionIsUsageError(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	wb := strconv.FormatInt(f.wb, 10)
	// env "" = the variable is absent.
	cases := []struct {
		name string
		env  string
		args []string
	}{
		{"no session", "", []string{"--apply"}},
		{"env not an id", "abc", []string{"--apply"}},
		{"env whitespace", "  ", []string{"--session", f.sessionArg(), "--apply"}},
		{"sweep without workbench", "", []string{"--sweep"}},
		{"sweep with session", "", []string{"--sweep", "--workbench", wb, "--session", f.sessionArg()}},
		{"sweep apply without items", "", []string{"--sweep", "--workbench", wb, "--apply"}},
		{"sweep with declared worktree", "", []string{"--sweep", "--workbench", wb, "--worktree", root}},
		{"item without apply", "", []string{"--session", f.sessionArg(), "--item", "worktree:" + root}},
		{"unknown session", "", []string{"--session", "999999", "--apply"}},
		{"unknown workbench", "", []string{"--sweep", "--workbench", "999999"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.env == "" {
				unsetTerminalSessionEnv(t)
			} else {
				t.Setenv(terminalSessionEnv, c.env)
			}
			out, err := runCleanupCmd(t, c.args...)
			requireExitCode(t, err, 2)
			assert.Empty(t, out)
		})
	}
	assert.DirExists(t, root)
	assert.False(t, f.storedResult().Valid)
}

func TestCleanupCmd_SessionOfAnotherWorkbenchRefused(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	otherFolder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	other, err := f.database.CreateWorkbench("other", otherFolder)
	require.NoError(t, err)

	_, err = runCleanupCmd(t, "--session", f.sessionArg(), "--workbench", strconv.FormatInt(other, 10), "--apply")
	requireExitCode(t, err, 2)
	assert.Contains(t, err.Error(), "belongs to workbench")
	assert.DirExists(t, root)
	assert.False(t, f.storedResult().Valid)
}

func TestCleanupCmd_ApplySavesTheResult(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--workbench", strconv.FormatInt(f.wb, 10),
		"--apply", "--json")
	require.NoError(t, err, out)
	res := decodeCleanup(t, out)
	assert.Equal(t, sessioncleanup.ModeApply, res.Mode)
	assert.True(t, cleanupItem(t, res, "worktree:"+root).Done, out)
	assert.True(t, cleanupItem(t, res, "branch:feat/x").Done, out)
	assert.NoDirExists(t, root)
	assert.True(t, res.ResultSaved, res.ResultError)
	assert.Empty(t, res.ResultError)

	stored := f.storedResult()
	require.True(t, stored.Valid)
	saved := decodeCleanup(t, stored.String)
	assert.Equal(t, sessioncleanup.ModeApply, saved.Mode)
	assert.True(t, saved.ResultSaved)
	assert.Len(t, saved.Items, len(res.Items))
}

// A failed write of cleanup_result does not fail the command: the removal
// happened, and the envelope says the result was not saved.
func TestCleanupCmd_ResultSaveFailureIsReportedNotFatal(t *testing.T) {
	f := newCleanupFixture(t)
	f.results = failingCleanupResults{}
	root := f.pushedWorktree("wt", "feat/x")

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--json")
	require.NoError(t, err, out)
	res := decodeCleanup(t, out)
	assert.True(t, cleanupItem(t, res, "worktree:"+root).Done)
	assert.False(t, res.ResultSaved)
	assert.Contains(t, res.ResultError, "database is locked")

	text, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply")
	require.NoError(t, err, text)
	assert.Contains(t, text, "result not saved: database is locked")
}

func TestCleanupCmd_TextModePrintsSummaryAndReasons(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	require.NoError(t, os.WriteFile(filepath.Join(root, "draft.txt"), []byte("unsaved\n"), 0o644))

	out, err := runCleanupCmd(t, "--session", f.sessionArg())
	require.NoError(t, err, out)
	assert.Contains(t, out, "Cleanup plan: session "+f.sessionArg())
	assert.Contains(t, out, "keep    worktree wt [feat/x]")
	assert.Contains(t, out, "— uncommitted changes")
	assert.Contains(t, out, "kept 1 worktree")
	assert.NotContains(t, out, "result")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(out), sessioncleanup.Summarize(f.planItems(t))), out)
}

// planItems is the session's plan as JSON reports it.
func (f *cleanupFixture) planItems(t *testing.T) []sessioncleanup.Item {
	t.Helper()
	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--json")
	require.NoError(t, err, out)
	return decodeCleanup(t, out).Items
}

// Inside an agent's terminal session ($WATCHTOWER_TERMINAL_SESSION_ID, where
// the auto-approved allow rule applies) the command acts only on that
// session: another session is refused, exit 2, nothing done.
func TestProj18_CallerSessionCannotCleanAnotherSession(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	caller := f.addSession(f.wb)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(caller, 10))

	for _, args := range [][]string{
		{"--session", f.sessionArg(), "--apply"},
		{"--session", f.sessionArg(), "--apply", "--item", "worktree:" + root},
		{"--session", f.sessionArg()},
	} {
		out, err := runCleanupCmd(t, args...)
		requireExitCode(t, err, 2)
		assert.Empty(t, out)
		assert.Contains(t, err.Error(), "only that session")
	}
	assert.DirExists(t, root)
	f.requireBranch("feat/x")
	assert.False(t, f.storedResult().Valid)
}

// A sweep from inside a terminal session is refused: sweeps are the
// Desktop's.
func TestProj18_CallerSessionCannotSweep(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	t.Setenv(terminalSessionEnv, f.sessionArg())
	wb := strconv.FormatInt(f.wb, 10)

	for _, args := range [][]string{
		{"--sweep", "--workbench", wb},
		{"--sweep", "--workbench", wb, "--apply", "--item", "worktree:" + root},
	} {
		out, err := runCleanupCmd(t, args...)
		requireExitCode(t, err, 2)
		assert.Empty(t, out)
		assert.Contains(t, err.Error(), "sweep is refused")
	}
	assert.DirExists(t, root)
	f.requireBranch("feat/x")
}

// From inside a terminal session, --workbench must be that session's.
func TestProj18_CallerSessionCannotNameAnotherWorkbench(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	otherFolder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	other, err := f.database.CreateWorkbench("other", otherFolder)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, f.sessionArg())

	out, err := runCleanupCmd(t, "--workbench", strconv.FormatInt(other, 10), "--apply")
	requireExitCode(t, err, 2)
	assert.Empty(t, out)
	assert.Contains(t, err.Error(), "belongs to workbench")
	assert.DirExists(t, root)
	f.requireBranch("feat/x")
	assert.False(t, f.storedResult().Valid)
}

// A caller session variable that is present but empty or blank fails
// closed: it is never read as "no caller", so the guards above cannot be
// lifted by clearing it. Exit 2, nothing done.
func TestProj18_CallerSessionEmptyVariableIsRefused(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	wb := strconv.FormatInt(f.wb, 10)

	for _, env := range []string{"", " ", "\t"} {
		t.Setenv(terminalSessionEnv, env)
		for _, args := range [][]string{
			{"--session", f.sessionArg(), "--apply"},
			{"--sweep", "--workbench", wb, "--apply", "--item", "worktree:" + root},
		} {
			out, err := runCleanupCmd(t, args...)
			requireExitCode(t, err, 2)
			assert.Empty(t, out)
			assert.Contains(t, err.Error(), "is set but is not a terminal session id")
		}
	}
	assert.DirExists(t, root)
	f.requireBranch("feat/x")
	assert.False(t, f.storedResult().Valid)
}

// A database without the 00111 cleanup schema, or without the 00235
// worktree cleanup settings the cleanup reads (#2987), is refused before
// any git work: exit 1, nothing removed or saved.
func TestCleanupCmd_DatabaseWithoutCleanupSchemaIsExit1(t *testing.T) {
	for _, tc := range []struct{ drop, want string }{
		{`DROP TABLE terminal_session_worktrees`, "predates session cleanup"},
		{`DROP TABLE workbench_cache_folders`, "migration 00235): open the Watchtower app to upgrade it"},
		{`ALTER TABLE projects DROP COLUMN worktree_cleanup`, "migration 00235): open the Watchtower app to upgrade it"},
	} {
		t.Run(tc.drop, func(t *testing.T) {
			f := newCleanupFixture(t)
			root := f.pushedWorktree("wt", "feat/x")
			_, err := f.database.Exec(tc.drop)
			require.NoError(t, err)

			for _, args := range [][]string{{"--session", f.sessionArg()}, {"--session", f.sessionArg(), "--apply", "--json"}} {
				out, err := runCleanupCmd(t, args...)
				requireNotUsage(t, err)
				assert.Contains(t, err.Error(), tc.want)
				assert.Empty(t, out)
			}
			assert.DirExists(t, root)
			f.requireBranch("feat/x")
			assert.False(t, f.storedResult().Valid)
		})
	}
}

func (f *cleanupFixture) requireBranch(name string) {
	f.t.Helper()
	f.gitIn(f.repo, "rev-parse", "--verify", "-q", "refs/heads/"+name)
}

// The error of a refused id names the session once.
func TestCleanupCmd_UnknownSessionMessageNamesItOnce(t *testing.T) {
	newCleanupFixture(t)
	_, err := runCleanupCmd(t, "--session", "999999")
	requireExitCode(t, err, 2)
	assert.Equal(t, 1, strings.Count(err.Error(), "999999"), err.Error())
	assert.NotContains(t, err.Error(), "session 999999: terminal session 999999")
}

// The command never creates the database: a missing file is exit 1 and
// leaves no file behind, for a plan and for --apply alike.
func TestCleanupCmd_MissingDatabaseIsExit1AndCreatesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	unsetTerminalSessionEnv(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\n"), 0o600))
	original := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = original })
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)

	for _, args := range [][]string{{"--session", "1"}, {"--session", "1", "--apply"}} {
		_, err := runCleanupCmd(t, args...)
		require.Error(t, err)
		var ec *exitCodeError
		assert.False(t, errors.As(err, &ec), "not a usage error: %v", err)
		assert.NoFileExists(t, cfg.DBPath())
	}
}

// A workbench folder outside a git repository cannot be planned: exit 1,
// nothing removed or saved.
func TestCleanupCmd_WorkbenchNotAGitRepoIsExit1(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	plain, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = f.database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, plain, f.wb)
	require.NoError(t, err)

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--json")
	requireNotUsage(t, err)
	assert.Contains(t, err.Error(), "not in a git repository")
	assert.Empty(t, out)
	assert.DirExists(t, root)
	f.requireBranch("feat/x")
	assert.False(t, f.storedResult().Valid)
}

// A session start that does not parse is never read as zero: exit 1,
// nothing removed or saved.
func TestCleanupCmd_UnparsableSessionStartIsExit1(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	_, err := f.database.Exec(`UPDATE terminal_sessions SET created_at = 'yesterday' WHERE id = ?`, f.session)
	require.NoError(t, err)

	for _, args := range [][]string{{"--session", f.sessionArg()}, {"--session", f.sessionArg(), "--apply"}} {
		out, err := runCleanupCmd(t, args...)
		requireNotUsage(t, err)
		assert.Contains(t, err.Error(), "created_at")
		assert.Empty(t, out)
	}
	assert.DirExists(t, root)
	f.requireBranch("feat/x")
	assert.False(t, f.storedResult().Valid)
}

func requireNotUsage(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var ec *exitCodeError
	assert.False(t, errors.As(err, &ec), "exit 1, not a usage error: %v", err)
}

// --apply --item removes only the named key; the other eligible items are
// not_selected and stay.
func TestCleanupCmd_ApplyItemRemovesOnlyTheNamedKey(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	other := f.pushedWorktree("wt2", "feat/y")

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--item", "worktree:"+root, "--json")
	require.NoError(t, err, out)
	res := decodeCleanup(t, out)
	assert.True(t, cleanupItem(t, res, "worktree:"+root).Done, out)
	assert.NoDirExists(t, root)
	for _, key := range []string{"worktree:" + other, "branch:feat/y", "branch:feat/x"} {
		it := cleanupItem(t, res, key)
		assert.False(t, it.Done, "%+v", it)
		assert.Equal(t, sessioncleanup.ReasonNotSelected, it.Reason, "%+v", it)
	}
	assert.DirExists(t, other)
	f.requireBranch("feat/x")
	f.requireBranch("feat/y")
	assert.True(t, f.storedResult().Valid)
}

// The Desktop's sweep (no session variable) applies the named items only.
func TestCleanupCmd_SweepApplyItemRemovesTheNamedWorktree(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	other := f.pushedWorktree("wt2", "feat/y")
	// A finished session's work is not session_recent.
	_, err := f.database.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), f.session)
	require.NoError(t, err)

	out, err := runCleanupCmd(t, "--workbench", strconv.FormatInt(f.wb, 10), "--sweep", "--apply",
		"--item", "worktree:"+root, "--json")
	require.NoError(t, err, out)
	res := decodeCleanup(t, out)
	assert.True(t, res.Sweep)
	assert.Equal(t, sessioncleanup.ModeApply, res.Mode)
	assert.True(t, cleanupItem(t, res, "worktree:"+root).Done, out)
	assert.NoDirExists(t, root)
	assert.DirExists(t, other)
	f.requireBranch("feat/y")
	assert.False(t, f.storedResult().Valid, "a sweep saves no session result")
}

// placedSession adds a worktree under the repository's .claude/worktrees on
// wt/<slug>, its branch carrying one pushed commit, then a session row
// placed in it — the order the Desktop uses (worktree first, row after).
// The row's created_at is the insert time (placedSessionAt with a zero
// rowAt), taken once the worktree exists.
func (f *cleanupFixture) placedSession(slug string) string {
	f.t.Helper()
	return f.placedSessionAt(slug, time.Time{})
}

// placedSessionAt is placedSession with the row's created_at given; zero is
// the moment of the insert, after the worktree exists. Taking "now" before
// the git commands instead let the worktree be born in the next second, past
// the row's created_at+1s, so it was no longer the row's by record (#684).
func (f *cleanupFixture) placedSessionAt(slug string, rowAt time.Time) string {
	f.t.Helper()
	root := filepath.Join(f.repo, ".claude", "worktrees", slug)
	f.gitIn(f.repo, "worktree", "add", "-q", "-b", "wt/"+slug, root, "main")
	f.commit(root, slug+".txt")
	f.gitIn(root, "push", "-q", "origin", "wt/"+slug)
	if rowAt.IsZero() {
		rowAt = time.Now()
	}
	_, err := f.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, created_at, worktree_branch, worktree_base)
		VALUES (?, 'claude', 'placed', ?, ?, ?, ?, 'abc')`, f.wb, root, "p-"+slug,
		rowAt.UTC().Format(time.RFC3339), "wt/"+slug)
	require.NoError(f.t, err)
	return root
}

func TestWorkbenchDelete_CleansPlacedWorktreesKeepsDirtyOnes(t *testing.T) {
	f := newCleanupFixture(t)
	prevRun, prevExe := workbenchCommandRunner, workbenchExecutable
	workbenchCommandRunner = func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }
	workbenchExecutable = func() (string, error) { return "/usr/local/bin/watchtower", nil }
	prevRemove := workbenchRemoveInstall
	workbenchRemoveInstall = func(context.Context, *config.Config, *db.Workbench) error { return nil }
	t.Cleanup(func() {
		workbenchCommandRunner, workbenchExecutable, workbenchRemoveInstall = prevRun, prevExe, prevRemove
	})
	clean := f.placedSession("c")
	dirty := f.placedSession("d")
	require.NoError(t, os.WriteFile(filepath.Join(dirty, "README.md"), []byte("edited\n"), 0o644))
	// The rows' own folders (the agent's config) go after the delete; a
	// running one's stays (sessionDirRuns).
	var dbFile string
	require.NoError(t, f.database.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&dbFile))
	rows, err := f.database.Query(`SELECT id FROM terminal_sessions WHERE project_id = ? AND agent_session_id LIKE 'p-%' ORDER BY id`, f.wb)
	require.NoError(t, err)
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	require.Len(t, ids, 2)
	sessionFolder := func(id int64) string {
		return filepath.Join(filepath.Dir(dbFile), "sessions", strconv.FormatInt(id, 10))
	}
	for _, id := range ids {
		require.NoError(t, os.MkdirAll(filepath.Join(sessionFolder(id), "opencode"), 0o700))
	}
	prevRuns := sessionDirRuns
	sessionDirRuns = func(*config.Config, *db.DB) sessionstart.LiveRows {
		return func(context.Context) (map[int64]time.Time, error) { return map[int64]time.Time{ids[1]: {}}, nil }
	}
	t.Cleanup(func() { sessionDirRuns = prevRuns })

	out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
	require.NoError(t, err, out)
	assert.NoDirExists(t, sessionFolder(ids[0]))
	assert.DirExists(t, sessionFolder(ids[1]), "its launch still runs")
	var res struct {
		KeptWorktrees []string `json:"kept_worktrees"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.NoDirExists(t, clean)
	assert.DirExists(t, dirty)
	assert.Equal(t, []string{dirty}, res.KeptWorktrees)
	f.gitIn(f.repo, "rev-parse", "--verify", "-q", "refs/heads/wt/d") // a kept worktree keeps its branch
	_, err = f.database.GetWorkbench(f.wb)
	assert.ErrorIs(t, err, db.ErrWorkbenchNotFound)
}

// A session host whose runs cannot be read in time (the cleanup's bound ran
// out) leaves the sessions' folders to the daemon's sweep; the delete still
// finishes and prints its JSON.
func TestWorkbenchDelete_UnknownRunsKeepTheSessionFolders(t *testing.T) {
	f := newCleanupFixture(t)
	prevRun, prevExe := workbenchCommandRunner, workbenchExecutable
	workbenchCommandRunner = func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }
	workbenchExecutable = func() (string, error) { return "/usr/local/bin/watchtower", nil }
	prevRemove := workbenchRemoveInstall
	workbenchRemoveInstall = func(context.Context, *config.Config, *db.Workbench) error { return nil }
	t.Cleanup(func() {
		workbenchCommandRunner, workbenchExecutable, workbenchRemoveInstall = prevRun, prevExe, prevRemove
	})
	f.placedSession("c")
	var dbFile string
	require.NoError(t, f.database.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&dbFile))
	var id int64
	require.NoError(t, f.database.QueryRow(`SELECT id FROM terminal_sessions WHERE project_id = ?`, f.wb).Scan(&id))
	folder := filepath.Join(filepath.Dir(dbFile), "sessions", strconv.FormatInt(id, 10))
	require.NoError(t, os.MkdirAll(filepath.Join(folder, "opencode"), 0o700))
	prevRuns := sessionDirRuns
	sessionDirRuns = func(*config.Config, *db.DB) sessionstart.LiveRows {
		return func(context.Context) (map[int64]time.Time, error) { return nil, context.DeadlineExceeded }
	}
	t.Cleanup(func() { sessionDirRuns = prevRuns })

	out, stderr, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
	require.NoError(t, err, out)
	var res struct {
		Deleted bool `json:"deleted"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.True(t, res.Deleted)
	assert.DirExists(t, folder, "liveness unknown: the daemon's sweep takes it")
	assert.Contains(t, stderr, "removing the workbench's session folders failed")
}

// A placed row whose worktree the plan does not list (it was born long after
// the row, so it is not the row's by record) is on disk: it is kept, not
// reported as removed.
func TestWorkbenchDelete_KeepsAWorktreeThePlanDoesNotList(t *testing.T) {
	f := newCleanupFixture(t)
	prevRun, prevExe := workbenchCommandRunner, workbenchExecutable
	var calls []string
	workbenchCommandRunner = func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		calls = append(calls, dir+" :: "+name+" "+strings.Join(args, " "))
		return nil, nil
	}
	workbenchExecutable = func() (string, error) { return "/usr/local/bin/watchtower", nil }
	prevRemove := workbenchRemoveInstall
	workbenchRemoveInstall = func(context.Context, *config.Config, *db.Workbench) error { return nil }
	t.Cleanup(func() {
		workbenchCommandRunner, workbenchExecutable, workbenchRemoveInstall = prevRun, prevExe, prevRemove
	})
	root := f.placedSessionAt("late", time.Now().Add(-time.Hour))

	out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
	require.NoError(t, err, out)
	var res struct {
		KeptWorktrees []string `json:"kept_worktrees"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.DirExists(t, root)
	assert.Equal(t, []string{root}, res.KeptWorktrees)
	// Its files stay, but its local MCP entry points at the deleted
	// workbench, so it is unregistered.
	assert.Contains(t, strings.Join(calls, "\n"), root+" :: claude mcp remove --scope local watchtower-workbench",
		"a kept worktree's MCP entry is unregistered")
}

// appLS lists one fixed bundle per worktree and has no stale entries.
type appLS struct{}

func (appLS) Bundles(root string) []string             { return []string{filepath.Join(root, "Build", "App.app")} }
func (appLS) Unregister(context.Context, string) error { return nil }
func (appLS) Register(context.Context, string) error   { return nil }
func (appLS) Stale(context.Context, string) ([]string, error) {
	return nil, nil
}

// The cleanup reads the subagent records where the session feed does
// (agentsClaudeDir); a relative directory (the home directory unknown) is
// no projects directory, never one read against the working directory.
func TestCleanupDeps_ClaudeProjectsFollowsTheSessionFeed(t *testing.T) {
	prev := agentsClaudeDir
	t.Cleanup(func() { agentsClaudeDir = prev })
	agentsClaudeDir = func() string { return "/home/acme/.claude" }
	assert.Equal(t, "/home/acme/.claude/projects", cleanupDeps(nil).ClaudeProjects())
	agentsClaudeDir = func() string { return ".claude" }
	assert.Equal(t, "", cleanupDeps(nil).ClaudeProjects())
}

func TestCleanupCmd_JSONItemKeys(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	_, err := f.database.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), f.session)
	require.NoError(t, err)
	prev := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := prev(d)
		deps.LS = appLS{}
		return deps
	}
	t.Cleanup(func() { cleanupDeps = prev })

	out, err := runCleanupCmd(t, "--workbench", strconv.FormatInt(f.wb, 10), "--sweep", "--json")
	require.NoError(t, err, out)
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	keysOf := func(key string) []string {
		for _, it := range raw.Items {
			if it["key"] == key {
				ks := make([]string, 0, len(it))
				for k := range it {
					ks = append(ks, k)
				}
				sort.Strings(ks)
				return ks
			}
		}
		t.Fatalf("no item %s in %s", key, out)
		return nil
	}
	base := []string{"key", "kind", "name", "branch", "bytes", "bytes_known", "action", "reason", "detail",
		"done", "error", "owner", "origin", "last_commit_at", "merged"}
	sort.Strings(base)
	// A worktree with a branch names its branch item's key (the Desktop
	// pairs the two by it, #2003).
	withBranchKey := append(append([]string{}, base...), "branch_key")
	sort.Strings(withBranchKey)
	assert.Equal(t, withBranchKey, keysOf("worktree:"+root))
	withWorktree := append(append([]string{}, base...), "worktree")
	sort.Strings(withWorktree)
	// The bundle item has no owner (omitempty) but names its worktree.
	want := slices.DeleteFunc(withWorktree, func(k string) bool { return k == "owner" })
	assert.Equal(t, want, keysOf("lsreg:"+filepath.Join(root, "Build", "App.app")))
}

// streamLines runs a streamed cleanup and decodes each stdout line.
func streamLines(t *testing.T, out string) []map[string]json.RawMessage {
	t.Helper()
	var lines []map[string]json.RawMessage
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(l), &m), l)
		lines = append(lines, m)
	}
	return lines
}

func lineKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func lineEvent(t *testing.T, m map[string]json.RawMessage) string {
	t.Helper()
	var ev string
	require.NoError(t, json.Unmarshal(m["event"], &ev))
	return ev
}

func TestCleanupCmd_StreamNeedsJSON(t *testing.T) {
	f := newCleanupFixture(t)
	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--stream")
	requireExitCode(t, err, 2)
	assert.Contains(t, err.Error()+out, "--stream needs --json")
}

func TestCleanupCmd_StreamPlanLines(t *testing.T) {
	f := newCleanupFixture(t)
	f.pushedWorktree("wt", "feat/x")
	_, err := f.database.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), f.session)
	require.NoError(t, err)
	args := []string{"--workbench", strconv.FormatInt(f.wb, 10), "--sweep", "--json"}

	plain, err := runCleanupCmd(t, args...)
	require.NoError(t, err, plain)
	out, err := runCleanupCmd(t, append(args, "--stream")...)
	require.NoError(t, err, out)

	lines := streamLines(t, out)
	require.GreaterOrEqual(t, len(lines), 3, out)
	assert.Equal(t, "listed", lineEvent(t, lines[0]))
	assert.Equal(t, "done", lineEvent(t, lines[len(lines)-1]))
	want := map[string][]string{
		"listed": {"event", "items"}, "checked": {"event", "item"},
		"sized": {"bytes", "bytes_known", "event", "key"}, "done": {"event", "plan"},
	}
	seen := map[string]bool{}
	for _, l := range lines {
		ev := lineEvent(t, l)
		seen[ev] = true
		assert.Equal(t, want[ev], lineKeys(l), ev)
	}
	assert.True(t, seen["checked"] && seen["sized"], out)
	var streamed, direct any
	require.NoError(t, json.Unmarshal(lines[len(lines)-1]["plan"], &streamed))
	require.NoError(t, json.Unmarshal([]byte(plain), &direct))
	assert.Equal(t, direct, streamed)
}

func TestCleanupCmd_StreamApplyLines(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--item", "worktree:"+root, "--json", "--stream")
	require.NoError(t, err, out)
	lines := streamLines(t, out)
	var events []string
	for _, l := range lines {
		events = append(events, lineEvent(t, l))
	}
	require.Equal(t, "listed", events[0], out)
	require.Equal(t, "done", events[len(events)-1], out)
	ri, di := slices.Index(events, "removing"), slices.Index(events, "removed")
	require.GreaterOrEqual(t, ri, 0, out)
	assert.Less(t, ri, di, out)
	assert.Equal(t, []string{"event", "key"}, lineKeys(lines[ri]))
	assert.Equal(t, []string{"event", "item"}, lineKeys(lines[di]))
	assert.NoDirExists(t, root)
}

// scanFailsAfter fails the process scan from its n-th call on.
type scanFailsAfter struct {
	noCleanupProcs
	n, calls int
}

func (s *scanFailsAfter) Scan(ctx context.Context) ([]sessioncleanup.Proc, error) {
	s.calls++
	if s.calls >= s.n {
		return nil, errors.New("process table unavailable")
	}
	return s.noCleanupProcs.Scan(ctx)
}

func TestCleanupCmd_StreamFailureHasNoDone(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	orig := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := orig(d)
		deps.Procs = &scanFailsAfter{n: 1}
		return deps
	}
	t.Cleanup(func() { cleanupDeps = orig })

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--item", "worktree:"+root, "--json", "--stream")
	require.Error(t, err, out)
	requireNotUsage(t, err)
	// The engine fails before it reports anything: no line, above all no done.
	assert.NotContains(t, out, `"done"`)
	assert.DirExists(t, root)
}

// spare adds the workbench's ready spare the way the prep makes it.
func (f *cleanupFixture) spare(wb int64) string {
	f.t.Helper()
	name := workbenchgit.SpareName(wb)
	root := filepath.Join(f.repo, ".claude", "worktrees", name)
	f.gitIn(f.repo, "worktree", "add", "-q", "-b", "wt/"+name, root, "main")
	writeSpareMarker(f.t, root, strconv.FormatInt(wb, 10))
	f.gitIn(f.repo, "worktree", "lock", "--reason", workbenchgit.SpareReadyReason(wb), root)
	return root
}

// writeSpareMarker writes the ownership marker the prep leaves in the
// spare's admin dir ("<id>" built, "<id> claim <branch>" mid-claim).
func writeSpareMarker(t *testing.T, spare, content string) {
	t.Helper()
	admin := strings.TrimSpace(gitOut(t, spare, "rev-parse", "--absolute-git-dir"))
	require.NoError(t, os.WriteFile(filepath.Join(admin, "watchtower-spare"), []byte(content+"\n"), 0o600))
}

// TestSPARE06_WorkbenchDeleteRemovesItsSpare (PROJ-02, ask #2028): a delete
// removes the workbench's own ready spare and its branch, touching no other
// worktree; a spare with work in it stays, unlocked, and is named in
// kept_worktrees.
func TestSPARE06_WorkbenchDeleteRemovesItsSpare(t *testing.T) {
	type deleted struct {
		KeptWorktrees []string `json:"kept_worktrees"`
	}
	t.Run("ready spare goes", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		other := f.spare(f.wb + 100) // another workbench's spare is not this delete's
		out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
		require.NoError(t, err, out)
		var res deleted
		require.NoError(t, json.Unmarshal([]byte(out), &res), out)
		assert.NoDirExists(t, spare)
		assert.Empty(t, res.KeptWorktrees)
		branches, err := exec.Command(f.git, "-C", f.repo, "branch", "--list", "wt/"+workbenchgit.SpareName(f.wb)).Output()
		require.NoError(t, err)
		assert.Empty(t, strings.TrimSpace(string(branches)))
		assert.DirExists(t, other)
	})
	t.Run("dirty spare stays", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		require.NoError(t, os.WriteFile(filepath.Join(spare, "notes.txt"), []byte("mine\n"), 0o644))
		out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
		require.NoError(t, err, out)
		var res deleted
		require.NoError(t, json.Unmarshal([]byte(out), &res), out)
		assert.DirExists(t, spare)
		assert.Equal(t, []string{spare}, res.KeptWorktrees)
		f.gitIn(f.repo, "rev-parse", "--verify", "-q", "refs/heads/wt/"+workbenchgit.SpareName(f.wb))
		assert.Contains(t, out, "cleanup_notes", "the Desktop's warning carries it")
		_, err = f.database.GetWorkbench(f.wb)
		assert.ErrorIs(t, err, db.ErrWorkbenchNotFound)
	})
	t.Run("spare held by a session row stays", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		_, err := f.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, created_at, worktree_branch, worktree_base)
			VALUES (?, 'claude', 'claiming', ?, 'h-1', ?, ?, 'abc')`, f.wb, spare, time.Now().UTC().Format(time.RFC3339), "wt/"+workbenchgit.SpareName(f.wb))
		require.NoError(t, err)
		out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
		require.NoError(t, err, out)
		var res deleted
		require.NoError(t, json.Unmarshal([]byte(out), &res), out)
		assert.DirExists(t, spare)
		assert.Equal(t, []string{spare}, res.KeptWorktrees, "listed once, not twice")
		f.gitIn(f.repo, "rev-parse", "--verify", "-q", "refs/heads/wt/"+workbenchgit.SpareName(f.wb))
	})
	del := func(t *testing.T, f *cleanupFixture) (deleted2, string) {
		t.Helper()
		out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
		require.NoError(t, err, out)
		var res deleted2
		require.NoError(t, json.Unmarshal([]byte(out), &res), out)
		return res, out
	}
	t.Run("a tree on another branch at the spare's path is left alone and reported", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		root := filepath.Join(f.repo, ".claude", "worktrees", workbenchgit.SpareName(f.wb))
		f.gitIn(f.repo, "worktree", "add", "-q", "-b", "feat/mine", root, "main")
		res, _ := del(t, f)
		assert.DirExists(t, root)
		assert.Empty(t, res.KeptWorktrees)
		require.Len(t, res.CleanupNotes, 1)
		assert.Contains(t, res.CleanupNotes[0], "feat/mine")
		f.gitIn(f.repo, "rev-parse", "--verify", "-q", "refs/heads/feat/mine")
	})
	t.Run("a registration with a missing directory is dropped alone", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		stale := filepath.Join(f.base, "stale-tree")
		f.gitIn(f.repo, "worktree", "add", "-q", "-b", "feat/stale", stale, "main")
		require.NoError(t, os.RemoveAll(stale))
		require.NoError(t, os.RemoveAll(spare))
		res, _ := del(t, f)
		assert.Empty(t, res.KeptWorktrees)
		assert.Empty(t, res.CleanupNotes)
		list, err := exec.Command(f.git, "-C", f.repo, "worktree", "list", "--porcelain").Output()
		require.NoError(t, err)
		assert.Contains(t, string(list), stale, "another worktree's stale registration is not pruned")
		assert.NotContains(t, string(list), workbenchgit.SpareName(f.wb))
		assert.Empty(t, f.branchList("wt/"+workbenchgit.SpareName(f.wb)))
	})
	t.Run("a spare holding a commit found nowhere else stays, named", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		f.commit(spare, "own.txt")
		res, _ := del(t, f)
		assert.DirExists(t, spare)
		assert.Equal(t, []string{spare}, res.KeptWorktrees)
		require.Len(t, res.CleanupNotes, 1)
		assert.NotEmpty(t, f.branchList("wt/"+workbenchgit.SpareName(f.wb)))
	})
	t.Run("the spare goes under the placement lock, before the folder installs and the row", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		placed := f.placedSession("held-by-lock")
		prev := lockSparePlacement
		var order []string
		lockSparePlacement = func(_ context.Context, path string) (func(), error) {
			assert.True(t, strings.HasSuffix(path, "workbench-"+strconv.FormatInt(f.wb, 10)+".place.lock"), path)
			_, err := f.database.GetWorkbench(f.wb)
			assert.NoError(t, err, "PROJ-02's order: the spare goes before the row")
			assert.DirExists(t, spare, "the spare is still there when the lock is taken")
			assert.DirExists(t, placed, "the lock is taken before the placed sessions are snapshotted and cleaned")
			order = append(order, "lock")
			return func() {
				assert.NoDirExists(t, spare, "the spare is removed before the lock is released")
				_, err := f.database.GetWorkbench(f.wb)
				assert.ErrorIs(t, err, db.ErrWorkbenchNotFound, "the row is gone before the lock is released")
				order = append(order, "unlock")
			}, nil
		}
		t.Cleanup(func() { lockSparePlacement = prev })
		del(t, f)
		assert.Equal(t, []string{"lock", "unlock"}, order)
	})
	t.Run("a placement lock that cannot be taken is a note, the spare still goes", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		prev := lockSparePlacement
		lockSparePlacement = func(context.Context, string) (func(), error) { return nil, context.DeadlineExceeded }
		t.Cleanup(func() { lockSparePlacement = prev })
		res, _ := del(t, f)
		assert.NoDirExists(t, spare)
		require.Len(t, res.CleanupNotes, 1)
		assert.Contains(t, res.CleanupNotes[0], "placement lock")
	})
	t.Run("a leftover reachable branch with no tree goes, twice over", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		f.gitIn(f.repo, "branch", "wt/"+workbenchgit.SpareName(f.wb), "main")
		res, _ := del(t, f)
		assert.Empty(t, res.CleanupNotes)
		assert.Empty(t, f.branchList("wt/"+workbenchgit.SpareName(f.wb)))
		// A second delete of a workbench with the same id finds nothing.
		assert.Empty(t, workbenchgit.DeleteSpare(context.Background(), workbenchgit.Options{Folder: f.repo}, f.wb, nil).Notes)
	})
	t.Run("a spare a killed prep left locked initializing goes", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		spare := f.spare(f.wb)
		f.gitIn(f.repo, "worktree", "unlock", spare)
		f.gitIn(f.repo, "worktree", "lock", "--reason", "initializing", spare)
		res, _ := del(t, f)
		assert.NoDirExists(t, spare)
		assert.Empty(t, res.CleanupNotes)
	})
	t.Run("a folder that is no repository has no spare and no note", func(t *testing.T) {
		f := newCleanupFixture(t)
		stubWorkbenchInstall(t)
		plain := t.TempDir()
		wb, err := f.database.CreateWorkbench("plain", plain)
		require.NoError(t, err)
		out, _, err := runWorkbench(t, "delete", strconv.FormatInt(wb, 10), "--json")
		require.NoError(t, err, out)
		assert.NotContains(t, out, "cleanup_notes")
	})
}

// A workbench delete while the workbench's prep holds its builder lock
// leaves a spare still being built to that prep (whose own re-check of the
// workbench removes it), named in a note.
func TestSpareDeleteLeavesABuildInProgressToItsPrep(t *testing.T) {
	f := newCleanupFixture(t)
	stubWorkbenchInstall(t)
	_, _, err := workbenchgit.RegisterSpare(context.Background(), workbenchgit.Options{Folder: f.repo}, f.wb, nil)
	require.NoError(t, err)
	spare := filepath.Join(f.repo, ".claude", "worktrees", workbenchgit.SpareName(f.wb))
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	unlock, ok, err := fsutil.TryLockFile(spareLockPath(cfg.DBPath(), f.wb))
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()
	out, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
	require.NoError(t, err, out)
	var res deleted2
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.DirExists(t, spare)
	require.NotEmpty(t, res.CleanupNotes)
	assert.Contains(t, strings.Join(res.CleanupNotes, "\n"), "a prep is building the spare")
}

type deleted2 struct {
	KeptWorktrees []string `json:"kept_worktrees"`
	CleanupNotes  []string `json:"cleanup_notes"`
}

func (f *cleanupFixture) branchList(name string) string {
	f.t.Helper()
	out, err := exec.Command(f.git, "-C", f.repo, "branch", "--list", name).Output()
	require.NoError(f.t, err)
	return strings.TrimSpace(string(out))
}

// held branches unreadable: the spare is only named, never removed.
func TestSPARE06_UnreadableHeldBranchesLeaveTheSpareNamed(t *testing.T) {
	f := newCleanupFixture(t)
	spare := f.spare(f.wb)
	p, err := f.database.GetWorkbench(f.wb)
	require.NoError(t, err)
	prev := lockSparePlacement
	lockSparePlacement = func(context.Context, string) (func(), error) { return func() {}, nil }
	t.Cleanup(func() { lockSparePlacement = prev })
	got := removeWorkbenchSpare(context.Background(), filepath.Join(t.TempDir(), "watchtower.db"), p, nil, errors.New("db busy"), false)
	assert.DirExists(t, spare)
	assert.Equal(t, spare, got.Kept)
	require.Len(t, got.Notes, 1)
	assert.Contains(t, got.Notes[0], "db busy")

	// With no spare on disk the note is still there and nothing is kept.
	require.NoError(t, os.RemoveAll(spare))
	got = removeWorkbenchSpare(context.Background(), filepath.Join(t.TempDir(), "watchtower.db"), p, nil, errors.New("db busy"), false)
	assert.Empty(t, got.Kept)
	require.Len(t, got.Notes, 1)
}

// A spare carrying the workbench's own install (the files-only install the
// prep makes) is clean while the shared exclude lines are there: delete
// removes the spare before it takes them out, with the real uninstall.
func TestSPARE06_DeleteRemovesAnInstalledSpareBeforeTheExcludesGo(t *testing.T) {
	useFakeWorkbenchClaude(t)
	f := newCleanupFixture(t)
	prevExe := workbenchExecutable
	workbenchExecutable = func() (string, error) { return "/usr/local/bin/watchtower", nil }
	t.Cleanup(func() { workbenchExecutable = prevExe })
	p, err := f.database.GetWorkbench(f.wb)
	require.NoError(t, err)
	spare := f.spare(f.wb)
	var out bytes.Buffer
	require.NoError(t, runWorkbenchInstall(context.Background(), &out, p), out.String())
	inSpare := *p
	inSpare.FolderPath = spare
	require.NoError(t, runWorkbenchInstall(context.Background(), &out, &inSpare), out.String())
	require.FileExists(t, filepath.Join(spare, ".claude", "settings.local.json"))

	res, raw := func() (deleted2, string) {
		o, _, err := runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
		require.NoError(t, err, o)
		var r deleted2
		require.NoError(t, json.Unmarshal([]byte(o), &r), o)
		return r, o
	}()
	assert.NoDirExists(t, spare, raw)
	assert.Empty(t, res.KeptWorktrees)
	assert.Empty(t, res.CleanupNotes)
}

// PROJ-02's order is spare, folder installs, row. A row delete that fails
// leaves the installs already removed (as before the spare existed): the
// workbench stays, without a spare the next prep rebuilds.
func TestSPARE06_FailedRowDeleteKeepsPROJ02Order(t *testing.T) {
	f := newCleanupFixture(t)
	spare := f.spare(f.wb)
	prevRun, prevExe, prevRemove, prevLock := workbenchCommandRunner, workbenchExecutable, workbenchRemoveInstall, lockSparePlacement
	var order []string
	workbenchCommandRunner = func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }
	workbenchExecutable = func() (string, error) { return "/usr/local/bin/watchtower", nil }
	workbenchRemoveInstall = func(context.Context, *config.Config, *db.Workbench) error {
		assert.NoDirExists(t, spare, "the spare is gone before the installs")
		order = append(order, "install")
		return nil
	}
	lockSparePlacement = func(context.Context, string) (func(), error) {
		order = append(order, "spare")
		return func() {}, nil
	}
	t.Cleanup(func() {
		workbenchCommandRunner, workbenchExecutable, workbenchRemoveInstall, lockSparePlacement = prevRun, prevExe, prevRemove, prevLock
	})
	_, err := f.database.Exec(`CREATE TRIGGER no_delete BEFORE DELETE ON projects BEGIN SELECT RAISE(ABORT, 'no'); END`)
	require.NoError(t, err)

	_, _, err = runWorkbench(t, "delete", strconv.FormatInt(f.wb, 10), "--json")
	require.Error(t, err)
	assert.Equal(t, []string{"spare", "install"}, order)
	_, err = f.database.GetWorkbench(f.wb)
	assert.NoError(t, err, "the workbench stays")
}

// #3134: a row still live in an earlier darwin session host is live for the
// Desktop's cleanup exactly as a --live-session one is (the Desktop's list
// knows only its own host); an earlier host that cannot be asked stops the
// cleanup instead of reading the row as ended.
func TestCleanupCmd_ALegacyHostLiveRunCountsAsLive(t *testing.T) {
	prev := cleanupLegacyLive
	t.Cleanup(func() { cleanupLegacyLive = prev })

	cleanupLegacyLive = func(context.Context) ([]int64, error) { return []int64{9}, nil }
	req := sessioncleanup.Request{LiveSessions: []int64{4}}
	require.NoError(t, addLegacyLive(context.Background(), &req))
	assert.Equal(t, []int64{4, 9}, req.LiveSessions)

	cleanupLegacyLive = func(context.Context) ([]int64, error) { return nil, nil }
	req = sessioncleanup.Request{LiveSessions: []int64{4}}
	require.NoError(t, addLegacyLive(context.Background(), &req))
	assert.Equal(t, []int64{4}, req.LiveSessions, "no earlier host: the list is the Desktop's")

	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	cleanupLegacyLive = func(context.Context) ([]int64, error) { return nil, errors.New("earlier host hung") }
	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--json", "--apply")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "earlier host hung")
	assert.DirExists(t, root, "a cleanup that could not ask the earlier host removed a worktree")
	assert.False(t, f.storedResult().Valid, "a cleanup that could not ask the earlier host wrote a result")
}
