package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	_ "watchtower/internal/harness/all"
	"watchtower/internal/workbenchfiles"
)

// startWorld is the session host and the CLI as start_session sees them:
// runs are the sessions in the host; every start is recorded and answered
// with answer (default: a started row 99 in folder "hub").
type startWorld struct {
	runs   map[int64]bool
	args   [][]string
	briefs []string
	answer func() ([]byte, error)
}

func newStartWorld() *startWorld { return &startWorld{runs: map[int64]bool{}} }

func (w *startWorld) deps() SessionDeps {
	return SessionDeps{
		Runs: func(context.Context) (map[int64]bool, error) { return w.runs, nil },
		StartSession: func(_ context.Context, args []string, brief string) ([]byte, error) {
			w.args = append(w.args, args)
			w.briefs = append(w.briefs, brief)
			if w.answer != nil {
				return w.answer()
			}
			return []byte(`{"ok":true,"session_id":99,"state":"starting","folder_path":"/x","worktree_branch":"",` +
				`"folder_id":7,"folder":"hub","place":"auto","worktree":""}`), nil
		},
	}
}

func startRegistry(t *testing.T, d *db.DB, caller int64, deps SessionDeps) *Registry {
	t.Helper()
	reg := New(d)
	env := func() string { return strconv.FormatInt(caller, 10) }
	for _, tool := range workbenchTools(WorkbenchDeps{Files: workbenchfiles.New(t.TempDir()), Sessions: deps}, env) {
		require.NoError(t, reg.Register(tool))
	}
	return reg
}

// flag is the value after name in args, "" when absent.
func flag(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

// childOf seeds a session of workbench wb under parent (0 = a root).
func childOf(t *testing.T, d *db.DB, wb, parent int64) int64 {
	t.Helper()
	id := seedTerminalSession(t, d, wb)
	if parent != 0 {
		_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
		require.NoError(t, err)
	}
	// A session that reported once is past its start: live only in the host.
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, id)
	require.NoError(t, err)
	return id
}

func TestStartSessionRunsInTheNamedFolder(t *testing.T) {
	fx := newWorkbenchFixture(t)
	hub := addBenchFolder(t, fx.d, fx.a, "hub")
	caller := childOf(t, fx.d, fx.a, 0)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, caller, w.deps())

	out := mustApply(t, reg, fx.a, "start_session", `{"folder":"HUB","brief":"Write the tests.","reason":"parallel work"}`)
	assert.Equal(t, map[string]any{"session_id": float64(99), "folder": "hub", "place": "auto", "worktree": ""}, out)
	require.Len(t, w.args, 1)
	args := w.args[0]
	assert.Equal(t, strconv.FormatInt(hub.ID, 10), flag(args, "--folder"), "the folder goes by its id: %v", args)
	assert.Equal(t, strconv.FormatInt(caller, 10), flag(args, "--parent"))
	assert.Equal(t, strconv.FormatInt(fx.a, 10), flag(args, "--workbench"))
	assert.Contains(t, args, "--brief-stdin")
	assert.Contains(t, args, "--agent-brief")
	assert.Contains(t, args, "--json")
	assert.Empty(t, flag(args, "--target"))

	// By path, with a title and a target of the board.
	mustApply(t, reg, fx.a, "start_session", fmt.Sprintf(`{"folder":%q,"brief":"b","title":"API tests","target_id":%d,"reason":"r"}`,
		hub.FolderPath, fx.aTarget))
	args = w.args[1]
	assert.Equal(t, strconv.FormatInt(hub.ID, 10), flag(args, "--folder"))
	assert.Equal(t, "API tests", flag(args, "--title"))
	assert.Equal(t, strconv.FormatInt(fx.aTarget, 10), flag(args, "--target"))

	// Refusals before any start: an unknown or removed folder, another
	// board's target, no calling session.
	_, err := fx.d.Exec(`UPDATE workbench_folders SET removed_at = '2026-11-18T00:00:00Z' WHERE id = ?`, hub.ID)
	require.NoError(t, err)
	for _, c := range []struct{ args, want string }{
		{`{"folder":"site","brief":"b","reason":"r"}`, "not_found: site is not a folder of workbench"},
		{fmt.Sprintf(`{"folder":%q,"brief":"b","reason":"r"}`, hub.FolderPath), "folder_removed: hub was removed from the bench."},
		{fmt.Sprintf(`{"folder":"%d","brief":"b","target_id":%d,"reason":"r"}`, hub.ID, fx.bTarget), "folder_removed: "},
		{`{"folder":"hub","brief":"  ","reason":"r"}`, "brief is required"},
		{`{"folder":"hub","brief":"b","agent":"gpt","reason":"r"}`, `invalid agent "gpt"`},
	} {
		_, err := proposeIn(t, reg, fx.a, "start_session", c.args)
		require.Error(t, err, c.args)
		assert.Contains(t, refusal(t, err), c.want, c.args)
	}
	home, err := fx.d.HomeFolder(context.Background(), fx.a)
	require.NoError(t, err)
	_, err = proposeIn(t, reg, fx.a, "start_session", fmt.Sprintf(`{"folder":%q,"brief":"b","target_id":%d,"reason":"r"}`,
		home.Name, fx.bTarget))
	assert.Contains(t, refusal(t, err), "is not in this workbench")
	outside := startRegistry(t, fx.d, 0, w.deps())
	_, err = proposeIn(t, outside, fx.a, "start_session", fmt.Sprintf(`{"folder":%q,"brief":"b","reason":"r"}`, home.Name))
	assert.Equal(t, "start_session needs a Watchtower terminal session", refusal(t, err))
	assert.Len(t, w.args, 2, "a refused call starts nothing")
}

