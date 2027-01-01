package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionhost/sessionhosttest"
	"watchtower/internal/sessionstart"
	"watchtower/internal/workbenchfolders"
)

// sessionHostForTest serves an in-process session-host on a short socket,
// set as WATCHTOWER_SESSION_HOST_SOCKET; hosted process groups are killed
// and reaped before it stops. The login shell is a stub that sleeps.
func sessionHostForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "csh")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "h.sock")
	l, err := sessionhost.Listen(socket)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sessionhost.NewServer(sessionhost.Options{}).Serve(ctx, l)
	}()
	t.Cleanup(func() { cancel(); <-done })
	t.Cleanup(func() { sessionhosttest.ReapSessions(t, socket) })
	t.Setenv(sessionhost.SocketEnv, socket)
	// The stub records its arguments and the first prompt it was handed
	// (WATCHTOWER_FIRST_PROMPT) in args.txt beside the socket, then sleeps.
	shell := filepath.Join(dir, "loginshell")
	require.NoError(t, os.WriteFile(shell, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" \"$WATCHTOWER_FIRST_PROMPT\" > \""+
		filepath.Join(dir, "args.tmp")+"\" && mv \""+filepath.Join(dir, "args.tmp")+"\" \""+
		filepath.Join(dir, "args.txt")+"\"\nexec /bin/sleep 30\n"), 0o700))
	prev, prevWatch := workbenchSessionShell, finishLaunchWatch
	// No launch watch: this test is about the brief, and a watch of a stub
	// that keeps running would only wait the watch out.
	workbenchSessionShell, finishLaunchWatch = shell, 0
	t.Cleanup(func() { workbenchSessionShell, finishLaunchWatch = prev, prevWatch })
	return socket
}

func runSession(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := runWorkbench(t, append([]string{"session"}, args...)...)
	resetSetFlags(workbenchSessionCmd.Commands()...)
	sessionFlagWorkbench, sessionFlagTarget, sessionFlagSession = 0, 0, 0
	sessionFlagAgent, sessionFlagPlace, sessionFlagJSON = "", "auto", false
	sessionFlagTitle, sessionFlagAutomationRun, sessionFlagBriefStdin = "", 0, false
	sessionFlagFolder, sessionFlagParent, sessionFlagTargetInherited = "", 0, false
	sessionFlagAgentBrief = false
	return out, err
}

// spawnedFinishes replaces the detached finish with a record of its
// arguments (and the brief, after a "|", when one is handed on).
func spawnedFinishes(t *testing.T) *[]string {
	t.Helper()
	var got []string
	prev := workbenchSessionFinishSpawn
	workbenchSessionFinishSpawn = func(id int64, place, brief string) error {
		line := strconv.FormatInt(id, 10) + " " + place
		if brief != "" {
			line += "|" + brief
		}
		got = append(got, line)
		return nil
	}
	t.Cleanup(func() { workbenchSessionFinishSpawn = prev })
	return &got
}

// Instant start (#942): start answers at once with the row starting in the
// workbench folder and nothing launched; the detached finish launches it
// (running in the host); stop stops and forgets it. Pinned keys.
func TestWorkbenchSessionStartJSONKeys(t *testing.T) {
	database := writeActionsConfig(t)
	folder := t.TempDir()
	wb, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	socket := sessionHostForTest(t)
	spawned := spawnedFinishes(t)

	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json")
	require.NoError(t, err, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	assert.Equal(t, sorted("ok", "session_id", "state", "folder_path", "worktree_branch", "folder_id", "folder", "place", "worktree"),
		keysOf(m))
	assert.Equal(t, true, m["ok"])
	assert.Equal(t, "starting", m["state"])
	assert.Equal(t, "", m["worktree_branch"])
	assert.Equal(t, "auto", m["place"])
	assert.Equal(t, "", m["worktree"])
	home, err := database.HomeFolder(context.Background(), wb)
	require.NoError(t, err)
	assert.Equal(t, float64(home.ID), m["folder_id"], "the home folder by default")
	assert.Equal(t, home.Name, m["folder"])
	sid := int64(m["session_id"].(float64))
	assert.Equal(t, []string{strconv.FormatInt(sid, 10) + " auto"}, *spawned)

	c, err := sessionhost.Dial(context.Background(), socket)
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	list, err := c.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, list, "nothing launched before start answered")

	_, err = runSession(t, "finish", "--session", strconv.FormatInt(sid, 10), "--place", "auto")
	require.NoError(t, err)
	list, err = c.List(context.Background())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, sid, list[0].Row)
	assert.False(t, list[0].Exited, "running")

	out, err = runSession(t, "stop", "--session", strconv.FormatInt(sid, 10), "--json")
	require.NoError(t, err, out)
	m = nil
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	assert.Equal(t, sorted("session_id", "stopped"), keysOf(m))
	assert.Equal(t, true, m["stopped"])
	list, err = c.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, list, "stopped and forgotten")
}

