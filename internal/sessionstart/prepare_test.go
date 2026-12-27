package sessionstart

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/workbenchfolders"
)

// preparedDeps are deps of a start of an agent with session files of its own.
// Its stub writes its argv, then the config folder and session id of its
// environment, and stays up. The owner's config folder is a temp one.
func (w *world) preparedDeps() Deps {
	w.t.Helper()
	home := w.t.TempDir()
	w.t.Setenv("HOME", home)
	w.t.Setenv("XDG_CONFIG_HOME", "")
	w.t.Setenv("OPENCODE_CONFIG_DIR", "")
	bin := filepath.Join(w.stub, "bin", "agent2")
	writeScript(w.t, bin, "out='"+w.stub+"'\nrow=\"$"+SessionRowEnv+"\"\n"+
		"printf '%s\\n' \"$@\" > \"$out/argv.$row\"\n"+
		"printf '%s\\n%s' \"$OPENCODE_CONFIG_DIR\" \"$WATCHTOWER_SESSION_ID\" > \"$out/env.$row\"\n"+
		"stty raw -echo\nexec cat >> \"$out/pty.$row\"\n")
	d := w.deps()
	d.CLIPath = w.runStartedCLI()
	d.DefaultAgent = func() agentkind.Kind { return agentkind.Kind(opencode.ID) }
	d.LaunchArgs = func(_ context.Context, agent agentkind.Kind, _ int64) (devpack.LaunchArgs, error) {
		if agent != agentkind.Kind(opencode.ID) {
			return devpack.LaunchArgs{}, errors.New("asked for " + string(agent))
		}
		return devpack.LaunchArgs{Binary: bin, Args: []string{"--standalone"}, SessionFlag: "-s", PromptFlag: "-p"}, nil
	}
	return d
}

// runStartedCLI is the watchtower binary of the prepared sessions: `workbench
// run-started --row N --session ID --db PATH` marks the run in the test's
// database, over HTTP since that database is this process's own. While
// w.refuseMark is set it marks nothing and fails, as over a database that
// stays locked. w.onRunStarted runs after the mark, before the agent starts.
func (w *world) runStartedCLI() string {
	w.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var row int64
		var id string
		_, err := fmt.Sscanf(r.FormValue("args"), "workbench run-started --row %d --session %s", &row, &id)
		if want := " --db " + w.dbPath; err == nil && !strings.HasSuffix(r.FormValue("args"), want) {
			err = fmt.Errorf("%q does not name the launcher's database%s", r.FormValue("args"), want)
		}
		w.mu.Lock()
		then, refuse := w.onRunStarted, w.refuseMark
		w.mu.Unlock()
		if err == nil && refuse {
			err = errors.New("database is locked")
		}
		if err == nil {
			err = w.db.StartHookPluginRun(row, id, time.Now())
		}
		if err == nil && then != nil {
			err = then(row)
		}
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
		}
	}))
	w.t.Cleanup(srv.Close)
	path := filepath.Join(w.t.TempDir(), "watch tower's")
	writeScript(w.t, path, "exec curl -fsS --noproxy '*' --data-urlencode \"args=$*\" "+srv.URL+"\n")
	return path
}

func (w *world) setOnRunStarted(f func(row int64) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onRunStarted = f
}

func (w *world) setRefuseMark(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refuseMark = on
}

// overAndForgotten waits until row's run is over and forgets it in the host,
// as an attached Desktop pane does; true when there was one.
func (w *world) overAndForgotten(row int64) bool {
	w.t.Helper()
	info, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	if !ok {
		return false
	}
	eventually(w.t, "the run is over", func() bool {
		info, _ = findRun(w.list(), sessionhost.Scope(w.dbPath), row)
		return info.Exited
	})
	require.NoError(w.t, w.client().Forget(context.Background(), row, info.Run))
	return true
}

// working is a hook of row's live run: OpenCode is at work.
func (w *world) working(row int64) error {
	id, at := w.row(row).claudeID, time.Now()
	landed, err := w.db.SetTerminalAgentState(row, w.wb, id, "working", at, "", nil, true, db.AgentOrder{})
	if err != nil {
		return err
	}
	if !landed {
		return errors.New("the hook was not recorded")
	}
	return w.db.RecordHookPluginHeartbeat(row, w.wb, id, at, "/tmp/acme")
}

func (w *world) silent(row int64) bool {
	w.t.Helper()
	_, silent, err := db.SilentHookPlugin(context.Background(), w.db, row)
	require.NoError(w.t, err)
	return silent
}

// setMarkUnreadable makes every read of a run mark fail, and no write of a
// launch error.
func (w *world) setMarkUnreadable(on bool) {
	w.t.Helper()
	from, to := "agent_turns", "agent_turns_away"
	if !on {
		from, to = to, from
	}
	_, err := w.db.Exec(`ALTER TABLE terminal_sessions RENAME COLUMN ` + from + ` TO ` + to)
	require.NoError(w.t, err)
}

func (w *world) sessionDir(row int64) string {
	return filepath.Join(filepath.Dir(w.dbPath), "sessions", strconv.FormatInt(row, 10), string(opencode.ID))
}