// The agent argument's schema text names every agent a start may pick.
func TestStartSessionSchemaNamesTheAgents(t *testing.T) {
	schema := NewStartSession(nil, SessionDeps{}).InputSchema
	require.Contains(t, schema.Properties, "agent")
	assert.Equal(t, agentkind.LaunchChoices("or")+" (default: this session's agent)", schema.Properties["agent"].Description)
}

func TestStartSessionBriefStartsWithTheHeader(t *testing.T) {
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	caller := childOf(t, fx.d, fx.a, 0)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET title = 'API' WHERE id = ?`, caller)
	require.NoError(t, err)
	home, err := fx.d.HomeFolder(context.Background(), fx.a)
	require.NoError(t, err)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, caller, w.deps())

	mustApply(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"  Write the tests.\n","reason":"r"}`)
	require.Len(t, w.briefs, 1)
	id := strconv.FormatInt(caller, 10)
	assert.Equal(t, "You are a sub-session of #"+id+" “API” (folder "+home.Name+"). Message it with send_to_session("+id+
		", …). When done, call finish_session — your summary is sent to #"+id+".\n\nWrite the tests.", w.briefs[0])
}

func TestStartSessionDefaultsToTheCallersAgent(t *testing.T) {
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	caller := childOf(t, fx.d, fx.a, 0)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?`, caller)
	require.NoError(t, err)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, caller, w.deps())

	mustApply(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
	mustApply(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","agent":"claude","reason":"r"}`)
	require.Len(t, w.args, 2)
	assert.Equal(t, "codex", flag(w.args[0], "--agent"))
	assert.Equal(t, "claude", flag(w.args[1], "--agent"))
}