// A finish whose launch is refused leaves the row failed with its reason.
func TestWorkbenchSessionFinishRecordsAFailedLaunch(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)
	workbenchSessionShell = "/nonexistent/shell" // restored by sessionHostForTest's cleanup
	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json")
	require.NoError(t, err, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	sid := strconv.FormatInt(int64(m["session_id"].(float64)), 10)
	_, err = runSession(t, "finish", "--session", sid)
	require.Error(t, err)
	var state, failure string
	require.NoError(t, database.QueryRow(`SELECT agent_state, agent_error FROM terminal_sessions WHERE id = ?`, sid).Scan(&state, &failure))
	assert.Equal(t, "waiting", state)
	assert.Contains(t, failure, "launch refused: ")
}

// Under an agent marker only the caller's own workbench: another
// workbench's session is refused, start and stop alike, and a marker with
// no terminal session is refused outright.
func TestWorkbenchSessionRefusesAnotherWorkbenchUnderAnAgent(t *testing.T) {
	database := writeActionsConfig(t)
	own, err := database.CreateWorkbench("own", t.TempDir())
	require.NoError(t, err)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	insert := func(wb int64) int64 {
		res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'codex', 's', '/tmp/x')`, wb)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	caller, foreign := insert(own), insert(other)
	sessionHostForTest(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(caller, 10))

	_, err = runSession(t, "start", "--workbench", strconv.FormatInt(other, 10), "--json")
	require.ErrorContains(t, err, "only its own workbench")
	_, err = runSession(t, "stop", "--session", strconv.FormatInt(foreign, 10), "--json")
	require.ErrorContains(t, err, "only its own workbench")
	out, err := runSession(t, "stop", "--session", strconv.FormatInt(caller, 10), "--json")
	require.NoError(t, err, "its own workbench's session (not running: a no-op)")
	assert.Contains(t, out, `"stopped"`)

	require.NoError(t, os.Unsetenv(terminalSessionEnv))
	t.Setenv("CLAUDECODE", "1")
	_, err = runSession(t, "start", "--workbench", strconv.FormatInt(own, 10), "--json")
	require.ErrorContains(t, err, "under an AI agent")
}

// The Desktop's starts (Go hub 3 Task 8): --title and --automation-run land
// on the row, the brief comes on stdin (never argv) and is handed to the
// detached finish, which launches with it.
func TestWorkbenchSessionStartTitleRunAndBriefFromStdin(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO automations (slug, scope, path) VALUES ('a', 'personal', '/p/a.md')`)
	require.NoError(t, err)
	aid, _ := res.LastInsertId()
	res, err = database.Exec(`INSERT INTO automation_runs (automation_id, trigger, status) VALUES (?, 'manual', 'running')`, aid)
	require.NoError(t, err)
	run, _ := res.LastInsertId()
	sessionHostForTest(t)
	spawned := spawnedFinishes(t)

	rootCmd.SetIn(strings.NewReader("sweep the board\n"))
	t.Cleanup(func() { rootCmd.SetIn(nil) })
	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--place", "folder",
		"--title", "Nightly sweep", "--automation-run", strconv.FormatInt(run, 10), "--brief-stdin", "--json")
	require.NoError(t, err, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	sid := int64(m["session_id"].(float64))
	assert.Equal(t, []string{strconv.FormatInt(sid, 10) + " folder|sweep the board\n"}, *spawned)
	var title string
	var stored int64
	require.NoError(t, database.QueryRow(`SELECT title, automation_run_id FROM terminal_sessions WHERE id = ?`, sid).
		Scan(&title, &stored))
	assert.Equal(t, "Nightly sweep", title)
	assert.Equal(t, run, stored)
	assert.Equal(t, sessionfeed.PromptHash("sweep the board"), startPromptHash(t, database, sid))
}

func startPromptHash(t *testing.T, database *db.DB, id int64) string {
	t.Helper()
	var hash sql.NullString
	require.NoError(t, database.QueryRow(`SELECT start_prompt_sha256 FROM terminal_sessions WHERE id = ?`, id).Scan(&hash))
	return hash.String
}

// The row keeps the hash of a brief an agent wrote, and nothing of one the
// owner wrote.
func TestWorkbenchSessionStart_KeepsTheHashOfAnAgentsBrief(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)
	t.Cleanup(func() { rootCmd.SetIn(nil) })
	start := func(args ...string) string {
		t.Helper()
		rootCmd.SetIn(strings.NewReader("add the filters\n"))
		out, err := runSession(t, append([]string{"start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json"}, args...)...)
		require.NoError(t, err, out)
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &m), out)
		return startPromptHash(t, database, int64(m["session_id"].(float64)))
	}
	assert.Equal(t, sessionfeed.PromptHash("add the filters"), start("--brief-stdin", "--agent-brief"))
	assert.Empty(t, start("--brief-stdin"), "the owner's own start")

	_, err = runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent-brief")
	require.ErrorContains(t, err, "--agent-brief needs --brief-stdin")
}