// The id is minted in the agent's own format and stored on the row before
// anything starts, so the first hook call already finds it; the files of the
// session are written and its environment names them. A reopen starts the same
// session again under the same id, with no prompt.
func TestStartPreparesTheSession(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	tid := w.target("Ship it")
	// The owner's config folder is named in the login profile only.
	owner := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(owner, "opencode.json"), []byte(`{"model":"acme/m1"}`), 0o600))
	d.LoginEnv = func() map[string]string { return map[string]string{"OPENCODE_CONFIG_DIR": owner} }
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	id := w.row(res.SessionID).claudeID
	require.True(t, harness.ValidSessionID(opencode.ID, id), id)
	require.False(t, IsValidSessionID(id))
	// Watchtower's skills in the folder are read even when OpenCode's
	// .claude compat is off; a missing skills folder is left out.
	skills := filepath.Join(w.row(res.SessionID).folder, ".claude", "skills")
	require.NoError(t, os.MkdirAll(skills, 0o755))

	require.NoError(t, Finish(context.Background(), d, res.SessionID, "folder", "", false))
	info := w.launched(res.SessionID)
	dir := w.sessionDir(res.SessionID)
	var cfg struct {
		Model  string   `json:"model"`
		Skills []string `json:"skills"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &cfg))
	assert.Equal(t, "acme/m1", cfg.Model)
	assert.Equal(t, []string{skills}, cfg.Skills)
	assert.Equal(t, dir+"\n"+id, w.stubFile("env", res.SessionID))
	assert.Equal(t, "--standalone\n-s\n"+id+"\n-p\n"+WorkOnPrompt(tid, false, true), w.stubFile("argv", res.SessionID))
	assert.Equal(t, id, w.row(res.SessionID).claudeID)

	w.reapAll()
	require.NoError(t, os.Remove(filepath.Join(w.stub, "pty."+strconv.FormatInt(res.SessionID, 10))))
	// The plugin's report of the first run does not count for the second.
	silent := func() bool {
		_, silent, err := db.SilentHookPlugin(context.Background(), w.db, res.SessionID)
		require.NoError(t, err)
		return silent
	}
	require.NoError(t, w.db.RecordHookPluginHeartbeat(res.SessionID, w.wb, id, d.now(), ""))
	require.False(t, silent())
	again, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	assert.Equal(t, res.SessionID, again.SessionID)
	assert.NotEqual(t, info.Launch, w.launched(res.SessionID).Launch)
	assert.True(t, silent())
	assert.Equal(t, "--standalone\n-s\n"+id, w.stubFile("argv", res.SessionID))
}

// Two launches of one row, the other one first: the session host refuses
// ours, and nothing of the live run changes: not its state, not its plugin's
// heartbeat, not the plugin file it runs from. A first start and a reopen.
func TestALostLaunchLeavesTheLiveRunAsItIs(t *testing.T) {
	for name, reopened := range map[string]bool{"first start": false, "reopen": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			d := w.preparedDeps()
			tid := w.target("Ship it")
			res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
			require.NoError(t, err)
			if reopened {
				require.NoError(t, Finish(context.Background(), d, res.SessionID, "folder", "", false))
				w.launched(res.SessionID)
				w.reapAll()
			}
			d.Brief = func(context.Context, *db.DB, BriefRequest) func() string { return func() string { return "ours" } }
			plugin := filepath.Join(w.sessionDir(res.SessionID), "plugins", "watchtower", "index.ts")
			var installed []byte
			raced := false
			race := func(row int64) {
				raced = true
				r := w.row(row)
				in := harness.PrepareInput{Workspace: filepath.Dir(w.dbPath), DBPath: w.dbPath, Row: row, SessionID: r.claudeID, HookBinary: d.CLIPath,
					Brief: "the live run's"}
				_, err := PrepareSession(context.Background(), r.kind, r.folder, in, w.wb)
				assert.NoError(t, err)
				installed, err = os.ReadFile(plugin)
				assert.NoError(t, err)
				_, err = w.client().Launch(context.Background(), sessionhost.LaunchReq{
					Row: row, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
					Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
				})
				assert.NoError(t, err)
				assert.NoError(t, w.db.StartHookPluginRun(row, r.claudeID, time.Now()))
				assert.NoError(t, w.working(row))
			}
			beforeLaunch, beforeReopenLaunch = race, race
			t.Cleanup(func() { beforeLaunch, beforeReopenLaunch = nil, nil })

			if reopened {
				_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, Finish(context.Background(), d, res.SessionID, "folder", "", false), ErrAlreadyLaunched)
			}
			require.True(t, raced)
			run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
			require.True(t, ok)
			assert.Equal(t, "desktop-run", run.Run)
			assert.Equal(t, "working", w.row(res.SessionID).agentState)
			assert.False(t, w.silent(res.SessionID))
			now, err := os.ReadFile(plugin)
			require.NoError(t, err)
			assert.Equal(t, string(installed), string(now))
			b, err := os.ReadFile(filepath.Join(w.sessionDir(res.SessionID), "workbench-brief.md"))
			require.NoError(t, err)
			assert.Equal(t, "the live run's\n", string(b))
		})
	}
}

// The refused launch of a live row clears nothing: the plugin's mark, the
// run's start and its state stay as the live run wrote them, and the refused
// run never marks itself.
func TestHookPluginMark_SecondLaunchRefused(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	stored := func() (mark, rest string) {
		require.NoError(t, w.db.QueryRow(`SELECT COALESCE(hook_plugin_at, ''),
			concat_ws('|', agent_turns, agent_state, agent_state_at, agent_cwd, agent_cwd_at)
			FROM terminal_sessions WHERE id = ?`, res.SessionID).Scan(&mark, &rest))
		return mark, rest
	}
	var mark, rest string
	beforeLaunch = func(row int64) {
		_, err := w.client().Launch(context.Background(), sessionhost.LaunchReq{
			Row: row, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
			Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
		})
		assert.NoError(t, err)
		assert.NoError(t, w.db.StartHookPluginRun(row, w.row(row).claudeID, time.Now()))
		assert.NoError(t, w.working(row))
		mark, rest = stored()
	}
	t.Cleanup(func() { beforeLaunch = nil })
	var marked atomic.Int32
	w.setOnRunStarted(func(int64) error { marked.Add(1); return nil })

	require.ErrorIs(t, Finish(context.Background(), d, res.SessionID, "folder", "", false), ErrAlreadyLaunched)
	require.NotEmpty(t, mark)
	nowMark, nowRest := stored()
	assert.Equal(t, mark, nowMark)
	assert.Equal(t, rest, nowRest)
	assert.Zero(t, marked.Load(), "the refused run marked itself")
	assert.False(t, w.silent(res.SessionID))
}

// Our launch wins and its first hook writes before the host's answer is
// handled here: the state of the run before is gone, the new one stays.
func TestTheFirstHookOfARunIsKept(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	tid := w.target("Ship it")
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	w.launched(res.SessionID)
	require.NoError(t, w.working(res.SessionID))
	w.reapAll()
	require.NoError(t, os.Remove(filepath.Join(w.stub, "pty."+strconv.FormatInt(res.SessionID, 10))))

	var atMark string
	w.setOnRunStarted(func(row int64) error {
		atMark = w.row(row).agentState
		return w.working(row)
	})
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.Empty(t, atMark, "the run before left no state")
	assert.Equal(t, "working", w.row(res.SessionID).agentState)
	assert.False(t, w.silent(res.SessionID))
}

// A run that cannot mark itself does not start OpenCode, and is not taken for
// a missing binary; the next open runs.
func TestARunThatCannotMarkItselfStartsNoAgent(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	d.LaunchWatch = time.Hour // ends with the run
	tid := w.target("Ship it")
	w.setRefuseMark(true)
	_, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.ErrorIs(t, err, ErrRunNotMarked)
	var id int64
	require.NoError(t, w.db.QueryRow(`SELECT id FROM terminal_sessions`).Scan(&id))
	assert.Equal(t, RunNotMarkedReason, w.row(id).agentError)
	run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), id)
	require.True(t, ok)
	require.True(t, run.Exited)
	require.NotNil(t, run.Code)
	assert.Equal(t, harness.RunNotMarkedExit, *run.Code)
	assert.NoFileExists(t, filepath.Join(w.stub, "argv."+strconv.FormatInt(id, 10)))

	// A reopen that fails the same way is a failed start too.
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.ErrorIs(t, err, ErrRunNotMarked)
	assert.Equal(t, handlers.StartResult{SessionID: id, State: StateFailed}, res)
	assert.Equal(t, RunNotMarkedReason, w.row(id).agentError)

	w.setRefuseMark(false)
	d.LaunchWatch = 0
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	w.launched(id)
	assert.Empty(t, w.row(id).agentError)
}

// The run ends unmarked and an attached Desktop forgets it before the
// launcher's first look: a new start, a reopen and a wake all fail, and the
// row says why. A finished sub-session stays finished after the failed wake.
func TestAnUnmarkedRunForgottenBeforeTheNextLookIsAFailedStart(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	d.LaunchWatch = time.Hour // ends with the run
	forgotten := 0
	d.beforeWatchPoll = func(row int64) {
		if w.overAndForgotten(row) {
			forgotten++
		}
	}
	tid := w.target("Ship it")
	w.setRefuseMark(true)
	_, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.ErrorIs(t, err, ErrRunNotMarked)
	var id int64
	require.NoError(t, w.db.QueryRow(`SELECT id FROM terminal_sessions`).Scan(&id))
	assert.Equal(t, 1, forgotten)
	assert.Equal(t, RunNotMarkedReason, w.row(id).agentError)

	_, err = w.db.Exec(`UPDATE terminal_sessions SET agent_error = '', finished_at = '2026-11-18T09:00:00Z' WHERE id = ?`, id)
	require.NoError(t, err)
	p := NewPort(d, nil)
	t.Cleanup(func() { _ = p.Close() })
	err = p.Wake(context.Background(), id, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { return true, nil },
	})
	require.ErrorIs(t, err, ErrRunNotMarked)
	assert.Equal(t, 2, forgotten)
	assert.Equal(t, RunNotMarkedReason, w.row(id).agentError)
	var finished sql.NullString
	require.NoError(t, w.db.QueryRow(`SELECT finished_at FROM terminal_sessions WHERE id = ?`, id).Scan(&finished))
	assert.True(t, finished.Valid)

	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.ErrorIs(t, err, ErrRunNotMarked)
	assert.Equal(t, handlers.StartResult{SessionID: id, State: StateFailed}, res)
	assert.Equal(t, 3, forgotten)
}

// A run that marked itself started: its own exit is the session's end,
// harness.RunNotMarkedExit too, and a run forgotten before the next look as
// well. For a new start, a reopen and a wake over the mark of the run before.
func TestAMarkedRunsOwnExitIsNoFailedStart(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	bin := filepath.Join(t.TempDir(), "agent2")
	writeScript(t, bin, "exit "+strconv.Itoa(harness.RunNotMarkedExit)+"\n")
	d.LaunchArgs = func(context.Context, agentkind.Kind, int64) (devpack.LaunchArgs, error) {
		return devpack.LaunchArgs{Binary: bin, SessionFlag: "-s", PromptFlag: "-p"}, nil
	}
	d.LaunchWatch = time.Hour // ends with the run
	tid := w.target("Ship it")
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
	require.True(t, ok)
	require.NotNil(t, run.Code)
	assert.Equal(t, harness.RunNotMarkedExit, *run.Code)
	assert.Empty(t, w.row(res.SessionID).agentError)

	d.beforeWatchPoll = func(row int64) { w.overAndForgotten(row) }
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	p := NewPort(d, nil)
	t.Cleanup(func() { _ = p.Close() })
	err = p.Wake(context.Background(), res.SessionID, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) { return true, nil },
	})
	require.ErrorIs(t, err, ErrResumeEnded, "the wake's own rule for a run that is over at once, as for any agent")
	assert.Empty(t, w.row(res.SessionID).agentError)
}

// The mark is asked of the agents that prepare a session only: any other
// agent's exit with the code, and its run gone from the host, is the
// session's end. For OpenCode a mark counts when it is not the one read
// before the launch, whatever the row's launch generation is now; the failure
// of an older launch leaves the newer one's row alone.
func TestWatchLaunchAsksTheMark(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	d.LaunchWatch = time.Hour // ends with the run
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	row, id := res.SessionID, w.row(res.SessionID).claudeID
	c := w.client()
	_, err = c.Launch(context.Background(), sessionhost.LaunchReq{Row: row, Run: "r", Executable: "/bin/sh",
		Args: []string{"-c", "exit " + strconv.Itoa(harness.RunNotMarkedExit)}, Cwd: w.folder, Cols: 80, Rows: 24,
		Scope: sessionhost.Scope(w.dbPath)})
	require.NoError(t, err)
	before, err := w.db.SessionRunMark(context.Background(), row)
	require.NoError(t, err)
	require.Empty(t, before)
	run := launchedRun{row: row, id: "r", of: db.SessionLaunch{Conversation: id}}
	watch := func(run launchedRun, agent agentkind.Kind) error {
		return watchLaunch(context.Background(), d, c, run, agent)
	}
	gone := run
	gone.id = "gone"

	require.NoError(t, watch(run, "claude"))
	require.NoError(t, watch(gone, "claude"))
	assert.Empty(t, w.row(row).agentError)

	older := run
	older.of.Gen--
	require.ErrorIs(t, watch(older, agentkind.Kind(opencode.ID)), ErrRunNotMarked)
	older = run
	older.of.Conversation = "ses_before"
	require.ErrorIs(t, watch(older, agentkind.Kind(opencode.ID)), ErrRunNotMarked)
	assert.Empty(t, w.row(row).agentError, "a newer launch owns the row")
	require.ErrorIs(t, watch(gone, agentkind.Kind(opencode.ID)), ErrRunNotMarked)
	assert.Equal(t, RunNotMarkedReason, w.row(row).agentError)

	require.NoError(t, w.db.StartHookPluginRun(row, id, time.Now()))
	require.NoError(t, watch(run, agentkind.Kind(opencode.ID)))
	require.NoError(t, watch(gone, agentkind.Kind(opencode.ID)))
	assert.Empty(t, w.row(row).agentError)
	older = run
	older.of.Gen--
	require.NoError(t, watch(older, agentkind.Kind(opencode.ID)), "a Desktop that attached raised the generation")
	older.mark, err = w.db.SessionRunMark(context.Background(), row)
	require.NoError(t, err)
	require.ErrorIs(t, watch(older, agentkind.Kind(opencode.ID)), ErrRunNotMarked, "the mark of the run before")
}

// A mark that cannot be read says nothing: it is asked again until the watch
// ends, over a run that is over and forgotten too, and then only the exit
// code a run could not mark itself with is a failed start.
func TestAnUnreadableMarkIsAskedAgain(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	row, id := res.SessionID, w.row(res.SessionID).claudeID
	c := w.client()
	// looks is how many looks see an unreadable mark, 0 = every one.
	watch := func(token string, code, looks int, watch time.Duration) error {
		t.Helper()
		_, err := c.Launch(context.Background(), sessionhost.LaunchReq{Row: row, Run: token, Executable: "/bin/sh",
			Args: []string{"-c", "exit " + strconv.Itoa(code)}, Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath)})
		require.NoError(t, err)
		eventually(t, "the run is over", func() bool {
			info, _ := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
			return info.Run == token && info.Exited
		})
		d := d
		d.LaunchWatch = watch
		n := 0
		d.beforeWatchPoll = func(row int64) {
			n++
			if n == 2 {
				require.NoError(t, c.Forget(context.Background(), row, token))
			}
			if n == looks+1 && looks > 0 {
				w.setMarkUnreadable(false)
			}
		}
		w.setMarkUnreadable(true)
		err = watchLaunch(context.Background(), d, c,
			launchedRun{row: row, id: token, of: db.SessionLaunch{Conversation: id}}, agentkind.Kind(opencode.ID))
		if looks == 0 {
			w.setMarkUnreadable(false)
		}
		return err
	}

	require.NoError(t, watch("ended", 0, 0, 3*launchWatchStep), "the mark could not be asked")
	assert.Empty(t, w.row(row).agentError)
	require.ErrorIs(t, watch("unmarked", harness.RunNotMarkedExit, 0, 3*launchWatchStep), ErrRunNotMarked)
	assert.Equal(t, RunNotMarkedReason, w.row(row).agentError)
	require.ErrorIs(t, watch("unmarked, read late", 0, 2, time.Hour), ErrRunNotMarked)
	require.NoError(t, w.db.StartHookPluginRun(row, id, time.Now()))
	require.NoError(t, watch("marked, read late", harness.RunNotMarkedExit, 2, time.Hour))
	assert.Empty(t, w.row(row).agentError)
}

// A launch that fails after the row was launched again writes nothing on the
// newer launch: its generation is its own, not what the row holds when the
// host refuses it. For a new start and a reopen.
func TestAFailedLaunchLeavesTheNewerOnesRowAlone(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	away := w.folder + "-away"
	d.LoginEnv = func() map[string]string {
		// While the session's files are made the Desktop opens the row, and
		// the folder goes: the host refuses the launch.
		_, err := w.db.Exec(`UPDATE terminal_sessions SET launch_gen = launch_gen + 1`)
		require.NoError(t, err)
		require.NoError(t, os.Rename(w.folder, away))
		return nil
	}
	back := func() { require.NoError(t, os.Rename(away, w.folder)) }
	ctx := context.Background()
	tid := w.target("Ship it")
	res, err := Begin(ctx, d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	row := res.SessionID
	require.ErrorContains(t, Finish(ctx, d, row, "folder", "", false), "did not launch")
	back()
	assert.Empty(t, w.row(row).agentError)
	_, err = Start(ctx, d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.ErrorContains(t, err, "did not launch")
	back()
	assert.Empty(t, w.row(row).agentError)

	// Nobody opened it meanwhile: the failure is this launch's.
	d.LoginEnv = func() map[string]string {
		require.NoError(t, os.Rename(w.folder, away))
		return nil
	}
	_, err = Start(ctx, d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.ErrorContains(t, err, "did not launch")
	back()
	assert.NotEmpty(t, w.row(row).agentError)
}

// The mark before the launch is read for an agent with session files only,
// and a read that fails is recorded on the row as any failed launch.
func TestTheMarkBeforeALaunchThatCannotBeRead(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	ctx := context.Background()
	beforeLaunch = func(int64) { w.setMarkUnreadable(true) }
	t.Cleanup(func() { beforeLaunch = nil })

	res, err := Begin(ctx, d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	require.ErrorContains(t, Finish(ctx, d, res.SessionID, "folder", "", false), "run mark")
	assert.Equal(t, "the session could not be read before its launch", w.row(res.SessionID).agentError)
	assert.Empty(t, w.list())
	w.setMarkUnreadable(false)

	claude := w.deps()
	res, err = Begin(ctx, claude, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship that")), Place: "folder"})
	require.NoError(t, err)
	require.NoError(t, Finish(ctx, claude, res.SessionID, "folder", "", false))
	assert.Empty(t, w.row(res.SessionID).agentError)
}

// The host closes while the launch is watched: without the mark by the end
// of the watch the start failed, with it the agent started.
func TestAHostThatClosedUnderTheWatch(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	d.LaunchWatch = time.Millisecond
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	row, id := res.SessionID, w.row(res.SessionID).claudeID
	c := w.client()
	require.NoError(t, c.Close())
	run := launchedRun{row: row, id: "r", of: db.SessionLaunch{Conversation: id}}

	require.ErrorIs(t, watchLaunch(context.Background(), d, c, run, agentkind.Kind(opencode.ID)), ErrRunNotMarked)
	assert.Equal(t, RunNotMarkedReason, w.row(row).agentError)
	require.NoError(t, w.db.StartHookPluginRun(row, id, time.Now()))
	require.NoError(t, watchLaunch(context.Background(), d, c, run, agentkind.Kind(opencode.ID)))
	assert.Empty(t, w.row(row).agentError)
}

// A run still on its way to the mark when the watch ends (a slow login
// profile) counts as started: the documented limit.
func TestARunThatIsNotYetMarkedAtTheEndOfTheWatchRuns(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	d.LaunchWatch = time.Millisecond
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	c := w.client()
	_, err = c.Launch(context.Background(), sessionhost.LaunchReq{Row: res.SessionID, Run: "r", Executable: "/bin/sh",
		Args: []string{"-c", "exec cat"}, Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath)})
	require.NoError(t, err)
	require.NoError(t, watchLaunch(context.Background(), d, c, launchedRun{row: res.SessionID, id: "r"}, agentkind.Kind(opencode.ID)))
	assert.Empty(t, w.row(res.SessionID).agentError)
}

// Files that cannot be written launch nothing: the row keeps its id and says
// why, without the content of any file. Once the cause is gone the next open
// launches it.
func TestPrepareFailureLaunchesNothing(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	tid := w.target("Ship it")
	blocked := filepath.Join(filepath.Dir(w.dbPath), "sessions")
	require.NoError(t, os.WriteFile(blocked, []byte("in the way"), 0o600))

	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	id := w.row(res.SessionID).claudeID
	err = Finish(context.Background(), d, res.SessionID, "folder", "", false)
	require.ErrorContains(t, err, "did not launch")
	r := w.row(res.SessionID)
	assert.True(t, strings.HasPrefix(r.agentError, "the session's files could not be prepared: "), r.agentError)
	assert.NotContains(t, r.agentError, "in the way")
	assert.True(t, r.failed)
	assert.Equal(t, id, r.claudeID)
	_, live := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
	assert.False(t, live)

	require.NoError(t, os.Remove(blocked))
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.Contains(t, w.stubFile("argv", res.SessionID), id)
}

// The Desktop's `launch-args --row` and a start of this process can prepare
// one row at once: both succeed and leave one complete folder, the row's id is
// untouched, and the agent starts once.
func TestPrepareSessionBesideAStart(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	r := w.row(res.SessionID)
	in := harness.PrepareInput{Workspace: filepath.Dir(w.dbPath), DBPath: w.dbPath, Row: res.SessionID, SessionID: r.claudeID, HookBinary: d.CLIPath}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { _, errs[i] = PrepareSession(context.Background(), r.kind, r.folder, in, w.wb) })
	}
	finish := Finish(context.Background(), d, res.SessionID, "folder", "", false)
	wg.Wait()
	require.NoError(t, finish)
	require.NoError(t, errors.Join(errs...))
	w.launched(res.SessionID)
	dir := w.sessionDir(res.SessionID)
	assert.Equal(t, dir+"\n"+r.claudeID, w.stubFile("env", res.SessionID))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"opencode.json", "plugins"}, names, "no half-written file is left")
	assert.FileExists(t, filepath.Join(dir, "plugins", "watchtower", "index.ts"))
	assert.Equal(t, r.claudeID, w.row(res.SessionID).claudeID)
}

// Neither a shell nor an agent without files of its own gets any.
func TestPrepareSession_NothingForTheOthers(t *testing.T) {
	ws := t.TempDir()
	for _, agent := range []string{"", "shell", "claude", "codex"} {
		env, err := PrepareSession(t.Context(), agent, ws, harness.PrepareInput{Workspace: ws, Row: 1, Brief: "the board"}, 1)
		require.NoError(t, err, agent)
		assert.Empty(t, env, agent)
		d := Deps{Brief: func(context.Context, *db.DB, BriefRequest) func() string {
			t.Errorf("a brief was built for %q", agent)
			return func() string { return "x" }
		}}
		assert.Empty(t, d.brief(t.Context(), 1, 1, agentkind.Kind(agent))())
	}
	entries, err := os.ReadDir(ws)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// With no OpenCode on the Mac the start is refused before anything is made:
// no row, no worktree, no branch, no session files. The next start, with
// OpenCode there, runs as if nothing happened.
func TestStartWithoutOpenCodeMakesNothing(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	found := d.LaunchArgs
	d.LaunchArgs = func(_ context.Context, agent agentkind.Kind, wb int64) (devpack.LaunchArgs, error) {
		h, err := harness.Lookup(harness.ID(agent))
		require.NoError(t, err)
		launcher, ok := harness.As[harness.CLILauncher](h)
		require.True(t, ok)
		return launcher.CLILaunchArgs(harness.Env{Overrides: map[harness.ID]harness.Override{
			h.ID(): {Binary: func() (string, error) { return "", nil }}}}, harness.SessionLaunch{CLI: w.dbPath, WorkbenchID: wb})
	}
	gitOut := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", w.folder}, args...)...).Output()
		require.NoError(t, err)
		return string(out)
	}
	branches, trees := gitOut("branch", "--all"), gitOut("worktree", "list", "--porcelain")
	tid := w.target("Ship it")
	for _, place := range []string{"folder", "worktree", "auto"} {
		_, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: place})
		var missing *handlers.AgentNotFoundError
		require.ErrorAs(t, err, &missing, place)
		assert.Equal(t, string(opencode.ID), missing.Agent)
	}
	var n int
	require.NoError(t, w.db.QueryRow(`SELECT count(*) FROM terminal_sessions`).Scan(&n))
	assert.Zero(t, n)
	assert.Equal(t, branches, gitOut("branch", "--all"))
	assert.Equal(t, trees, gitOut("worktree", "list", "--porcelain"))
	assert.NoDirExists(t, filepath.Join(filepath.Dir(w.dbPath), "sessions"))
	assert.Empty(t, w.list())

	d.LaunchArgs = found
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	w.launched(res.SessionID)
}

// An open of a session that runs finds the same run: nothing is prepared,
// marked or started again, and what the run's hooks wrote stays. (The same over
// a real session host is cmd's TestAnOpenKeepsAHostedRunAndItsState.)
func TestOpenCodeReopenKeepsTheLiveRun(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	tid := w.target("Ship it")
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	before := w.launched(res.SessionID)
	id := w.row(res.SessionID).claudeID
	at := time.Now().Add(time.Second)
	require.NoError(t, w.db.RecordHookPluginHeartbeat(res.SessionID, w.wb, id, at, ""))
	landed, err := w.db.SetTerminalAgentState(res.SessionID, w.wb, id, "working", at, "", nil, true, db.AgentOrder{})
	require.NoError(t, err)
	require.True(t, landed)

	again, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	assert.Equal(t, handlers.StartResult{SessionID: res.SessionID, State: StateRunning}, again)
	after := w.launched(res.SessionID)
	assert.Equal(t, before.Run, after.Run)
	assert.Equal(t, before.Launch, after.Launch)
	assert.Equal(t, "working", w.row(res.SessionID).agentState)
	assert.Equal(t, id, w.row(res.SessionID).claudeID)
	_, silent, err := db.SilentHookPlugin(context.Background(), w.db, res.SessionID)
	require.NoError(t, err)
	assert.False(t, silent)
}

// unlistedAgent is a launchable session agent under an id no AI provider has.
type unlistedAgent struct {
	harness.Harness
	harness.SessionAgent
}

func (unlistedAgent) ID() harness.ID { return "unlisted-agent" }
func (unlistedAgent) Caps() harness.Caps {
	return harness.Caps{Session: harness.SessionCaps{LaunchHooks: true, AppSessionID: true}}
}

// The provider policy is asked before anything else: a start of an agent that
// is no known AI provider is refused, and no row or file is made.
func TestStartRefusesAnUnknownProvider(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	h, err := harness.Resolve(opencode.ID, nil)
	require.NoError(t, err)
	sa, ok := harness.As[harness.SessionAgent](h)
	require.True(t, ok)
	t.Cleanup(harness.RegisterTemporary(unlistedAgent{h, sa}))
	d.DefaultAgent = func() agentkind.Kind { return "unlisted-agent" }
	_, err = Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.EqualError(t, err, `unknown AI provider "unlisted-agent"`)
	assert.NoDirExists(t, filepath.Join(filepath.Dir(w.dbPath), "sessions"))
	var n int
	require.NoError(t, w.db.QueryRow(`SELECT count(*) FROM terminal_sessions`).Scan(&n))
	assert.Zero(t, n)
}

// A start Watchman makes never runs an agent whose tool calls nothing checks
// against its limits: refused before the row exists, the agent named, and no
// other agent picked, whether it was asked for by name or is the default. The
// same start by the owner runs.
func TestWatchmanStartRefusesAnUnguardedAgent(t *testing.T) {
	opencodetest.Unguarded(t)
	w := newWorld(t)
	d := w.preparedDeps()
	watchman := WithWatchmanStart(context.Background())
	for _, agent := range []string{"", string(opencode.ID)} {
		_, err := Begin(watchman, d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it " + agent)), Agent: agent, Place: "folder"})
		var refusal *workbenchfolders.Refusal
		require.ErrorAs(t, err, &refusal, agent)
		assert.Equal(t, CodeAgentUnguarded, refusal.Code)
		assert.Equal(t, string(opencode.ID), refusal.Agent)
		// The owner's start for Watchman (the phone's) is refused the same.
		_, owners := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("For Watchman " + agent)),
			Agent: agent, Place: "folder", ForWatchman: true})
		assert.Equal(t, err, owners)
		// The check before a claim answers as the start does.
		assert.Equal(t, err, newPort(d, nil).CheckWatchmanStart(context.Background(), agent))
		assert.Contains(t, err.Error(), "Watchman can't start sessions of OpenCode: nothing checks OpenCode's tool calls")
		assert.NotContains(t, err.Error(), "another agent", "setting one does not help a request that names its agent")
	}
	var n int
	require.NoError(t, w.db.QueryRow(`SELECT count(*) FROM terminal_sessions`).Scan(&n))
	assert.Zero(t, n)
	assert.NoDirExists(t, filepath.Join(filepath.Dir(w.dbPath), "sessions"))

	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("By hand")), Place: "folder"})
	require.NoError(t, err)
	assert.Equal(t, string(opencode.ID), w.row(res.SessionID).kind)
	assert.False(t, IsWatchmanStart(context.Background()))
	assert.True(t, IsWatchmanStart(watchman))
}

// Watchman starts OpenCode as it starts the others, asked for by name or as
// the default.
func TestWatchmanStartTakesOpenCode(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	for _, agent := range []string{"", string(opencode.ID)} {
		require.NoError(t, newPort(d, nil).CheckWatchmanStart(context.Background(), agent))
		res, err := Begin(WithWatchmanStart(context.Background()), d,
			handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it " + agent)), Agent: agent, Place: "folder"})
		require.NoError(t, err, agent)
		assert.Equal(t, string(opencode.ID), w.row(res.SessionID).kind)
	}
}

// The check follows the default agent as it is set now, and leaves every
// other refusal to the start itself.
func TestCheckWatchmanStart(t *testing.T) {
	opencodetest.Unguarded(t)
	def := opencode.ID
	d := newWorld(t).preparedDeps()
	d.DefaultAgent = func() agentkind.Kind { return agentkind.Kind(def) }
	p := newPort(d, nil)
	require.Error(t, p.CheckWatchmanStart(context.Background(), ""))
	assert.NoError(t, p.CheckWatchmanStart(context.Background(), "claude"))
	assert.NoError(t, p.CheckWatchmanStart(context.Background(), "no-such-agent"))
	def = "claude"
	assert.NoError(t, p.CheckWatchmanStart(context.Background(), ""))
}

// A run that comes up after our last look, while our files are written: the
// host refuses ours and nothing is recorded as a failure. The brief on disk is
// then ours, whole, and the refused launch is answered as already running.
func TestALaunchRefusedAfterItsFilesAreWritten(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	d.Brief = func(context.Context, *db.DB, BriefRequest) func() string { return func() string { return "ours" } }
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	raced := false
	loginEnv := d.LoginEnv
	d.LoginEnv = func() map[string]string { // read while the files are made
		if !raced {
			raced = true
			_, err := w.client().Launch(context.Background(), sessionhost.LaunchReq{
				Row: res.SessionID, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
				Cwd: w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(w.dbPath),
			})
			assert.NoError(t, err)
		}
		if loginEnv == nil {
			return nil
		}
		return loginEnv()
	}
	require.ErrorIs(t, Finish(context.Background(), d, res.SessionID, "folder", "", false), ErrAlreadyLaunched)
	require.True(t, raced)
	run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), res.SessionID)
	require.True(t, ok)
	assert.Equal(t, "desktop-run", run.Run)
	assert.Empty(t, w.row(res.SessionID).agentError)
	b, err := os.ReadFile(filepath.Join(w.sessionDir(res.SessionID), "workbench-brief.md"))
	require.NoError(t, err)
	assert.Equal(t, "ours\n", string(b))
}

// The brief takes seconds at worst: no other start of the workbench waits for
// it on the placement lock.
func TestTheBriefIsBuiltBeforeThePlacementLock(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	var order []string
	d.Brief = func(context.Context, *db.DB, BriefRequest) func() string {
		order = append(order, "brief")
		return func() string { return "x" }
	}
	stubPlacementLock(t, func(ctx context.Context, path string) (func(), error) {
		order = append(order, "lock")
		return fsutil.LockFile(ctx, path)
	})
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Place: "folder"})
	require.NoError(t, err)
	order = nil
	require.NoError(t, Finish(context.Background(), d, res.SessionID, "folder", "", false))
	w.launched(res.SessionID)
	assert.Equal(t, []string{"brief", "lock"}, order)
}

// The text is made once the row has its folder: a session worktree's own
// rules can differ from those of the folder the row was created with.
func TestTheBriefIsFinishedInTheSessionsFolder(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	folder := func(row int64) (path string) {
		assert.NoError(t, w.db.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ?`, row).Scan(&path))
		return path
	}
	var before, after string
	d.Brief = func(_ context.Context, _ *db.DB, r BriefRequest) func() string {
		before = folder(r.Row)
		return func() string { after = folder(r.Row); return "x" }
	}
	moved := t.TempDir()
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it")), Dir: moved})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.NotEqual(t, moved, before, "the case needs a row that moves")
	assert.Equal(t, moved, after)
}

// Every launch hands the agent a new workbench brief of its own row; an
// earlier launch's never stays. Opening the running session builds none.
func TestStartWritesTheBrief(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	var asked []BriefRequest
	d.Brief = func(_ context.Context, database *db.DB, r BriefRequest) func() string {
		assert.Same(t, w.db, database)
		asked = append(asked, r)
		text := "brief " + strconv.Itoa(len(asked))
		return func() string { return text }
	}
	tid := w.target("Ship it")
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	w.launched(res.SessionID)
	file := filepath.Join(w.sessionDir(res.SessionID), "workbench-brief.md")
	brief := func() string {
		b, err := os.ReadFile(file)
		require.NoError(t, err)
		return string(b)
	}
	assert.Equal(t, "brief 1\n", brief())
	assert.NotContains(t, w.stubFile("argv", res.SessionID), "brief 1", "never in the prompt")

	w.reapAll()
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	w.launched(res.SessionID)
	assert.Equal(t, "brief 2\n", brief())
	r := BriefRequest{Workbench: w.wb, Row: res.SessionID, Agent: string(opencode.ID)}
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	assert.Equal(t, "brief 2\n", brief())
	assert.Equal(t, []BriefRequest{r, r}, asked)
}