// Spec §6.5: sub-sessions nest at most three deep.
func TestLimitDepthThree(t *testing.T) {
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	root := childOf(t, fx.d, fx.a, 0)
	c1 := childOf(t, fx.d, fx.a, root)
	c2 := childOf(t, fx.d, fx.a, c1)
	c3 := childOf(t, fx.d, fx.a, c2)
	w := newStartWorld()

	mustApply(t, startRegistry(t, fx.d, c2, w.deps()), fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
	_, err := proposeIn(t, startRegistry(t, fx.d, c3, w.deps()), fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
	require.Error(t, err)
	assert.Equal(t, fmt.Sprintf("limit: sub-sessions nest at most 3 deep; #%d is 3 deep under #%d.", c3, root), refusal(t, err))
	assert.Len(t, w.args, 1, "a refused start never reaches the CLI")
}

// Review Focus 5: the six-per-root limit counts every level of the tree,
// grandchildren included, and only live (or starting) sessions; a chain
// that lost its middle splits into two trees.
func TestLimitCountsTheWholeTree(t *testing.T) {
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	root := childOf(t, fx.d, fx.a, 0)
	mid := childOf(t, fx.d, fx.a, root)
	sibling := childOf(t, fx.d, fx.a, root)
	g1 := childOf(t, fx.d, fx.a, mid)
	g2 := childOf(t, fx.d, fx.a, mid)
	g3 := childOf(t, fx.d, fx.a, mid)
	stopped := childOf(t, fx.d, fx.a, mid)
	starting := seedTerminalSession(t, fx.d, fx.a) // no state yet, created just now
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, g1, starting)
	require.NoError(t, err)
	w := newStartWorld()
	for _, id := range []int64{root, mid, sibling, g1, g2, g3} {
		w.runs[id] = true
	}
	_ = stopped // reported once, not in the host: not live

	want := fmt.Sprintf("limit: 6 sub-sessions are live under #%d", root)
	for _, caller := range []int64{root, sibling, g3} {
		_, err := proposeIn(t, startRegistry(t, fx.d, caller, w.deps()), fx.a, "start_session",
			`{"folder":"hub","brief":"b","reason":"r"}`)
		require.Error(t, err)
		assert.Equal(t, want, refusal(t, err), "caller #%d", caller)
	}
	assert.Empty(t, w.args)

	// A start that failed (its state written) or one long past its start
	// window is not live: five left, the next start passes.
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, starting)
	require.NoError(t, err)
	mustApply(t, startRegistry(t, fx.d, sibling, w.deps()), fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)

	// The middle is deleted: its children lose their parent (ON DELETE SET
	// NULL) and form trees of their own; root's tree is sibling alone.
	delete(w.runs, mid)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET parent_session_id = NULL WHERE parent_session_id = ?`, mid)
	require.NoError(t, err)
	_, err = fx.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, mid)
	require.NoError(t, err)
	n, err := liveUnder(context.Background(), fx.d, func(_ context.Context, id int64) (bool, error) { return w.runs[id], nil }, root)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	gotRoot, depth, err := rootOf(context.Background(), fx.d, starting)
	require.NoError(t, err)
	assert.Equal(t, g1, gotRoot, "a grandchild whose parent is gone counts under the new root, never the old one")
	assert.Equal(t, 1, depth)
}

// Spec §7 "sub-session start": a host that cannot be reached leaves no row
// and the tool's result carries the start's error; a refusal of the start
// (here not_installed) is the model-facing error as the CLI wrote it.
func TestStartSessionHostDownReturnsTheError(t *testing.T) {
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	caller := childOf(t, fx.d, fx.a, 0)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, caller, w.deps())

	w.answer = func() ([]byte, error) {
		return nil, errors.New("exit status 1: Error: the session host is not running: dial unix: no such file")
	}
	rc, err := proposeIn(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "the session host is not running")

	// A refusal of the start is the receipt's error as the CLI wrote it.
	for _, c := range []struct{ out, want string }{
		{`{"ok":false,"error_code":"not_installed","error":"not_installed: Install Watchtower in hub first"}`,
			"not_installed: Install Watchtower in hub first"},
		{`{"error":"agent_not_found","agent":"codex"}`, "agent_not_found: codex is not installed on this Mac."},
	} {
		w.answer = func() ([]byte, error) { return []byte(c.out), errors.New("exit status 1") }
		rc, err := proposeIn(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Equal(t, c.want, rc.Error)
	}

	// No session host in this process: refused before any start.
	_, err = proposeIn(t, startRegistry(t, fx.d, caller, SessionDeps{}), fx.a, "start_session",
		`{"folder":"hub","brief":"b","reason":"r"}`)
	require.Error(t, err)
	assert.Equal(t, "the session host cannot be reached from this process", err.Error())
	assert.Len(t, w.args, 3)
}

// armedCaller is a calling session on fx.aTarget, a bench folder "hub" and,
// when armed, the target handed to Watchman.
func armedCaller(t *testing.T, fx workbenchFixture, armed bool) (caller int64, w *startWorld, reg *Registry) {
	t.Helper()
	addBenchFolder(t, fx.d, fx.a, "hub")
	caller = childOf(t, fx.d, fx.a, 0)
	launchedFor(t, fx.d, caller, fx.aTarget)
	if armed {
		require.NoError(t, fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: fx.aTarget, ArmedAt: time.Now(), ArmedBy: "cli"}))
	}
	w = newStartWorld()
	return caller, w, startRegistry(t, fx.d, caller, w.deps())
}

const plainStart = `{"folder":"hub","brief":"b","reason":"r"}`

// Watchman manager D16: a helper session a covered session starts without a
// target is started on its parent's.
func TestStartSession_ArmedParentBindsChild(t *testing.T) {
	fx := newWorkbenchFixture(t)
	_, w, reg := armedCaller(t, fx, true)
	before := countWorkbenchTargets(t, fx.d, fx.a)

	mustApply(t, reg, fx.a, "start_session", plainStart)
	require.Len(t, w.args, 1)
	assert.Equal(t, strconv.FormatInt(fx.aTarget, 10), flag(w.args[0], "--target"))
	assert.Contains(t, w.args[0], "--target-inherited")
	assert.Equal(t, before, countWorkbenchTargets(t, fx.d, fx.a), "no new target")
}

// A parent handed over by itself, its target under no armed one: the target
// would add nothing to the cover the helper has through its parent, so it
// starts without one.
func TestStartSession_ParentArmedAloneBindsNothing(t *testing.T) {
	fx := newWorkbenchFixture(t)
	caller, w, reg := armedCaller(t, fx, false)
	require.NoError(t, fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: caller, ArmedAt: time.Now(), ArmedBy: "cli"}))
	armed, err := fx.d.WatchmanSessionArmed(caller)
	require.NoError(t, err)
	require.True(t, armed)

	mustApply(t, reg, fx.a, "start_session", plainStart)
	require.Len(t, w.args, 1)
	assert.NotContains(t, w.args[0], "--target")
	assert.NotContains(t, w.args[0], "--target-inherited")
}

func TestStartSession_UnarmedParentDoesNot(t *testing.T) {
	fx := newWorkbenchFixture(t)
	_, w, reg := armedCaller(t, fx, false)

	mustApply(t, reg, fx.a, "start_session", plainStart)
	require.Len(t, w.args, 1)
	assert.NotContains(t, w.args[0], "--target")
}

func TestStartSession_ExplicitTargetWins(t *testing.T) {
	fx := newWorkbenchFixture(t)
	_, w, reg := armedCaller(t, fx, true)
	own := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Hub endpoint")

	mustApply(t, reg, fx.a, "start_session", fmt.Sprintf(`{"folder":"hub","brief":"b","target_id":%d,"reason":"r"}`, own))
	require.Len(t, w.args, 1)
	assert.Equal(t, strconv.FormatInt(own, 10), flag(w.args[0], "--target"))
	assert.NotContains(t, w.args[0], "--target-inherited")

	mustApply(t, reg, fx.a, "start_session", fmt.Sprintf(`{"folder":"hub","brief":"b","target_id":%d,"reason":"r"}`, fx.aTarget))
	require.Len(t, w.args, 2)
	assert.NotContains(t, w.args[1], "--target-inherited", "the parent's target by name is the sub-session's own")
}

// An armed session with no target, or one whose target sits on another
// workbench (which the start would refuse), starts its helper without one.
func TestStartSession_ArmedParentWithoutUsableTarget(t *testing.T) {
	fx := newWorkbenchFixture(t)
	caller, w, reg := armedCaller(t, fx, true)
	require.NoError(t, fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: caller, ArmedAt: time.Now(), ArmedBy: "cli"}))

	launchedFor(t, fx.d, caller, fx.bTarget)
	mustApply(t, reg, fx.a, "start_session", plainStart)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, caller)
	require.NoError(t, err)
	mustApply(t, reg, fx.a, "start_session", plainStart)
	require.Len(t, w.args, 2)
	for _, args := range w.args {
		assert.NotContains(t, args, "--target")
	}
}

// An arming that cannot be read starts nothing: a helper Watchman does not
// cover would go unnoticed.
func TestStartSession_ArmingReadFails(t *testing.T) {
	fx := newWorkbenchFixture(t)
	_, w, reg := armedCaller(t, fx, true)
	_, err := fx.d.Exec(`ALTER TABLE watchman_arming RENAME TO watchman_arming_gone`)
	require.NoError(t, err)

	rc, err := proposeIn(t, reg, fx.a, "start_session", plainStart)
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "armed")
	assert.Empty(t, w.args)
}

// The start fails after the target was chosen: no session row, no target and
// no link of either is left.
func TestStartSession_StartFailsLeavesNothing(t *testing.T) {
	fx := newWorkbenchFixture(t)
	caller, w, reg := armedCaller(t, fx, true)
	state := func() (out [4]int) {
		for i, q := range []string{`SELECT COUNT(*) FROM terminal_sessions`, `SELECT COUNT(*) FROM targets`,
			`SELECT COUNT(*) FROM terminal_session_targets`, `SELECT COUNT(*) FROM target_status_history`} {
			require.NoError(t, fx.d.QueryRow(q).Scan(&out[i]))
		}
		return out
	}
	before := state()
	w.answer = func() ([]byte, error) {
		return nil, errors.New("exit status 1: Error: the session host is not running")
	}

	rc, err := proposeIn(t, reg, fx.a, "start_session", plainStart)
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "the session host is not running")
	require.Len(t, w.args, 1)
	assert.Equal(t, strconv.FormatInt(fx.aTarget, 10), flag(w.args[0], "--target"), "the target was chosen")
	assert.Equal(t, before, state())
	ticket, err := fx.d.SessionTicket(caller)
	require.NoError(t, err)
	assert.Equal(t, fx.aTarget, ticket, "the parent keeps its target")
}

func TestListSessionsShowsOnlyLiveOnesOfTheBench(t *testing.T) {
	fx := newWorkbenchFixture(t)
	hub := addBenchFolder(t, fx.d, fx.a, "hub")
	home, err := fx.d.HomeFolder(context.Background(), fx.a)
	require.NoError(t, err)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, 0, w.deps())

	assert.Equal(t, "[]", callReadIn(t, reg, fx.a, "list_sessions", `{}`), "none live: an empty list, never null")

	parent := childOf(t, fx.d, fx.a, 0)
	child := childOf(t, fx.d, fx.a, parent)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ?, title = 'Hub work' WHERE id = ?`, hub.ID, child)
	require.NoError(t, err)
	starting := seedTerminalSession(t, fx.d, fx.a)
	stopped := childOf(t, fx.d, fx.a, 0)
	shell := childOf(t, fx.d, fx.a, 0)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET kind = 'shell', agent_session_id = NULL WHERE id = ?`, shell)
	require.NoError(t, err)
	deleting := childOf(t, fx.d, fx.a, 0)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-18T00:00:00Z' WHERE id = ?`, deleting)
	require.NoError(t, err)
	other := childOf(t, fx.d, fx.b, 0)
	for _, id := range []int64{parent, child, shell, deleting, other} {
		w.runs[id] = true
	}
	_ = stopped

	var got []map[string]any
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, reg, fx.a, "list_sessions", `{}`)), &got))
	assert.Equal(t, []map[string]any{
		{"session_id": float64(parent), "title": "New session", "folder": home.Name, "state": "working",
			"parent_session_id": nil, "live": true},
		{"session_id": float64(child), "title": "Hub work", "folder": "hub", "state": "working",
			"parent_session_id": float64(parent), "live": true},
		{"session_id": float64(starting), "title": "New session", "folder": home.Name, "state": "starting",
			"parent_session_id": nil, "live": false},
	}, stripDirectory(got))
}