// A finish reads its brief from stdin with --brief-stdin.
func TestWorkbenchSessionFinishReadsTheBriefFromStdin(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	socket := sessionHostForTest(t)
	spawnedFinishes(t)
	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json")
	require.NoError(t, err, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	sid := int64(m["session_id"].(float64))

	rootCmd.SetIn(strings.NewReader("sweep the board"))
	t.Cleanup(func() { rootCmd.SetIn(nil) })
	_, err = runSession(t, "finish", "--session", strconv.FormatInt(sid, 10), "--brief-stdin")
	require.NoError(t, err)
	c, err := sessionhost.Dial(context.Background(), socket)
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	list, err := c.List(context.Background())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, sid, list[0].Row)
	args := filepath.Join(filepath.Dir(socket), "args.txt")
	waitFor(t, "the stub's args", func() bool { _, err := os.Stat(args); return err == nil })
	b, err := os.ReadFile(args)
	require.NoError(t, err)
	assert.Contains(t, string(b), "sweep the board", "the brief reached the launch")
}

// A missing agent before any row: the pinned class on stdout and exit 3
// (sessionstart.AgentNotFoundExit), nothing written.
func TestWorkbenchSessionStartAnswersAgentNotFound(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	sessionHostForTest(t)
	spawned := spawnedFinishes(t)
	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "codex", "--json")
	var exit *exitCodeError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 3, exit.code)
	assert.JSONEq(t, `{"error":"agent_not_found","agent":"codex"}`, out)
	assert.Empty(t, *spawned)
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&n))
	assert.Zero(t, n)
}

// An agent that exits 127 at once: the finish's launch watch records
// "<agent> was not found" on the row.
func TestWorkbenchSessionFinishRecordsAMissingAgent(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	socket := sessionHostForTest(t)
	spawnedFinishes(t)
	missing := filepath.Join(filepath.Dir(socket), "exit127")
	require.NoError(t, os.WriteFile(missing, []byte("#!/bin/sh\nexit 127\n"), 0o700))
	workbenchSessionShell = missing // restored by sessionHostForTest's cleanup
	// The stub exits 127 at once, and the watch ends on that exit: it gets
	// no window short enough for a loaded machine to miss it (a watch that
	// never sees the exit hangs the run into go test's -timeout).
	finishLaunchWatch = time.Hour
	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json")
	require.NoError(t, err, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	sid := strconv.FormatInt(int64(m["session_id"].(float64)), 10)
	_, err = runSession(t, "finish", "--session", sid)
	require.Error(t, err)
	var failure string
	require.NoError(t, database.QueryRow(`SELECT agent_error FROM terminal_sessions WHERE id = ?`, sid).Scan(&failure))
	assert.Equal(t, "claude was not found", failure)
}

// --folder (by name) and --parent reach the row and the answer; the finish
// is handed the same place.
func TestWorkbenchSessionStartInAFolderWithAParent(t *testing.T) {
	database := writeActionsConfig(t)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	hub, err := workbenchfolders.Add(ctx, database, wb, t.TempDir(), workbenchfolders.AddedByOwner, nil)
	require.NoError(t, err)
	_, err = devpack.InstallStateHooks(hub.FolderPath, "/usr/local/bin/watchtower", wb)
	require.NoError(t, err)
	parent, err := database.CreateTerminalSession(ctx, db.NewTerminalSession{WorkbenchID: wb, Kind: "codex", Title: "p", FolderPath: "/x"})
	require.NoError(t, err)
	sessionHostForTest(t)
	spawned := spawnedFinishes(t)

	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude",
		"--folder", strings.ToUpper(hub.Name), "--parent", strconv.FormatInt(parent, 10), "--place", "worktree", "--json")
	require.NoError(t, err, out)
	var got sessionStartOutput
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.Equal(t, sessionStartOutput{OK: true, SessionID: got.SessionID, State: "starting", FolderPath: hub.FolderPath,
		FolderID: hub.ID, Folder: hub.Name, Place: "worktree"}, got)
	assert.Equal(t, []string{strconv.FormatInt(got.SessionID, 10) + " worktree"}, *spawned)
	var folderID, parentID int64
	require.NoError(t, database.QueryRow(`SELECT workbench_folder_id, parent_session_id FROM terminal_sessions WHERE id = ?`,
		got.SessionID).Scan(&folderID, &parentID))
	assert.Equal(t, hub.ID, folderID)
	assert.Equal(t, parent, parentID)
}