func TestWorkbenchInfoListsFolders(t *testing.T) {
	fx := newWorkbenchFixture(t)
	hub := addBenchFolder(t, fx.d, fx.a, "hub")
	_, err := devpack.InstallStateHooks(hub.FolderPath, "/usr/local/bin/watchtower", fx.a)
	require.NoError(t, err)
	home, err := fx.d.HomeFolder(context.Background(), fx.a)
	require.NoError(t, err)
	reg := workbenchRegistry(t, fx.d)

	var info struct {
		Folders []folderView `json:"folders"`
	}
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, reg, fx.a, "workbench_info", `{}`)), &info))
	assert.Equal(t, []folderView{
		{Name: home.Name, Path: home.FolderPath, Home: true, Installed: false},
		{Name: "hub", Path: hub.FolderPath, Home: false, Installed: true},
	}, info.Folders)

	// No folder on the bench: an empty list on the wire, never null.
	_, err = fx.d.Exec(`UPDATE workbench_folders SET removed_at = '2026-11-18T00:00:00Z' WHERE workbench_id = ?`, fx.a)
	require.NoError(t, err)
	assert.Contains(t, callReadIn(t, reg, fx.a, "workbench_info", `{}`), `"folders":[]`)
}

// stripDirectory drops the directory fields (target, branch, summary,
// activity, claims, wakeable) from decoded rows, keeping the original six.
func stripDirectory(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		c := map[string]any{}
		for _, k := range []string{"session_id", "title", "folder", "state", "parent_session_id", "live"} {
			c[k] = r[k]
		}
		out[i] = c
	}
	return out
}

type dirRow struct {
	SessionID    int64    `json:"session_id"`
	State        string   `json:"state"`
	Live         bool     `json:"live"`
	TargetID     *int64   `json:"target_id"`
	TargetText   string   `json:"target_text"`
	Branch       string   `json:"branch"`
	LastSummary  string   `json:"last_summary"`
	LastActiveAt string   `json:"last_active_at"`
	Claims       []string `json:"claims"`
	Wakeable     bool     `json:"wakeable"`
}

func listDir(t *testing.T, reg *Registry, wb int64, args string) []dirRow {
	t.Helper()
	var rows []dirRow
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, reg, wb, "list_sessions", args)), &rows))
	return rows
}

func dirIDs(rows []dirRow) []int64 {
	ids := []int64{}
	for _, r := range rows {
		ids = append(ids, r.SessionID)
	}
	return ids
}

// stoppedAt seeds a session that is not in the host, last active at ts.
func stoppedAt(t *testing.T, d *db.DB, wb int64, ts string) int64 {
	t.Helper()
	id := childOf(t, d, wb, 0)
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, ts, id)
	require.NoError(t, err)
	return id
}

func recentTS(t *testing.T, ago time.Duration) string {
	t.Helper()
	return time.Now().UTC().Add(-ago).Format("2006-01-02T15:04:05.000Z")
}