// --target-inherited reaches the row; without a target and a parent it is a
// usage error.
func TestWorkbenchSessionStartWithAnInheritedTarget(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	folder, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	_, err = devpack.InstallStateHooks(folder.FolderPath, "/usr/local/bin/watchtower", wb)
	require.NoError(t, err)
	target := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "Export")
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	parent, err := database.CreateTerminalSession(context.Background(), db.NewTerminalSession{WorkbenchID: wb, Kind: "codex", Title: "p", FolderPath: "/x", TargetID: target})
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)

	_, err = runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--target-inherited", "--json")
	require.ErrorContains(t, err, "--target-inherited needs --target and --parent")
	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json",
		"--target", strconv.FormatInt(target, 10), "--parent", strconv.FormatInt(parent, 10), "--target-inherited")
	require.NoError(t, err, out)
	var inherited []int
	rows, err := database.Query(`SELECT target_inherited FROM terminal_sessions WHERE target_id = ? ORDER BY id`, target)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var n int
		require.NoError(t, rows.Scan(&n))
		inherited = append(inherited, n)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []int{0, 1}, inherited)
}

// start_session of an armed session whose target was cleared after the tool
// read it: the helper takes no target. The CLI marks that start as Watchman's,
// which does not make it a restart that keeps the target as its own.
func TestWorkbenchSessionStartFromAnArmedCallerWithoutItsTarget(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	folder, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	_, err = devpack.InstallStateHooks(folder.FolderPath, "/usr/local/bin/watchtower", wb)
	require.NoError(t, err)
	target := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "Export")
	caller, err := database.CreateTerminalSession(context.Background(), db.NewTerminalSession{WorkbenchID: wb, Kind: "codex", Title: "p", FolderPath: "/x"})
	require.NoError(t, err)
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: caller, ArmedAt: time.Now(), ArmedBy: "cli"}))
	sessionHostForTest(t)
	spawnedFinishes(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(caller, 10))

	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "claude", "--json",
		"--target", strconv.FormatInt(target, 10), "--parent", strconv.FormatInt(caller, 10), "--target-inherited")
	require.NoError(t, err, out)
	var got sessionStartOutput
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	var bound sql.NullInt64
	var inherited int
	require.NoError(t, database.QueryRow(`SELECT target_id, target_inherited FROM terminal_sessions WHERE id = ?`, got.SessionID).Scan(&bound, &inherited))
	assert.False(t, bound.Valid, "target #%d", bound.Int64)
	assert.Zero(t, inherited)
}

// A refused start answers ok:false with its code (spec D42), exit 1, and
// writes no row.
func TestWorkbenchSessionStartRefusalJSON(t *testing.T) {
	database := writeActionsConfig(t)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	hub, err := workbenchfolders.Add(ctx, database, wb, t.TempDir(), workbenchfolders.AddedByOwner, nil)
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)

	for _, c := range []struct{ folder, code, text string }{
		{hub.Name, "not_installed", "not_installed: Install Watchtower in " + hub.Name + " first"},
		{"no-such-folder", "not_found", "not_found: no-such-folder is not a folder of workbench " + strconv.FormatInt(wb, 10) + "."},
	} {
		out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--folder", c.folder, "--json")
		var ec *exitCodeError
		require.ErrorAs(t, err, &ec, out)
		assert.Equal(t, 1, ec.code)
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &m), out)
		assert.Equal(t, map[string]any{"ok": false, "error_code": c.code, "error": c.text}, m, "no success fields")
	}
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&n))
	assert.Zero(t, n)
}

// A session Watchman is armed on is Watchman: a start it asks for of an
// agent nothing guards is refused, the agent named, no row written. The
// same start from an unarmed session is not refused for it.
func TestWorkbenchSessionStartFromAWatchmanSessionRefusesAnUnguardedAgent(t *testing.T) {
	// The view of the shipped registry comes back for the last start.
	restore := agentkind.KeepView()
	opencodetest.Unguarded(t)
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'claude', 'acme', ?, 'sid-caller')`, wb, t.TempDir())
	require.NoError(t, err)
	caller, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-01T10:00:00Z', 'cli')`, caller)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(caller, 10))

	out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "opencode", "--json")
	var ec *exitCodeError
	require.ErrorAs(t, err, &ec, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	assert.Equal(t, sessionstart.CodeAgentUnguarded, m["error_code"])
	assert.Contains(t, m["error"], "Watchman can't start sessions of OpenCode: nothing checks OpenCode's tool calls")
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&n))
	assert.Equal(t, 1, n, "only the caller's row")

	view := agentkind.KeepView()
	restore()
	out, err = runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "opencode", "--json")
	assert.NotContains(t, out, sessionstart.CodeAgentUnguarded, "OpenCode as shipped: %v", err)
	view()

	_, err = database.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	out, err = runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", "opencode", "--json")
	assert.NotContains(t, out, sessionstart.CodeAgentUnguarded, err)
}