func addClaim(t *testing.T, d *db.DB, wb int64, key string, session int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO session_claims (workbench_id, key, session_id) VALUES (?, ?, ?)`, wb, key, session)
	require.NoError(t, err)
}

func TestListSessions_DefaultStaysLiveOnly(t *testing.T) {
	fx := newWorkbenchFixture(t)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, 0, w.deps())
	live := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	stopped := stoppedAt(t, fx.d, fx.a, recentTS(t, 2*time.Hour))
	w.runs[live] = true

	assert.Equal(t, []int64{live}, dirIDs(listDir(t, reg, fx.a, `{}`)))
	assert.Equal(t, []int64{live}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":false}`)))
	assert.Equal(t, []int64{live, stopped}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`)))
}

func TestListSessions_IncludeStoppedCarriesTargetBranchSummary(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	id := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	res, err := fx.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship the bus', '2026-12-01', '2026-12-31', ?)`, fx.a)
	require.NoError(t, err)
	tid, err := res.LastInsertId()
	require.NoError(t, err)
	long := strings.Repeat("я", 600)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET target_id = ?, worktree_branch = 'wt/bus', finish_summary = ? WHERE id = ?`, tid, long, id)
	require.NoError(t, err)
	addClaim(t, fx.d, fx.a, "MIGRATION:00232", id)
	addClaim(t, fx.d, fx.a, "FILE:a.go", id)

	rows := listDir(t, reg, fx.a, `{"include_stopped":true}`)
	require.Len(t, rows, 1)
	r := rows[0]
	require.NotNil(t, r.TargetID)
	assert.Equal(t, tid, *r.TargetID)
	assert.Equal(t, "Ship the bus", r.TargetText)
	assert.Equal(t, "wt/bus", r.Branch)
	assert.Equal(t, strings.Repeat("я", 500), r.LastSummary)
	assert.Equal(t, []string{"FILE:a.go", "MIGRATION:00232"}, r.Claims)
	assert.False(t, r.Live)
	assert.False(t, r.Wakeable)
	assert.NotEmpty(t, r.LastActiveAt)
}

func TestListSessions_QueryMatchesSummaryAndClaims(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	holder := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	writer := stoppedAt(t, fx.d, fx.a, recentTS(t, 2*time.Hour))
	other := stoppedAt(t, fx.d, fx.a, recentTS(t, 3*time.Hour))
	addClaim(t, fx.d, fx.a, "MIGRATION:00232", holder)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET finish_summary = 'Fixed the Parser bug' WHERE id = ?`, writer)
	require.NoError(t, err)

	assert.Equal(t, []int64{holder}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"query":"migration:0023"}`)))
	assert.Equal(t, []int64{writer}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"query":"PARSER BUG"}`)))
	assert.Empty(t, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"query":"nothing here"}`)))
	assert.NotContains(t, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"query":"migration"}`)), other)
}

func TestListSessions_QueryMatchesCurrentTargetText(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	id := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	res, err := fx.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Old name', '2026-12-01', '2026-12-31', ?)`, fx.a)
	require.NoError(t, err)
	tid, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, tid, id)
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE targets SET text = 'Renamed Goal' WHERE id = ?`, tid)
	require.NoError(t, err)

	assert.Equal(t, []int64{id}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"query":"renamed goal"}`)))
	assert.Empty(t, listDir(t, reg, fx.a, `{"include_stopped":true,"query":"old name"}`))
}

func TestListSessions_FailedWakeDoesNotLiftTheSession(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	older := stoppedAt(t, fx.d, fx.a, recentTS(t, 5*time.Hour))
	newer := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ancient := stoppedAt(t, fx.d, fx.a, recentTS(t, 31*24*time.Hour))
	// A resume bumps last_active_at only.
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET last_active_at = ? WHERE id IN (?, ?)`, recentTS(t, time.Minute), older, ancient)
	require.NoError(t, err)

	assert.Equal(t, []int64{newer, older}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`)))
}

func TestListSessions_Limit(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	for i := 0; i < 205; i++ {
		stoppedAt(t, fx.d, fx.a, recentTS(t, time.Duration(i+1)*time.Minute))
	}
	assert.Len(t, listDir(t, reg, fx.a, `{"include_stopped":true}`), 50)
	assert.Len(t, listDir(t, reg, fx.a, `{"include_stopped":true,"limit":0}`), 50)
	assert.Len(t, listDir(t, reg, fx.a, `{"include_stopped":true,"limit":500}`), 200)
	assert.Len(t, listDir(t, reg, fx.a, `{"include_stopped":true,"limit":3}`), 3)
}

func TestListSessions_LiveRowsStayWhateverTheirAge(t *testing.T) {
	fx := newWorkbenchFixture(t)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, 0, w.deps())
	live := stoppedAt(t, fx.d, fx.a, recentTS(t, 31*24*time.Hour))
	w.runs[live] = true
	ancient := stoppedAt(t, fx.d, fx.a, recentTS(t, 31*24*time.Hour))
	assert.Equal(t, []int64{live}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`)))
	assert.NotContains(t, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`)), ancient)
}

func TestListSessions_DefaultIsNotCapped(t *testing.T) {
	fx := newWorkbenchFixture(t)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, 0, w.deps())
	for i := 0; i < 55; i++ {
		w.runs[childOf(t, fx.d, fx.a, 0)] = true
	}
	assert.Len(t, listDir(t, reg, fx.a, `{}`), 55)
}

func TestListSessions_ForeignAndPersonalTargetsStayEmpty(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	foreign := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	personal := stoppedAt(t, fx.d, fx.a, recentTS(t, 2*time.Hour))
	for sess, proj := range map[int64]any{foreign: fx.b, personal: nil} {
		res, err := fx.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('secret', '2026-12-01', '2026-12-31', ?)`, proj)
		require.NoError(t, err)
		tid, err := res.LastInsertId()
		require.NoError(t, err)
		_, err = fx.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, tid, sess)
		require.NoError(t, err)
	}
	rows := listDir(t, reg, fx.a, `{"include_stopped":true}`)
	require.Len(t, rows, 2)
	for _, r := range rows {
		assert.Nil(t, r.TargetID)
		assert.Empty(t, r.TargetText)
	}
}

func TestListSessions_MixedTimestampPrecisionOrders(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	day := time.Now().UTC().Add(-48 * time.Hour).Format("2006-01-02")
	createdOnly := childOf(t, fx.d, fx.a, 0)
	withState := childOf(t, fx.d, fx.a, 0)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET created_at = ?, agent_state_at = NULL WHERE id = ?`, day+"T12:00:00Z", createdOnly)
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, day+"T12:00:00.750Z", withState)
	require.NoError(t, err)
	assert.Equal(t, []int64{withState, createdOnly}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`)))
}

func TestListSessions_QueryMatchesBranchAndDeletingStaysOut(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	br := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	del := stoppedAt(t, fx.d, fx.a, recentTS(t, 2*time.Hour))
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET worktree_branch = 'wt/Needle' WHERE id = ?`, br)
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-18T00:00:00Z' WHERE id = ?`, del)
	require.NoError(t, err)
	assert.Equal(t, []int64{br}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"query":"needle"}`)))
	assert.Equal(t, []int64{br}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`)))
}

func TestListSessions_GarbageStampDoesNotBreakTheListing(t *testing.T) {
	fx := newWorkbenchFixture(t)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, 0, w.deps())
	bad := stoppedAt(t, fx.d, fx.a, "not a time")
	badLive := stoppedAt(t, fx.d, fx.a, "also bad")
	good := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	w.runs[badLive] = true
	assert.Equal(t, []int64{badLive}, dirIDs(listDir(t, reg, fx.a, `{}`)))
	got := dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true}`))
	assert.Equal(t, []int64{badLive, good}, got)
	assert.NotContains(t, got, bad)
}

func TestListSessions_SmallLimitKeepsTheLiveRow(t *testing.T) {
	fx := newWorkbenchFixture(t)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, 0, w.deps())
	live := stoppedAt(t, fx.d, fx.a, recentTS(t, 20*24*time.Hour))
	stoppedAt(t, fx.d, fx.a, recentTS(t, time.Minute))
	w.runs[live] = true
	assert.Equal(t, []int64{live}, dirIDs(listDir(t, reg, fx.a, `{"include_stopped":true,"limit":1}`)))
}

// ranAt makes session id a stopped row that has run (its last SessionStart
// left the run mark) in an existing folder.
func ranAt(t *testing.T, d *db.DB, id int64, folder string) {
	t.Helper()
	_, err := d.Exec(`UPDATE terminal_sessions SET folder_path = ?, agent_turns = json_object('since', agent_state_at) WHERE id = ?`,
		folder, id)
	require.NoError(t, err)
}

func wakeableByID(rows []dirRow) map[int64]bool {
	out := map[int64]bool{}
	for _, r := range rows {
		out[r.SessionID] = r.Wakeable
	}
	return out
}

// wakeable is agentbus.Wakeable read for a message from the caller: a
// stopped session that ran is wakeable, a never-run one and a live one are
// not, a finished child only for its parent, a missing folder never.
func TestListSessions_WakeableFollowsTheWakeRule(t *testing.T) {
	fx := newWorkbenchFixture(t)
	dir := t.TempDir()
	parent := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Minute))
	ran := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ranAt(t, fx.d, ran, dir)
	never := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	live := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ranAt(t, fx.d, live, dir)
	gone := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ranAt(t, fx.d, gone, filepath.Join(dir, "removed"))
	child := childOf(t, fx.d, fx.a, parent)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET agent_state_at = ?, finished_at = ? WHERE id = ?`,
		recentTS(t, time.Hour), recentTS(t, time.Hour), child)
	require.NoError(t, err)
	ranAt(t, fx.d, child, dir)

	w := newStartWorld()
	w.runs[live] = true
	want := map[int64]bool{parent: false, ran: true, never: false, live: false, gone: false, child: true}
	got := wakeableByID(listDir(t, startRegistry(t, fx.d, parent, w.deps()), fx.a, `{"include_stopped":true}`))
	assert.Equal(t, want, got, "read for the child's parent")

	want[child] = false
	got = wakeableByID(listDir(t, startRegistry(t, fx.d, ran, w.deps()), fx.a, `{"include_stopped":true}`))
	assert.Equal(t, want, got, "read for another session")
	got = wakeableByID(listDir(t, startRegistry(t, fx.d, 0, w.deps()), fx.a, `{"include_stopped":true}`))
	assert.Equal(t, want, got, "read outside a session")
}

// A failed wake read is false and never fails list_sessions.
func TestListSessions_WakeableReadErrorIsFalse(t *testing.T) {
	fx := newWorkbenchFixture(t)
	id := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ranAt(t, fx.d, id, t.TempDir())
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	require.True(t, wakeableByID(listDir(t, reg, fx.a, `{"include_stopped":true}`))[id])

	_, err := fx.d.Exec(`DROP TABLE session_wakes`)
	require.NoError(t, err)
	rows := listDir(t, reg, fx.a, `{"include_stopped":true}`)
	require.Len(t, rows, 1)
	assert.False(t, rows[0].Wakeable)
}

// startingRowWakeable makes id a row that reads "starting" (no agent state,
// created a second ago, no live run) and returns list_sessions' wakeable
// and agentbus.Wakeable's answer for it, both with no sender and no runs.
func startingRowWakeable(t *testing.T, fx workbenchFixture, id int64) (listed, delivery bool) {
	t.Helper()
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, created_at = ? WHERE id = ?`,
		recentTS(t, time.Second), id)
	require.NoError(t, err)
	reg := startRegistry(t, fx.d, 0, newStartWorld().deps())
	rows := listDir(t, reg, fx.a, `{"include_stopped":true}`)
	require.Len(t, rows, 1)
	require.Equal(t, "starting", rows[0].State)
	dec, err := agentbus.Wakeable(context.Background(), fx.d, id, 0, map[int64]bool{}, time.Now())
	require.NoError(t, err)
	return rows[0].Wakeable, dec.OK
}

// A pending first launch (no run mark, no transcript path yet) is not
// wakeable in the directory, and delivery would not wake it either.
func TestListSessions_PendingFirstLaunchIsNotWakeableAsInDelivery(t *testing.T) {
	fx := newWorkbenchFixture(t)
	id := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET folder_path = ?, agent_turns = NULL, agent_transcript_path = NULL WHERE id = ?`,
		t.TempDir(), id)
	require.NoError(t, err)
	listed, delivery := startingRowWakeable(t, fx, id)
	assert.False(t, delivery, "agentbus.Wakeable: never ran")
	assert.False(t, listed)
}

// A row that still reads "starting" but already reported a run (a Claude
// run that ended within minutes of its SessionStart) and has no live run is
// wakeable in the directory exactly as delivery would wake it.
func TestListSessions_StartingRowThatRanIsWakeableAsInDelivery(t *testing.T) {
	fx := newWorkbenchFixture(t)
	id := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ranAt(t, fx.d, id, t.TempDir())
	listed, delivery := startingRowWakeable(t, fx, id)
	assert.True(t, delivery, "agentbus.Wakeable: ran, no live run")
	assert.True(t, listed)
}

// BGAI-01: while background AI is paused the deliverer holds every wake, so
// list_sessions reads a row it would otherwise wake as not wakeable.
func TestBGAI01_ListSessionsPausedReadsNotWakeable(t *testing.T) {
	fx := newWorkbenchFixture(t)
	id := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Hour))
	ranAt(t, fx.d, id, t.TempDir())
	aiconsenttest.Use(t, "", nil, false)
	listed, delivery := startingRowWakeable(t, fx, id)
	assert.True(t, delivery, "agentbus.Wakeable alone: ran, no live run")
	assert.False(t, listed, "paused: the deliverer would hold it")
}

// A chat whose process inherited a terminal's WATCHTOWER_TERMINAL_SESSION_ID
// is not that terminal: list_sessions reads its wakeable with no sender, so
// the terminal's finished child is not wakeable for it.
func TestListSessions_ChatCallerIsNotTheInheritedTerminal(t *testing.T) {
	fx := newWorkbenchFixture(t)
	parent := stoppedAt(t, fx.d, fx.a, recentTS(t, time.Minute))
	child := childOf(t, fx.d, fx.a, parent)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET agent_state_at = ?, finished_at = ? WHERE id = ?`,
		recentTS(t, time.Hour), recentTS(t, time.Hour), child)
	require.NoError(t, err)
	ranAt(t, fx.d, child, t.TempDir())
	reg := startRegistry(t, fx.d, parent, newStartWorld().deps())

	read := func(b Binding) bool {
		t.Helper()
		data, err := reg.CallRead(context.Background(), "list_sessions", json.RawMessage(`{"include_stopped":true}`), b)
		require.NoError(t, err)
		raw, err := json.Marshal(data)
		require.NoError(t, err)
		var rows []dirRow
		require.NoError(t, json.Unmarshal(raw, &rows))
		return wakeableByID(rows)[child]
	}
	assert.True(t, read(directBinding(fx.a)), "the terminal itself is the child's parent")
	assert.False(t, read(Binding{Surface: "main", WorkbenchID: fx.a}), "a chat is no terminal session")
}
