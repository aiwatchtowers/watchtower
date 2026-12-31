package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSetTerminalSessionAITitle_NeverOverwritesUserOrAI(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	for _, src := range []string{"auto", "ai", "user"} {
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, title_source, folder_path, agent_session_id)
			VALUES (?, 'claude', 'New session', ?, '/tmp/acme', 'uuid-'||?)`, pid, src, src)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		written, err := d.SetTerminalSessionAITitle(id, "Fix login")
		if err != nil {
			t.Fatal(err)
		}
		if want := src == "auto"; written != want {
			t.Fatalf("source %s: written=%v, want %v", src, written, want)
		}
	}
}

func TestGetTerminalSession_NotFound(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.GetTerminalSession(999); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestGetTerminalSession_TargetAndWorktreeBase(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	insert := func(q string, args ...any) int64 {
		t.Helper()
		res, err := d.Exec(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	target := insert(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('t', '2026-12-01', '2026-12-31', ?)`, pid)
	const row = `INSERT INTO terminal_sessions (project_id, kind, title, folder_path, target_id, worktree_base)
		VALUES (?, 'claude', 's', '/tmp/acme', ?, ?)`
	s, err := d.GetTerminalSession(insert(row, pid, target, "abc123"))
	if err != nil || s.TargetID != target || s.WorktreeBase != "abc123" {
		t.Fatalf("session = %+v, err = %v", s, err)
	}
	s, err = d.GetTerminalSession(insert(row, pid, nil, nil))
	if err != nil || s.TargetID != 0 || s.WorktreeBase != "" {
		t.Fatalf("with neither: %+v, err = %v", s, err)
	}
}

func TestSwitchTerminalAgentSessionID_OnlyThatProjectsClaudeRow(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	insert := func(project any, kind string, uuid any) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
			VALUES (?, ?, 's', '/tmp/acme', ?)`, project, kind, uuid)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	claude := insert(pid, "claude", "old")
	shell := insert(pid, "shell", nil)
	standalone := insert(nil, "claude", "old")
	for _, tc := range []struct {
		name    string
		id      int64
		project int64
		uuid    string
		want    bool
	}{
		{"its own claude row", claude, pid, "new", true},
		{"already current", claude, pid, "new", false},
		{"another project's session", claude, other, "newer", false},
		{"a shell row", shell, pid, "new", false},
		{"a standalone row", standalone, pid, "new", false},
		{"no such row", 999, pid, "new", false},
	} {
		written, err := d.SwitchTerminalAgentSessionID(tc.id, tc.project, tc.uuid)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if written != tc.want {
			t.Fatalf("%s: written=%v, want %v", tc.name, written, tc.want)
		}
	}
	s, err := d.GetTerminalSession(claude)
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentSessionID.String != "new" {
		t.Fatalf("agent_session_id = %q, want new", s.AgentSessionID.String)
	}
	if s, _ := d.GetTerminalSession(shell); s.AgentSessionID.Valid {
		t.Fatal("a shell row gained a claude session id")
	}
}

// newAgentStateRow inserts a claude row of workbench pid running uuid.
func newAgentStateRow(t *testing.T, d *DB, pid any, kind string, uuid any) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, ?, 's', '/tmp/acme', ?)`, pid, kind, uuid)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

const agentStateUUID = "0b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"

func TestMigration00098_AgentStateCheckAndDownUp(t *testing.T) {
	t.Parallel()
	d, err := Open(filepath.Join(t.TempDir(), "agent-state-cycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'idle' WHERE id = ?`, id); err == nil {
		t.Fatal("the CHECK accepted agent_state 'idle'")
	}
	for _, s := range []string{"working", "waiting", "approval"} {
		if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = ? WHERE id = ?`, s, id); err != nil {
			t.Fatalf("agent_state %q: %v", s, err)
		}
	}

	// DownTo(97), not a bare Down: a later migration can move the tip past 00098.
	if err := gooseDownTo(d.DB, "migrations", 97); err != nil {
		t.Fatal(err)
	}
	cols := columnNames(t, d.DB, "terminal_sessions")
	if cols["agent_state"] || cols["agent_state_at"] {
		t.Fatal("Down kept the agent state columns")
	}
	if err := gooseUp(d.DB, "migrations"); err != nil {
		t.Fatal(err)
	}
	cols = columnNames(t, d.DB, "terminal_sessions")
	if !cols["agent_state"] || !cols["agent_state_at"] {
		t.Fatal("re-Up did not restore the agent state columns")
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the row did not survive down/up: n=%d err=%v", n, err)
	}
}

func TestSetTerminalAgentState_Guards(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	claude := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	shell := newAgentStateRow(t, d, pid, "shell", nil)
	standalone := newAgentStateRow(t, d, nil, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)

	for _, tc := range []struct {
		name      string
		id        int64
		workbench int64
		uuid      string
		state     string
		at        time.Time
		want      bool
	}{
		{"its own claude row", claude, pid, agentStateUUID, "working", t0, true},
		{"another workbench's row", claude, other, agentStateUUID, "waiting", t0.Add(time.Second), false},
		{"a shell row", shell, pid, agentStateUUID, "waiting", t0.Add(time.Second), false},
		{"a standalone row", standalone, pid, agentStateUUID, "waiting", t0.Add(time.Second), false},
		{"a nested session's id", claude, pid, "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f", "waiting", t0.Add(time.Second), false},
		{"no such row", 999, pid, agentStateUUID, "waiting", t0.Add(time.Second), false},
		{"the same state", claude, pid, agentStateUUID, "working", t0.Add(time.Second), false},
	} {
		written, err := d.SetTerminalAgentState(tc.id, tc.workbench, tc.uuid, tc.state, tc.at, "", nil, false, AgentOrder{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if written != tc.want {
			t.Fatalf("%s: written=%v, want %v", tc.name, written, tc.want)
		}
	}
	s, err := d.GetTerminalSession(claude)
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentState.String != "working" || !s.AgentStateAt.Equal(t0) {
		t.Fatalf("state = %q at %v, want working at %v (a repeat keeps the transition time)", s.AgentState.String, s.AgentStateAt, t0)
	}
	if s, _ := d.GetTerminalSession(shell); s.AgentState.Valid || !s.AgentStateAt.IsZero() {
		t.Fatal("a shell row gained an agent state")
	}
}

func TestProj11_OlderEventNeverOverwritesANewerState(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	newer := time.Now().UTC().Truncate(time.Millisecond)
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", newer, "", nil, false, AgentOrder{}); err != nil || !ok {
		t.Fatalf("first write: ok=%v err=%v", ok, err)
	}
	for _, at := range []time.Time{newer.Add(-time.Millisecond), newer} {
		ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", at, "", nil, false, AgentOrder{})
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatalf("an event at %v replaced the state stored at %v", at, newer)
		}
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentState.String != "waiting" || !s.AgentStateAt.Equal(newer) {
		t.Fatalf("state = %q at %v, want waiting at %v", s.AgentState.String, s.AgentStateAt, newer)
	}
}

func TestSetTerminalAgentState_OnlyFromApproval(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	at := time.Now().UTC()
	for _, tc := range []struct {
		stored string // "" = NULL
		want   bool
	}{
		{"approval", true},
		{"waiting", false},
		{"", false},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if tc.stored != "" {
			if _, err := d.SetTerminalAgentState(id, pid, agentStateUUID, tc.stored, at, "", nil, false, AgentOrder{}); err != nil {
				t.Fatal(err)
			}
		}
		ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", at.Add(time.Second), "approval", nil, false, AgentOrder{})
		if err != nil {
			t.Fatal(err)
		}
		if ok != tc.want {
			t.Fatalf("from %q: written=%v, want %v", tc.stored, ok, tc.want)
		}
	}
}

func TestGetTerminalSession_UnreadableStampReadsAsNeverReported(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = 'yesterday' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatalf("a bad stamp must not fail the row's other readers: %v", err)
	}
	if !s.AgentStateAt.IsZero() || s.AgentState.String != "waiting" || s.AgentSessionID.String != agentStateUUID {
		t.Fatalf("row = %+v", s)
	}
	// The next write replaces it, though "yesterday" sorts after any real stamp.
	at := time.Now()
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", at, "", nil, false, AgentOrder{}); err != nil || !ok {
		t.Fatalf("a write over a bad stamp: ok=%v err=%v", ok, err)
	}
	if s, err = d.GetTerminalSession(id); err != nil || !s.AgentStateAt.Equal(at.Truncate(time.Millisecond)) {
		t.Fatalf("stamp after the write = %v (err %v), want %v", s.AgentStateAt, err, at)
	}
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state_at = 'yesterday' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.MarkTerminalAgentRun(id, pid, agentStateUUID, at, ""); err != nil || !ok {
		t.Fatalf("a mark over a bad stamp: ok=%v err=%v", ok, err)
	}
}

func TestSetTerminalAgentState_TimestampFormat(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	// A whole second in a non-UTC zone: the stored text still carries
	// three fraction digits and Z, so string order is time order.
	at := time.Now().Truncate(time.Second).In(time.FixedZone("UTC+3", 3*3600))
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", at, "", nil, false, AgentOrder{}); err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	var raw string
	if err := d.QueryRow(`SELECT agent_state_at FROM terminal_sessions WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if want := at.UTC().Format("2006-01-02T15:04:05") + ".000Z"; raw != want {
		t.Fatalf("agent_state_at = %q, want %q", raw, want)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if !s.AgentStateAt.Equal(at) || s.AgentStateAt.Location() != time.UTC {
		t.Fatalf("round trip = %v, want %v in UTC", s.AgentStateAt, at)
	}
}

// Board #312: a new run starts with no state, so its first state is written
// even when it equals the previous run's last one; a late hook of the
// previous run (stamped before the mark) still cannot land. Board #396: the
// mark is written with nothing stored too — the stamp with no state is
// what tells the Desktop the hooks run.
func TestMarkTerminalAgentRun_NewRunStartsEmpty(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	wrote := writeResult(t)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if !wrote(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, AgentOrder{})) {
		t.Fatal("first write wrote nothing")
	}
	for _, tc := range []struct {
		name      string
		workbench int64
		uuid      string
	}{
		{"another workbench", other, agentStateUUID},
		{"a nested session's id", pid, "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"},
	} {
		if wrote(d.MarkTerminalAgentRun(id, tc.workbench, tc.uuid, t0.Add(time.Second), "")) {
			t.Fatalf("%s: marked", tc.name)
		}
	}
	if wrote(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0, "")) {
		t.Fatal("a mark not later than the stored state wrote")
	}
	marked := t0.Add(2 * time.Second)
	if !wrote(d.MarkTerminalAgentRun(id, pid, agentStateUUID, marked, "")) {
		t.Fatal("the mark wrote nothing")
	}
	if s := storedSession(t, d, id); s.AgentState.Valid || !s.AgentStateAt.Equal(marked) {
		t.Fatalf("after the mark: state %v at %v, want NULL at %v", s.AgentState, s.AgentStateAt, marked)
	}
	again := marked.Add(time.Second)
	if !wrote(d.MarkTerminalAgentRun(id, pid, agentStateUUID, again, "")) {
		t.Fatal("a mark with nothing stored wrote nothing")
	}
	if s := storedSession(t, d, id); !s.AgentStateAt.Equal(again) {
		t.Fatalf("after the second mark: at %v, want %v", s.AgentStateAt, again)
	}
	if wrote(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, AgentOrder{})) {
		t.Fatal("a late hook of the previous run landed after the mark")
	}
	if !wrote(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", again.Add(time.Second), "", nil, false, AgentOrder{})) {
		t.Fatal("the new run's first state, equal to the old one, wrote nothing")
	}
}

// Board #396: without the state hooks a new run is cleared with no stamp —
// one would read as the run's mark — and a row with nothing stored, a mark
// of an earlier run included, is cleared once.
func TestClearTerminalAgentState_LeavesNoStamp(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	wrote := writeResult(t)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if !wrote(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, AgentOrder{})) {
		t.Fatal("first write wrote nothing")
	}
	if wrote(d.ClearTerminalAgentState(id, other, agentStateUUID)) {
		t.Fatal("another workbench's clear wrote")
	}
	if !wrote(d.ClearTerminalAgentState(id, pid, agentStateUUID)) {
		t.Fatal("the clear wrote nothing")
	}
	if s := storedSession(t, d, id); s.AgentState.Valid || !s.AgentStateAt.IsZero() {
		t.Fatalf("after the clear: state %v at %v, want both NULL", s.AgentState, s.AgentStateAt)
	}
	if wrote(d.ClearTerminalAgentState(id, pid, agentStateUUID)) {
		t.Fatal("a second clear with nothing stored wrote")
	}
	wrote(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0, ""))
	if !wrote(d.ClearTerminalAgentState(id, pid, agentStateUUID)) {
		t.Fatal("an earlier run's mark was not cleared")
	}
	if s := storedSession(t, d, id); !s.AgentStateAt.IsZero() {
		t.Fatalf("the earlier mark stayed: at %v", s.AgentStateAt)
	}
}

// writeResult turns a guarded write's (ok, err) into ok, failing the test
// on an error.
func writeResult(t *testing.T) func(bool, error) bool {
	t.Helper()
	return func(ok bool, err error) bool {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
}

// storedSession reads row id, failing the test on an error.
// storedCwd is row id's recorded working directory (board #566).
func storedCwd(t *testing.T, d *DB, id int64) AgentCwd {
	t.Helper()
	cwd, err := d.TerminalAgentCwd(id)
	if err != nil {
		t.Fatal(err)
	}
	return cwd
}

func storedSession(t *testing.T, d *DB, id int64) *TerminalSession {
	t.Helper()
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Board #368: the Stop replaces a `working` a main-thread tool result wrote,
// even one stamped after it, and keeps the later time; any other `working`
// (a prompt, a subagent's tool result) keeps the time order.
func TestSetTerminalAgentState_StopReplacesAToolRunsWorking(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	for _, tc := range []struct {
		name  string
		order AgentOrder
		want  bool
	}{
		{"a main-thread tool result", AgentOrder{ToolRun: true}, true},
		{"a prompt or a subagent's tool result", AgentOrder{}, false},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(2*time.Second), "", nil, false, tc.order); err != nil || !ok {
			t.Fatalf("%s: working: ok=%v err=%v", tc.name, ok, err)
		}
		if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, AgentOrder{}); err != nil || ok {
			t.Fatalf("%s: a plain older waiting: ok=%v err=%v", tc.name, ok, err)
		}
		ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, AgentOrder{Stop: true})
		if err != nil {
			t.Fatal(err)
		}
		if ok != tc.want {
			t.Fatalf("%s: the Stop wrote=%v, want %v", tc.name, ok, tc.want)
		}
		s, err := d.GetTerminalSession(id)
		if err != nil {
			t.Fatal(err)
		}
		if !s.AgentStateAt.Equal(t0.Add(2 * time.Second)) {
			t.Fatalf("%s: stored time %v, want the later %v", tc.name, s.AgentStateAt, t0.Add(2*time.Second))
		}
		if s.ToolRun {
			t.Fatalf("%s: agent_tool_run set after the Stop", tc.name)
		}
	}
}

// Board #368: SetTerminalTurnEnd keeps the row guards — its own workbench's
// row and conversation only — and skips an unchanged end.
func TestSetTerminalTurnEnd_KeepsTheRowGuards(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)

	for _, tc := range []struct {
		name      string
		workbench int64
		uuid      string
		end       int64
		want      bool
	}{
		{"its own row", pid, agentStateUUID, 100, true},
		{"the same end", pid, agentStateUUID, 100, false},
		{"another workbench", pid + 1, agentStateUUID, 200, false},
		{"a nested session's id", pid, "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f", 200, false},
	} {
		ok, err := d.SetTerminalTurnEnd(id, tc.workbench, tc.uuid, tc.end)
		if err != nil || ok != tc.want {
			t.Fatalf("%s: ok=%v err=%v, want %v", tc.name, ok, err, tc.want)
		}
	}
}

// Board #368: a tool result's write lands only while the turn end it checked
// its call against still holds.
func TestSetTerminalAgentState_ToolRunNeedsTheCurrentTurnEnd(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, AgentOrder{Stop: true}); err != nil {
		t.Fatal(err)
	}
	stale := AgentOrder{ToolRun: true} // checked before the Stop recorded 100
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(time.Second), "", nil, false, stale); err != nil || ok {
		t.Fatalf("a tool result checked against an older turn end: ok=%v err=%v", ok, err)
	}
	seen := AgentOrder{ToolRun: true, SeenTurnEnd: sql.NullInt64{Int64: 100, Valid: true}}
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(time.Second), "", nil, false, seen); err != nil || !ok {
		t.Fatalf("a tool result checked against the current turn end: ok=%v err=%v", ok, err)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if !s.ToolRun || s.TurnEnd.Int64 != 100 {
		t.Fatalf("tool run %v, turn end %v; want true, 100", s.ToolRun, s.TurnEnd)
	}
}

// Board #368: a new process run starts with no turn order.
func TestClearTerminalAgentState_DropsTheTurnOrder(t *testing.T) {
	for name, start := range map[string]func(d *DB, id, pid int64, at time.Time) (bool, error){
		"clear": func(d *DB, id, pid int64, _ time.Time) (bool, error) {
			return d.ClearTerminalAgentState(id, pid, agentStateUUID)
		},
		"mark": func(d *DB, id, pid int64, at time.Time) (bool, error) {
			return d.MarkTerminalAgentRun(id, pid, agentStateUUID, at, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			pid := newTestWorkbench(t, d)
			id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
			t0 := time.Now().UTC().Truncate(time.Millisecond)
			if _, err := d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100); err != nil {
				t.Fatal(err)
			}
			seen := AgentOrder{ToolRun: true, SeenTurnEnd: sql.NullInt64{Int64: 100, Valid: true}}
			if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0, "", nil, false, seen); err != nil || !ok {
				t.Fatalf("tool result: ok=%v err=%v", ok, err)
			}

			if ok, err := start(d, id, pid, t0.Add(time.Second)); err != nil || !ok {
				t.Fatalf("%s: ok=%v err=%v", name, ok, err)
			}
			if s, _ := d.GetTerminalSession(id); s.ToolRun || s.TurnEnd.Valid {
				t.Fatalf("after the %s: tool run %v, turn end %v", name, s.ToolRun, s.TurnEnd)
			}
		})
	}
}

// Board #368: a conversation switch drops the old transcript's turn order,
// and a new run clears a turn order left on a row with no state (the
// Desktop's Start fresh moves the id without it).
func TestTerminalTurnOrder_ResetOnSwitchAndNewRun(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0, "", nil, false,
		AgentOrder{ToolRun: true, SeenTurnEnd: sql.NullInt64{Int64: 100, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.SwitchTerminalAgentSessionID(id, pid, otherUUID); err != nil || !ok {
		t.Fatalf("switch: ok=%v err=%v", ok, err)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if s.TurnEnd.Valid || s.ToolRun || s.AgentState.String != "working" {
		t.Fatalf("after the switch: turn end %v, tool run %v, state %q", s.TurnEnd, s.ToolRun, s.AgentState.String)
	}

	// A row with no state but a turn order: the new run's clear still runs.
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_turn_end = 50 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.ClearTerminalAgentState(id, pid, otherUUID); err != nil || !ok {
		t.Fatalf("clear: ok=%v err=%v", ok, err)
	}
	if s, _ := d.GetTerminalSession(id); s.TurnEnd.Valid {
		t.Fatalf("after the clear: turn end %v", s.TurnEnd)
	}
}

// backgroundColumns reads row id's agent_background and agent_background_at
// as stored.
func backgroundColumns(t *testing.T, d *DB, id int64) (sql.NullInt64, sql.NullString) {
	t.Helper()
	var n sql.NullInt64
	var at sql.NullString
	if err := d.QueryRow(`SELECT agent_background, agent_background_at FROM terminal_sessions WHERE id = ?`, id).
		Scan(&n, &at); err != nil {
		t.Fatal(err)
	}
	return n, at
}

// requireNoBackground fails unless row id stores none of the background
// columns (the shells since board #1712).
func requireNoBackground(t *testing.T, d *DB, id int64, what string) {
	t.Helper()
	if n, at := backgroundColumns(t, d, id); n.Valid || at.Valid {
		t.Fatalf("%s: agent_background %v, agent_background_at %v, want both NULL", what, n, at)
	}
	if shells := shellColumn(t, d, id); shells.Valid {
		t.Fatalf("%s: agent_background_shells %v, want NULL", what, shells)
	}
}

// shellColumn reads row id's agent_background_shells as stored.
func shellColumn(t *testing.T, d *DB, id int64) sql.NullInt64 {
	t.Helper()
	var n sql.NullInt64
	if err := d.QueryRow(`SELECT agent_background_shells FROM terminal_sessions WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// stopWithShells is a Stop counting agents and shells (board #1712).
func stopWithShells(agents, shells int64) AgentOrder {
	return AgentOrder{Stop: true, Background: sql.NullInt64{Int64: agents, Valid: true},
		Shells: sql.NullInt64{Int64: shells, Valid: true}}
}

// requireBackground fails unless row id stores count n reported at at.
func requireBackground(t *testing.T, d *DB, id int64, n int64, at time.Time, what string) {
	t.Helper()
	gotN, gotAt := backgroundColumns(t, d, id)
	if !gotN.Valid || gotN.Int64 != n || gotAt.String != at.UTC().Format(agentStateAtLayout) {
		t.Fatalf("%s: agent_background %v at %v, want %d at %v", what, gotN, gotAt, n, at)
	}
}

// terminalRowSnapshot renders every column of row id, for a byte-identical
// comparison.
func terminalRowSnapshot(t *testing.T, d *DB, id int64) string {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM terminal_sessions WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("row %d not found", id)
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for i, c := range cols {
		out.WriteString(fmt.Sprintf("%s=%#v;", c, vals[i]))
	}
	return out.String()
}

// otherAgentColumns renders the columns LowerTerminalBackground must never
// touch.
func otherAgentColumns(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var state, stateAt, finishedAt, failedAt sql.NullString
	var turnEnd sql.NullInt64
	var toolRun int
	var agentError string
	if err := d.QueryRow(`SELECT agent_state, agent_state_at, finished_at, agent_turn_end, agent_tool_run,
		agent_failed_at, agent_error FROM terminal_sessions WHERE id = ?`, id).
		Scan(&state, &stateAt, &finishedAt, &turnEnd, &toolRun, &failedAt, &agentError); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%v|%v|%v|%v|%d|%v|%q", state, stateAt, finishedAt, turnEnd, toolRun, failedAt, agentError)
}

// stopWith is the Stop's order carrying snapshot n (n < 0: none).
func stopWith(n int64) AgentOrder {
	if n < 0 {
		return AgentOrder{Stop: true}
	}
	return AgentOrder{Stop: true, Background: sql.NullInt64{Int64: n, Valid: true}}
}

// Board #411: the Stop stores its snapshot of in-flight background subagents
// next to its `waiting`, stamped with the write; none or zero stores NULL.
func TestProj11_StopWriteStoresTheSnapshot(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
		t.Fatal("the Stop did not write")
	}
	s := storedSession(t, d, id)
	if s.Background != (sql.NullInt64{Int64: 2, Valid: true}) || !s.BackgroundAt.Equal(s.AgentStateAt) || !s.BackgroundAt.Equal(t0) {
		t.Fatalf("count %v at %v, want 2 at the state's time %v", s.Background, s.BackgroundAt, s.AgentStateAt)
	}

	for _, tc := range []struct {
		name  string
		order AgentOrder
	}{
		{"a zero count", stopWith(0)},
		{"no count", stopWith(-1)},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, tc.order)) {
			t.Fatalf("%s: the Stop did not write", tc.name)
		}
		requireNoBackground(t, d, id, tc.name)
	}
}

// Board #411 (db half): agent_background goes from NULL to a number only in
// the Stop's write — LowerTerminalBackground and every other `waiting` leave
// a NULL count alone.
func TestProj11_OnlyTheStopStartsBackground(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	// A non-Stop write ignores a snapshot it carries.
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false,
		AgentOrder{Background: sql.NullInt64{Int64: 3, Valid: true}})) {
		t.Fatal("the plain waiting did not write")
	}
	requireNoBackground(t, d, id, "a plain waiting")

	before := terminalRowSnapshot(t, d, id)
	one := int64(1)
	for _, count := range []*int64{nil, &one} {
		if w(d.LowerTerminalBackground(id, pid, agentStateUUID, t0.Add(time.Second), count, nil)) {
			t.Fatalf("LowerTerminalBackground(%v) wrote over a NULL count", count)
		}
		if after := terminalRowSnapshot(t, d, id); after != before {
			t.Fatalf("the row changed:\nbefore %s\nafter  %s", before, after)
		}
	}
}

// Board #411: LowerTerminalBackground only refreshes the report time and
// lowers the count of a counted `waiting`, never raises it and never touches
// another column.
func TestProj11_LowerTerminalBackgroundOnlyLowers(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	ptr := func(n int64) *int64 { return &n }

	// counted is a failed, finished `waiting` with a turn end, counted 3 at t0.
	counted := func() int64 {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(-time.Second), "",
			&AgentFailure{Error: "rate_limit"}, false, AgentOrder{})) {
			t.Fatal("the StopFailure did not write")
		}
		if !w(d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100)) {
			t.Fatal("the turn end did not write")
		}
		if _, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-01-01T00:00:00Z' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(3))) {
			t.Fatal("the Stop did not write")
		}
		requireBackground(t, d, id, 3, t0, "setup")
		return id
	}

	for _, tc := range []struct {
		name  string
		count *int64
		wantN int64
	}{
		{"a higher count", ptr(5), 3},
		{"a lower count", ptr(1), 1},
		{"a zero count", ptr(0), 0},
		{"no count", nil, 3},
	} {
		id := counted()
		others := otherAgentColumns(t, d, id)
		at := t0.Add(time.Second)
		if !w(d.LowerTerminalBackground(id, pid, agentStateUUID, at, tc.count, nil)) {
			t.Fatalf("%s: did not write", tc.name)
		}
		requireBackground(t, d, id, tc.wantN, at, tc.name)
		if got := otherAgentColumns(t, d, id); got != others {
			t.Fatalf("%s: other columns changed:\nbefore %s\nafter  %s", tc.name, others, got)
		}
	}

	for _, tc := range []struct {
		name      string
		setup     func(id int64)
		workbench int64
		uuid      string
		at        time.Time
	}{
		{"an equal stamp", nil, pid, agentStateUUID, t0},
		{"an older stamp", nil, pid, agentStateUUID, t0.Add(-time.Second)},
		{"another conversation", nil, pid, otherUUID, t0.Add(time.Second)},
		{"another workbench", nil, other, agentStateUUID, t0.Add(time.Second)},
		{"over approval", func(id int64) {
			if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "approval", t0.Add(time.Second), "", nil, false, AgentOrder{})) {
				t.Fatal("approval did not write")
			}
		}, pid, agentStateUUID, t0.Add(2 * time.Second)},
		{"over working", func(id int64) {
			// No write path leaves a count under `working`; the guard holds anyway.
			if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, pid, agentStateUUID, t0.Add(2 * time.Second)},
	} {
		id := counted()
		if tc.setup != nil {
			tc.setup(id)
		}
		before := terminalRowSnapshot(t, d, id)
		for _, count := range []*int64{nil, ptr(1)} {
			if w(d.LowerTerminalBackground(id, tc.workbench, tc.uuid, tc.at, count, nil)) {
				t.Fatalf("%s: wrote (count %v)", tc.name, count)
			}
			if after := terminalRowSnapshot(t, d, id); after != before {
				t.Fatalf("%s: the row changed:\nbefore %s\nafter  %s", tc.name, before, after)
			}
		}
	}
}

// Board #1710 (db half): a SubagentStart's report raises a count the Stop
// started — to the higher of the two, from 0 too — and stamps its time; it
// never lowers, never starts a count, and holds back over another state, an
// equal or older stamp, another conversation or workbench; no other column
// changes.
func TestProj11_RaiseTerminalBackgroundOnlyRaises(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	counted := func(n int64) int64 {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(3))) {
			t.Fatal("the Stop did not write")
		}
		// The count a SubagentStop lowered it to.
		if _, err := d.Exec(`UPDATE terminal_sessions SET agent_background = ? WHERE id = ?`, n, id); err != nil {
			t.Fatal(err)
		}
		requireBackground(t, d, id, n, t0, "setup")
		return id
	}

	for _, tc := range []struct {
		name          string
		stored, count int64
		wantN         int64
		garbledStamp  bool
	}{
		{"a higher count", 3, 5, 5, false},
		{"a lower count keeps it", 3, 1, 3, false},
		{"from zero", 0, 2, 2, false},
		{"zero over zero still reports", 0, 0, 0, false},
		{"an unreadable report stamp never blocks", 3, 2, 3, true},
	} {
		id := counted(tc.stored)
		if tc.garbledStamp {
			if _, err := d.Exec(`UPDATE terminal_sessions SET agent_background_at = 'garbage' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}
		others := otherAgentColumns(t, d, id)
		at := t0.Add(time.Second)
		if !w(d.RaiseTerminalBackground(id, pid, agentStateUUID, at, tc.count)) {
			t.Fatalf("%s: did not write", tc.name)
		}
		requireBackground(t, d, id, tc.wantN, at, tc.name)
		if got := otherAgentColumns(t, d, id); got != others {
			t.Fatalf("%s: other columns changed:\nbefore %s\nafter  %s", tc.name, others, got)
		}
	}

	for _, tc := range []struct {
		name      string
		setup     func(id int64)
		workbench int64
		uuid      string
		at        time.Time
	}{
		{"an equal stamp", nil, pid, agentStateUUID, t0},
		{"an older stamp", nil, pid, agentStateUUID, t0.Add(-time.Second)},
		{"another conversation", nil, pid, otherUUID, t0.Add(time.Second)},
		{"another workbench", nil, other, agentStateUUID, t0.Add(time.Second)},
		{"no count", func(id int64) {
			if _, err := d.Exec(`UPDATE terminal_sessions SET agent_background = NULL, agent_background_at = NULL WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, pid, agentStateUUID, t0.Add(time.Second)},
		{"over working", func(id int64) {
			if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, pid, agentStateUUID, t0.Add(2 * time.Second)},
	} {
		id := counted(1)
		if tc.setup != nil {
			tc.setup(id)
		}
		before := terminalRowSnapshot(t, d, id)
		if w(d.RaiseTerminalBackground(id, tc.workbench, tc.uuid, tc.at, 4)) {
			t.Fatalf("%s: wrote", tc.name)
		}
		if after := terminalRowSnapshot(t, d, id); after != before {
			t.Fatalf("%s: the row changed:\nbefore %s\nafter  %s", tc.name, before, after)
		}
	}
}

// Board #411 (db half): a Stop whose count differs from the stored
// `waiting`'s is a change — it writes and advances agent_state_at; a failed
// `waiting` keeps its error through a counted Stop and an idle notice.
func TestProj11_StopOverWaitingWithAnotherCountWrites(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
		t.Fatal("the first Stop did not write")
	}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, stopWith(1))) {
		t.Fatal("a Stop with another count did not write")
	}
	requireBackground(t, d, id, 1, t0.Add(time.Second), "a Stop with another count")
	if s := storedSession(t, d, id); !s.AgentStateAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("agent_state_at %v, want it advanced to %v", s.AgentStateAt, t0.Add(time.Second))
	}
	if w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(2*time.Second), "", nil, false, stopWith(1))) {
		t.Fatal("a Stop with the same count wrote a state")
	}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(3*time.Second), "", nil, false, stopWith(-1))) {
		t.Fatal("a Stop with no count over a counted waiting did not write")
	}
	requireNoBackground(t, d, id, "a Stop with no count")
	if s := storedSession(t, d, id); !s.AgentStateAt.Equal(t0.Add(3 * time.Second)) {
		t.Fatalf("agent_state_at %v, want it advanced to %v", s.AgentStateAt, t0.Add(3*time.Second))
	}

	// F3: a failed `waiting` keeps its error through a counted Stop and an
	// idle notice, which still write the count columns. Error outranks
	// background: agent_failed_at moves along with agent_state_at, so the
	// Desktop (failed only when agent_failed_at == agent_state_at) still
	// reads the row as failed.
	failed := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentState(failed, pid, agentStateUUID, "waiting", t0, "", &AgentFailure{Error: "rate_limit"}, false, AgentOrder{})) {
		t.Fatal("the StopFailure did not write")
	}
	requireFailedNow := func(at time.Time, what string) {
		t.Helper()
		s := storedSession(t, d, failed)
		want := AgentFailure{At: at.Format(agentStateAtLayout), Error: "rate_limit"}
		if s.AgentFailure == nil || *s.AgentFailure != want {
			t.Fatalf("after %s: failure %+v, want %+v", what, s.AgentFailure, want)
		}
		if got := AgentStateStamp(s.AgentStateAt); got != s.AgentFailure.At {
			t.Fatalf("after %s: agent_state_at %s != agent_failed_at %s: the row no longer reads failed", what, got, s.AgentFailure.At)
		}
	}
	if !w(d.SetTerminalAgentState(failed, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, stopWith(2))) {
		t.Fatal("a counted Stop over a failed waiting did not write")
	}
	requireBackground(t, d, failed, 2, t0.Add(time.Second), "a counted Stop over a failed waiting")
	requireFailedNow(t0.Add(time.Second), "the counted Stop")
	if !w(d.SetTerminalAgentState(failed, pid, agentStateUUID, "waiting", t0.Add(2*time.Second), "", nil, false, AgentOrder{})) {
		t.Fatal("an idle notice over a counted failed waiting did not write")
	}
	requireNoBackground(t, d, failed, "an idle notice over a counted failed waiting")
	requireFailedNow(t0.Add(2*time.Second), "the idle notice")
}

// Board #411 (db half): a main turn (a prompt, a main or a subagent's tool
// result), a StopFailure and an idle notice clear the count; a permission
// prompt keeps it.
func TestProj11_MainTurnAndIdleNoticeClearTheCount(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	for _, tc := range []struct {
		name     string
		state    string
		onlyFrom string
		failure  *AgentFailure
		prompt   bool
		order    AgentOrder
	}{
		{"a prompt", "working", "", nil, true, AgentOrder{}},
		{"a main-thread tool result", "working", "", nil, false, AgentOrder{ToolRun: true}},
		{"a StopFailure", "waiting", "", &AgentFailure{Error: "rate_limit"}, false, AgentOrder{}},
		{"an idle notice", "waiting", "", nil, false, AgentOrder{}},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWithShells(2, 1))) {
			t.Fatalf("%s: the Stop did not write", tc.name)
		}
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, tc.state, t0.Add(time.Second), tc.onlyFrom, tc.failure, tc.prompt, tc.order)) {
			t.Fatalf("%s: did not write", tc.name)
		}
		requireNoBackground(t, d, id, tc.name)
	}

	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
		t.Fatal("the Stop did not write")
	}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "approval", t0.Add(time.Second), "", nil, false, AgentOrder{})) {
		t.Fatal("approval did not write")
	}
	requireBackground(t, d, id, 2, t0, "a permission prompt")
	// A subagent's tool result after the grant: `working` outranks background.
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(2*time.Second), "approval", nil, false, AgentOrder{})) {
		t.Fatal("the subagent's working over approval did not write")
	}
	requireNoBackground(t, d, id, "a subagent's working over approval")
}

// Board #411: a new run (the mark or the stampless clear) and a conversation
// switch clear the count — and, since board #314, the chat question too.
func TestProj11_NewRunAndConversationSwitchClearTheCount(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	for _, tc := range []struct {
		name  string
		write func(id int64) (bool, error)
	}{
		{"MarkTerminalAgentRun", func(id int64) (bool, error) {
			return d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0.Add(time.Second), "")
		}},
		{"ClearTerminalAgentState", func(id int64) (bool, error) {
			return d.ClearTerminalAgentState(id, pid, agentStateUUID)
		}},
		{"SwitchTerminalAgentSessionID", func(id int64) (bool, error) {
			return d.SwitchTerminalAgentSessionID(id, pid, otherUUID)
		}},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWithShells(2, 1))) {
			t.Fatalf("%s: the Stop did not write", tc.name)
		}
		if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if turns, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "aalpha-1", true, t0); err != nil || turns == nil {
			t.Fatalf("%s: the agent turn did not write: %v", tc.name, err)
		}
		if !w(tc.write(id)) {
			t.Fatalf("%s: did not write", tc.name)
		}
		requireNoBackground(t, d, id, tc.name)
		requireNoChatQuestion(t, d, id, tc.name)
		requireNoAgentTurns(t, d, id, tc.name)
	}

	// A row holding nothing but a chat question is still cleared.
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0); err != nil {
		t.Fatal(err)
	}
	if !w(d.ClearTerminalAgentState(id, pid, agentStateUUID)) {
		t.Fatal("ClearTerminalAgentState left a row holding only a chat question")
	}
	requireNoChatQuestion(t, d, id, "a row holding only a question")

	// Board #543: so is a row holding nothing but agent turns.
	id = newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if _, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "aalpha-1", true, t0); err != nil {
		t.Fatal(err)
	}
	if !w(d.ClearTerminalAgentState(id, pid, agentStateUUID)) {
		t.Fatal("ClearTerminalAgentState left a row holding only agent turns")
	}
	requireNoAgentTurns(t, d, id, "a row holding only agent turns")
}

// Board #543 review: GetTerminalSession never reads agent_turns, so the
// readers that open a database without migrating it (`workbench asks`, the
// ask guard, refusing only databases older than 00107) keep working on a
// 00107 database.
func TestGetTerminalSessionNeedsNoAgentTurnsColumn(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if _, err := d.Exec(`ALTER TABLE terminal_sessions DROP COLUMN agent_turns`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetTerminalSession(id); err != nil {
		t.Fatalf("GetTerminalSession on a 00107 schema: %v", err)
	}
}

// Board #566 review: GetTerminalSession never reads agent_cwd or
// agent_cwd_at either (TerminalAgentCwd does), so the readers that open a
// database without migrating it keep working on a database without 00110.
func TestGetTerminalSessionNeedsNoCwdColumns(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	for _, col := range []string{"agent_cwd_at", "agent_cwd"} {
		if _, err := d.Exec(`ALTER TABLE terminal_sessions DROP COLUMN ` + col); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.GetTerminalSession(id); err != nil {
		t.Fatalf("GetTerminalSession on a pre-00110 schema: %v", err)
	}
}

// turnsOf is row id's stored agent turns.
func turnsOf(t *testing.T, d *DB, id int64) AgentTurns {
	t.Helper()
	turns, err := d.TerminalAgentTurns(id)
	if err != nil {
		t.Fatal(err)
	}
	return turns
}

// requireNoAgentTurns fails unless row id's agent_turns holds no turn (NULL,
// or only a new run's mark).
func requireNoAgentTurns(t *testing.T, d *DB, id int64, name string) {
	t.Helper()
	var raw sql.NullString
	if err := d.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if doc, _ := decodeAgentTurns(raw); len(doc.Turns) != 0 {
		t.Fatalf("%s: agent_turns kept: %s", name, raw.String)
	}
}

// Board #543 review: a turn stamped before the run's mark — a late async
// hook of the previous run — writes nothing; one of the new run does.
func TestProj11_LateHookOfThePreviousRunWritesNoTurn(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	if _, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "aold-1", true, t0); err != nil {
		t.Fatal(err)
	}
	if !w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0.Add(2*time.Second), "")) {
		t.Fatal("the run mark did not write")
	}
	requireNoAgentTurns(t, d, id, "after the mark")

	turns, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "aold-2", true, t0.Add(time.Second))
	if err != nil || turns != nil {
		t.Fatalf("a hook stamped before the mark wrote: %v, %v", turns, err)
	}
	requireNoAgentTurns(t, d, id, "after the late hook")

	turns, err = d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "anew-1", true, t0.Add(3*time.Second))
	if err != nil || !turns.Open("anew-1") || len(turns) != 1 {
		t.Fatalf("the new run's turn: %v, %v", turns, err)
	}
	var since string
	if err := d.QueryRow(`SELECT json_extract(agent_turns, '$.since') FROM terminal_sessions WHERE id = ?`, id).Scan(&since); err != nil {
		t.Fatal(err)
	}
	if since != AgentStateStamp(t0.Add(2*time.Second)) {
		t.Fatalf("the run mark went with the write: %q", since)
	}
}

// Board #543: each turn stamp only moves forward, so async hooks landing out
// of order never reopen a turn; a start and a stop at the same moment is
// closed.
func TestProj11_AgentTurnStampsOnlyMoveForward(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	record := func(start bool, at time.Time) AgentTurns {
		t.Helper()
		turns, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "aalpha-1", start, at)
		if err != nil || turns == nil {
			t.Fatalf("record: %v, %v", turns, err)
		}
		return turns
	}

	if turns := record(true, sec(2)); !turns.Open("aalpha-1") {
		t.Fatal("a start opens the turn")
	}
	if turns := record(false, sec(3)); !turns.Closed("aalpha-1") || turns.Open("aalpha-1") {
		t.Fatal("a later stop closes it")
	}
	if turns := record(true, sec(1)); !turns.Closed("aalpha-1") {
		t.Fatal("a late start stamped before the stop reopened the turn")
	}
	if turns := record(false, sec(1)); turns["aalpha-1"].Stop != AgentStateStamp(sec(3)) {
		t.Fatalf("an older stop moved the stamp back: %+v", turns["aalpha-1"])
	}
	if turns := record(true, sec(3)); !turns.Closed("aalpha-1") {
		t.Fatal("a start at the stop's own moment is closed")
	}
	want := AgentTurn{Start: AgentStateStamp(sec(3)), Stop: AgentStateStamp(sec(3))}
	if turnsOf(t, d, id)["aalpha-1"] != want {
		t.Fatalf("stored %+v, want %+v", turnsOf(t, d, id)["aalpha-1"], want)
	}
	if turns, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "", true, sec(9)); err != nil || turns != nil {
		t.Fatalf("an empty agent id recorded: %v, %v", turns, err)
	}
}

// Board #543: the turns are capped; the oldest closed turns go first, and the
// turn just recorded always stays.
func TestProj11_AgentTurnsCapDropsOldestClosed(t *testing.T) {
	t0 := time.Date(2026, 10, 11, 10, 0, 0, 0, time.UTC)
	stamp := func(n int) string { return AgentStateStamp(t0.Add(time.Duration(n) * time.Second)) }
	turns := AgentTurns{}
	for i := range maxAgentTurns {
		id := fmt.Sprintf("a%03d", i)
		if i%2 == 0 {
			turns[id] = AgentTurn{Start: stamp(i), Stop: stamp(i + 1)} // closed
		} else {
			turns[id] = AgentTurn{Start: stamp(i)} // open
		}
	}
	turns.record("new", false, stamp(1000)) // a closed turn, the newest
	if len(turns) != maxAgentTurns {
		t.Fatalf("len = %d, want %d", len(turns), maxAgentTurns)
	}
	if _, ok := turns["a000"]; ok {
		t.Fatal("the oldest closed turn stayed")
	}
	if _, ok := turns["a001"]; !ok {
		t.Fatal("an open turn went before a closed one")
	}
	if !turns.Closed("new") {
		t.Fatal("the turn just recorded went")
	}
}

// agentStateSnapshot is row id's agent state columns in one string.
func agentStateSnapshot(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var s string
	if err := d.QueryRow(`SELECT agent_state || agent_state_at || agent_background || agent_background_at ||
		COALESCE(finished_at, '-') || agent_turn_end || agent_tool_run FROM terminal_sessions WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// turnScopeCase is one agent turn write and whether it may land on the row.
type turnScopeCase struct {
	name      string
	workbench int64
	session   string
	wantWrite bool
}

// recordTurnScoped opens agent "a-<name>"'s turn at `at` for each case and
// fails when a write landed or was refused against the case's wantWrite.
func recordTurnScoped(t *testing.T, d *DB, id int64, at time.Time, cases []turnScopeCase) {
	t.Helper()
	for _, tc := range cases {
		turns, err := d.RecordTerminalAgentTurn(id, tc.workbench, tc.session, "a-"+tc.name, true, at)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if (turns != nil) != tc.wantWrite {
			t.Fatalf("%s: wrote = %v, want %v", tc.name, turns != nil, tc.wantWrite)
		}
	}
}

// Board #543: an agent turn write changes agent_turns only, and only on
// workbench pid's claude row of the conversation that reported it.
func TestProj11_AgentTurnWriteNeverTouchesTheState(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100)) {
		t.Fatal("the turn end did not write")
	}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
		t.Fatal("the Stop did not write")
	}
	others := otherAgentColumns(t, d, id)
	before := agentStateSnapshot(t, d, id)

	recordTurnScoped(t, d, id, t0.Add(time.Second), []turnScopeCase{
		{"its own conversation", pid, agentStateUUID, true},
		{"another conversation", pid, otherUUID, false},
		{"another workbench", other, agentStateUUID, false},
	})
	if got := agentStateSnapshot(t, d, id); got != before {
		t.Fatalf("the state columns moved: %q → %q", before, got)
	}
	if got := otherAgentColumns(t, d, id); got != others {
		t.Fatalf("other columns moved: %v → %v", others, got)
	}
	if got := turnsOf(t, d, id); len(got) != 1 || !got.Open("a-its own conversation") {
		t.Fatalf("turns = %+v", got)
	}
	if _, err := d.GetTerminalSession(id); err != nil {
		t.Fatalf("GetTerminalSession: %v", err)
	}
	// An unreadable stored value reads as no turns and is replaced, and the
	// write says so (ErrAgentTurnsUnreadable).
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_turns = 'not json' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	turns, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "aalpha-1", true, t0.Add(2*time.Second))
	if !errors.Is(err, ErrAgentTurnsUnreadable) || len(turns) != 1 || !turns.Open("aalpha-1") {
		t.Fatalf("after an unreadable value: %+v, %v", turns, err)
	}
}

// Board #411: EndTerminalBackground NULLs the count only while the row still
// carries the agent_background_at the probe read — a report or Stop that
// landed since wins — and never touches another column.
func TestEndTerminalBackgroundIsCompareAndClear(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	seen := t0.Format(agentStateAtLayout)
	w := writeResult(t)

	// counted is a finished `waiting` with a turn end, counted 2 at t0.
	counted := func() int64 {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100)) {
			t.Fatal("the turn end did not write")
		}
		if _, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-01-01T00:00:00Z' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
			t.Fatal("the Stop did not write")
		}
		requireBackground(t, d, id, 2, t0, "setup")
		return id
	}

	id := counted()
	others := otherAgentColumns(t, d, id)
	if !w(d.EndTerminalBackground(id, pid, agentStateUUID, seen)) {
		t.Fatal("the matching stamp did not clear")
	}
	requireNoBackground(t, d, id, "the matching stamp")
	if got := otherAgentColumns(t, d, id); got != others {
		t.Fatalf("other columns changed:\nbefore %s\nafter  %s", others, got)
	}
	if w(d.EndTerminalBackground(id, pid, agentStateUUID, seen)) {
		t.Fatal("a second end over a NULL count wrote")
	}

	for _, tc := range []struct {
		name      string
		setup     func(id int64)
		workbench int64
		uuid      string
	}{
		{"a newer report", func(id int64) {
			if !w(d.LowerTerminalBackground(id, pid, agentStateUUID, t0.Add(time.Second), nil, nil)) {
				t.Fatal("the heartbeat did not write")
			}
		}, pid, agentStateUUID},
		{"a newer Stop", func(id int64) {
			if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, stopWith(1))) {
				t.Fatal("the second Stop did not write")
			}
		}, pid, agentStateUUID},
		{"over working", func(id int64) {
			// No write path leaves a count under `working`; the guard holds anyway.
			if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, pid, agentStateUUID},
		{"another conversation", nil, pid, otherUUID},
		{"another workbench", nil, other, agentStateUUID},
	} {
		id := counted()
		if tc.setup != nil {
			tc.setup(id)
		}
		before := terminalRowSnapshot(t, d, id)
		if w(d.EndTerminalBackground(id, tc.workbench, tc.uuid, seen)) {
			t.Fatalf("%s: wrote", tc.name)
		}
		if after := terminalRowSnapshot(t, d, id); after != before {
			t.Fatalf("%s: the row changed:\nbefore %s\nafter  %s", tc.name, before, after)
		}
	}
}

// chatQuestionColumns reads row id's chat question columns.
func chatQuestionColumns(t *testing.T, d *DB, id int64) (sql.NullString, sql.NullString) {
	t.Helper()
	var q, at sql.NullString
	if err := d.QueryRow(`SELECT chat_question, chat_question_at FROM terminal_sessions WHERE id = ?`, id).
		Scan(&q, &at); err != nil {
		t.Fatal(err)
	}
	return q, at
}

// requireNoChatQuestion fails unless row id stores neither chat question column.
func requireNoChatQuestion(t *testing.T, d *DB, id int64, what string) {
	t.Helper()
	if q, at := chatQuestionColumns(t, d, id); q.Valid || at.Valid {
		t.Fatalf("%s: chat_question %v at %v, want both NULL", what, q, at)
	}
}

// requireChatQuestion fails unless row id stores question text asked at at.
func requireChatQuestion(t *testing.T, d *DB, id int64, text string, at time.Time, what string) {
	t.Helper()
	q, gotAt := chatQuestionColumns(t, d, id)
	var got ChatQuestion
	if !q.Valid || json.Unmarshal([]byte(q.String), &got) != nil || got.Question != text ||
		gotAt.String != AgentStateStamp(at) {
		t.Fatalf("%s: chat_question %v at %v, want %q at %s", what, q, gotAt, text, AgentStateStamp(at))
	}
}

func sampleChatQuestion(text string) ChatQuestion {
	return ChatQuestion{Question: text, Options: []ChatQuestionOption{
		{Label: "Postgres", Recommended: true}, {Label: "SQLite"},
	}}
}

func TestChatQuestionSetReplaceClear(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	shell := newAgentStateRow(t, d, pid, "shell", nil)
	t0 := time.Now().UTC().Truncate(time.Millisecond)

	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0); err != nil {
		t.Fatal(err)
	}
	q, _ := chatQuestionColumns(t, d, id)
	if want := `{"question":"Which DB?","options":[{"label":"Postgres","recommended":true},{"label":"SQLite","recommended":false}]}`; q.String != want {
		t.Fatalf("chat_question = %s, want %s", q.String, want)
	}
	requireChatQuestion(t, d, id, "Which DB?", t0, "set")

	if err := d.SetChatQuestion(id, pid, agentStateUUID, ChatQuestion{Question: "Ship it?"}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if q, _ := chatQuestionColumns(t, d, id); q.String != `{"question":"Ship it?","options":[]}` {
		t.Fatalf("a question without options stored %s, want an empty options array", q.String)
	}
	requireChatQuestion(t, d, id, "Ship it?", t0.Add(time.Second), "a newer Stop replaces")

	otherWorkbench := newTestWorkbench(t, d)
	for _, tc := range []struct {
		name      string
		id        int64
		workbench int64
		claude    string
		at        time.Time
	}{
		{"an older Stop", id, pid, agentStateUUID, t0},
		{"the same Stop again", id, pid, agentStateUUID, t0.Add(time.Second)},
		{"another conversation", id, pid, "other-uuid", t0.Add(time.Hour)},
		{"another workbench", id, otherWorkbench, agentStateUUID, t0.Add(time.Hour)},
		{"a shell row", shell, pid, agentStateUUID, t0.Add(time.Hour)},
		{"no such row", 999, pid, agentStateUUID, t0.Add(time.Hour)},
	} {
		err := d.SetChatQuestion(tc.id, tc.workbench, tc.claude, sampleChatQuestion("Late?"), tc.at)
		if !errors.Is(err, ErrChatQuestionNotRecorded) {
			t.Fatalf("%s: err = %v, want ErrChatQuestionNotRecorded", tc.name, err)
		}
	}
	requireChatQuestion(t, d, id, "Ship it?", t0.Add(time.Second), "after refused records")
	requireNoChatQuestion(t, d, shell, "the shell row")

	if err := d.ClearChatQuestionBefore(id, pid, "other-uuid", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	requireChatQuestion(t, d, id, "Ship it?", t0.Add(time.Second), "another conversation's clear")
	if err := d.ClearChatQuestionBefore(id, otherWorkbench, agentStateUUID, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	requireChatQuestion(t, d, id, "Ship it?", t0.Add(time.Second), "another workbench's clear")
	if err := d.ClearChatQuestionBefore(id, pid, agentStateUUID, t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	requireNoChatQuestion(t, d, id, "a later event clears")
	if err := d.ClearChatQuestionBefore(id, pid, agentStateUUID, t0.Add(3*time.Second)); err != nil {
		t.Fatalf("nothing to clear must not fail: %v", err)
	}
}

// A guard's record stamped before the row's newer run or turn is stale: it
// writes nothing. A waiting, an approval or a tool run's working stamped after
// it never refuses it.
func TestSetChatQuestionRefusesAStopOlderThanTheRun(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	for _, tc := range []struct {
		name  string
		write func(id int64) bool
	}{
		{"a new run marked after the Stop", func(id int64) bool {
			return w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0.Add(time.Second), ""))
		}},
		{"a prompt after the Stop", func(id int64) bool {
			return w(d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(time.Second), "", nil, true, AgentOrder{}))
		}},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !tc.write(id) {
			t.Fatalf("%s: did not write", tc.name)
		}
		before := terminalRowSnapshot(t, d, id)
		err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0)
		if !errors.Is(err, ErrChatQuestionNotRecorded) {
			t.Fatalf("%s: err = %v, want ErrChatQuestionNotRecorded", tc.name, err)
		}
		if after := terminalRowSnapshot(t, d, id); after != before {
			t.Fatalf("%s: the row changed\nbefore %s\nafter  %s", tc.name, before, after)
		}
	}

	for _, tc := range []struct {
		name  string
		state string
		order AgentOrder
	}{
		{"a waiting", "waiting", AgentOrder{}},
		{"an approval", "approval", AgentOrder{}},
		// The ended turn's async PostToolUse may land after the Stop.
		{"a tool run's working", "working", AgentOrder{ToolRun: true}},
	} {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, tc.state, t0.Add(time.Second), "", nil, false, tc.order)) {
			t.Fatalf("%s: did not write", tc.name)
		}
		if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0); err != nil {
			t.Fatalf("%s stamped after the Stop refused the record: %v", tc.name, err)
		}
	}
	// A run or turn not newer than the Stop never refuses it.
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0, "")) {
		t.Fatal("the mark did not write")
	}
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0); err != nil {
		t.Fatalf("a mark at the Stop's own time refused the record: %v", err)
	}
}

func TestClearChatQuestionBeforeKeepsANewerQuestion(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	asked := time.Now().UTC().Truncate(time.Millisecond)
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), asked); err != nil {
		t.Fatal(err)
	}
	for _, before := range []time.Time{asked.Add(-time.Second), asked} {
		if err := d.ClearChatQuestionBefore(id, pid, agentStateUUID, before); err != nil {
			t.Fatal(err)
		}
		requireChatQuestion(t, d, id, "Which DB?", asked, "an event not later than the question")
	}
	if err := d.ClearChatQuestionBefore(id, pid, agentStateUUID, asked.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	requireNoChatQuestion(t, d, id, "an event a millisecond later")

	// An unreadable stamp can never be raised, so any clear takes it.
	if _, err := d.Exec(`UPDATE terminal_sessions SET chat_question = '{}', chat_question_at = 'yesterday' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if err := d.ClearChatQuestionBefore(id, pid, agentStateUUID, asked.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	requireNoChatQuestion(t, d, id, "an unreadable stamp")
}

// chatQuestionRowAt stores a question asked at asked on a new claude row of
// pid over state, stamped asked+offset.
func chatQuestionRowAt(t *testing.T, d *DB, pid int64, asked time.Time, state string, offset time.Duration) int64 {
	t.Helper()
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`,
		state, AgentStateStamp(asked.Add(offset)), id); err != nil {
		t.Fatal(err)
	}
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), asked); err != nil {
		t.Fatal(err)
	}
	return id
}

// takeChatQuestionInTx runs TakeChatQuestion in its own transaction and
// fails the test on an error.
func takeChatQuestionInTx(t *testing.T, d *DB, id, pid int64, at string) *ChatQuestion {
	t.Helper()
	var q *ChatQuestion
	if err := d.WithTx(func(tx *sql.Tx) error {
		var err error
		q, err = d.TakeChatQuestion(tx, id, pid, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestTakeChatQuestionIsCompareAndTake(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	asked := time.Now().UTC().Truncate(time.Millisecond)
	at := AgentStateStamp(asked)
	row := func(state string, offset time.Duration) int64 {
		return chatQuestionRowAt(t, d, pid, asked, state, offset)
	}
	take := func(id int64, at string) *ChatQuestion { return takeChatQuestionInTx(t, d, id, pid, at) }

	id := row("waiting", 0)
	q := take(id, at)
	if q == nil || q.Question != "Which DB?" || len(q.Options) != 2 || !q.Options[0].Recommended {
		t.Fatalf("taken = %+v, want the stored question with its options", q)
	}
	requireNoChatQuestion(t, d, id, "after the take")
	if q := take(id, at); q != nil {
		t.Fatalf("a second take returned %+v", q)
	}

	for _, tc := range []struct {
		name   string
		state  string
		offset time.Duration
		at     string
	}{
		{"a mismatched at", "waiting", 0, AgentStateStamp(asked.Add(-time.Second))},
		{"a turn running", "working", 0, at},
		{"a permission prompt", "approval", 0, at},
		{"waiting stamped 31 s after", "waiting", 31 * time.Second, at},
		{"waiting stamped 30.001 s after", "waiting", 30*time.Second + time.Millisecond, at},
	} {
		id := row(tc.state, tc.offset)
		before := terminalRowSnapshot(t, d, id)
		if q := take(id, tc.at); q != nil {
			t.Fatalf("%s: taken %+v", tc.name, q)
		}
		if after := terminalRowSnapshot(t, d, id); after != before {
			t.Fatalf("%s: the row changed\nbefore %s\nafter  %s", tc.name, before, after)
		}
	}
	// Exactly 30 s is still in; -1 min: a waiting older than the question (a
	// repeated state keeps its first stamp) is still the turn end the
	// question waits on.
	for _, offset := range []time.Duration{29 * time.Second, 30 * time.Second, -time.Minute} {
		if q := take(row("waiting", offset), at); q == nil {
			t.Fatalf("waiting stamped %v from the question: not taken", offset)
		}
	}
}

func TestTakeChatQuestionRefusesForeignAndMissingRows(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	asked := time.Now().UTC().Truncate(time.Millisecond)
	at := AgentStateStamp(asked)

	// Another workbench's take, or one of a shell row whatever it holds, is
	// ErrNotInWorkbench and leaves the row.
	mine := chatQuestionRowAt(t, d, pid, asked, "waiting", 0)
	otherWorkbench := newTestWorkbench(t, d)
	shell := newAgentStateRow(t, d, pid, "shell", nil)
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?,
		chat_question = '{"question":"Q","options":[]}', chat_question_at = ? WHERE id = ?`, at, at, shell); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		id, workbench int64
	}{{"another workbench", mine, otherWorkbench}, {"a shell row", shell, pid}} {
		before := terminalRowSnapshot(t, d, tc.id)
		err := d.WithTx(func(tx *sql.Tx) error {
			q, err := d.TakeChatQuestion(tx, tc.id, tc.workbench, at)
			if q != nil {
				t.Errorf("%s: taken %+v", tc.name, q)
			}
			return err
		})
		if !errors.Is(err, ErrNotInWorkbench) {
			t.Fatalf("%s: err = %v, want ErrNotInWorkbench", tc.name, err)
		}
		if after := terminalRowSnapshot(t, d, tc.id); after != before {
			t.Fatalf("%s: the row changed\nbefore %s\nafter  %s", tc.name, before, after)
		}
	}

	err := d.WithTx(func(tx *sql.Tx) error {
		_, err := d.TakeChatQuestion(tx, 999, pid, at)
		return err
	})
	if !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a missing row: err = %v", err)
	}
}

// PROJ-11 (spec 2026-10-10-owner-asks-v2 Part 11.3): the chat question
// writes change only the two chat question columns.
func TestProj11_ChatQuestionWritesNeverTouchTheState(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?,
		finished_at = ?, agent_turn_end = 4096, agent_tool_run = 1, agent_background = 2, agent_background_at = ?
		WHERE id = ?`, AgentStateStamp(t0), AgentStateStamp(t0), AgentStateStamp(t0), id); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		n, at := backgroundColumns(t, d, id)
		return otherAgentColumns(t, d, id) + fmt.Sprintf("|%v|%v", n, at)
	}
	want := state()

	for _, tc := range []struct {
		name  string
		write func() error
	}{
		{"SetChatQuestion", func() error {
			return d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0)
		}},
		{"SetChatQuestion replacing", func() error {
			return d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Ship it?"), t0.Add(time.Second))
		}},
		{"ClearChatQuestionBefore", func() error {
			return d.ClearChatQuestionBefore(id, pid, agentStateUUID, t0.Add(2*time.Second))
		}},
		{"SetChatQuestion again", func() error {
			return d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0.Add(3*time.Second))
		}},
		{"TakeChatQuestion", func() error {
			return d.WithTx(func(tx *sql.Tx) error {
				q, err := d.TakeChatQuestion(tx, id, pid, AgentStateStamp(t0.Add(3*time.Second)))
				if err == nil && q == nil {
					err = errors.New("nothing taken")
				}
				return err
			})
		}},
	} {
		if err := tc.write(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := state(); got != want {
			t.Fatalf("%s changed the state columns\nwant %s\ngot  %s", tc.name, want, got)
		}
	}
	requireNoChatQuestion(t, d, id, "after the take")
}

// A mark stamped before the stored agent_state_at is a late hook of an
// earlier run: it changes nothing, the question included.
func TestOlderRunMarkOverANewerStateKeepsTheQuestion(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(-1))) {
		t.Fatal("the Stop did not write")
	}
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), t0); err != nil {
		t.Fatal(err)
	}
	before := terminalRowSnapshot(t, d, id)
	if w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0.Add(-time.Second), "")) {
		t.Fatal("an older mark wrote")
	}
	if after := terminalRowSnapshot(t, d, id); after != before {
		t.Fatalf("an older mark changed the row\nbefore %s\nafter  %s", before, after)
	}
}

// GetTerminalSession carries the stored chat_question_at, so a hook can skip
// the clear's write when there is nothing to clear.
func TestGetTerminalSessionReadsTheChatQuestionStamp(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if s := storedSession(t, d, id); s.ChatQuestionAt != "" {
		t.Fatalf("a fresh row reads chat_question_at %q", s.ChatQuestionAt)
	}
	at := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("Which DB?"), at); err != nil {
		t.Fatal(err)
	}
	if s := storedSession(t, d, id); s.ChatQuestionAt != AgentStateStamp(at) {
		t.Fatalf("chat_question_at = %q, want %q", s.ChatQuestionAt, AgentStateStamp(at))
	}
}

// rowExcept renders every column of row id but skip, for a byte-identical
// comparison of two rows (or one row before and after a write).
func rowExcept(t *testing.T, d *DB, id int64, skip ...string) string {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM terminal_sessions WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("row %d not found", id)
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	skipped := map[string]bool{}
	for _, c := range skip {
		skipped[c] = true
	}
	var out strings.Builder
	for i, c := range cols {
		if !skipped[c] {
			out.WriteString(fmt.Sprintf("%s=%#v;", c, vals[i]))
		}
	}
	return out.String()
}

// cwdRowSkip is what a cwd write may change, plus the row id that differs
// between twin rows.
var cwdRowSkip = []string{"id", "agent_cwd", "agent_cwd_at"}

// richCwdRow is a claude row of workbench pid with every agent column set: a
// Stop's counted `waiting` at t0 with a turn end, a chat question, an open
// agent turn and a finish. created_at and last_active_at are pinned to t0 too:
// their second-precision DB default would differ between twin rows inserted
// across a second boundary.
func richCwdRow(t *testing.T, d *DB, pid int64, t0 time.Time) int64 {
	t.Helper()
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0.Add(-time.Minute), "")) {
		t.Fatal("the run mark did not write")
	}
	if !w(d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100)) {
		t.Fatal("the turn end did not write")
	}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
		t.Fatal("the Stop did not write")
	}
	if err := d.SetChatQuestion(id, pid, agentStateUUID, sampleChatQuestion("ship it?"), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RecordTerminalAgentTurn(id, pid, agentStateUUID, "a-1", true, t0); err != nil {
		t.Fatal(err)
	}
	created := t0.Format("2006-01-02T15:04:05Z")
	if _, err := d.Exec(`UPDATE terminal_sessions SET finished_at = ?, finish_summary = 'done',
		created_at = ?, last_active_at = ? WHERE id = ?`,
		AgentStateStamp(t0), created, created, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// cwdStateWrite is one state write, run on twin rows with and without a cwd.
type cwdStateWrite struct {
	name   string
	state  string
	prompt bool
	order  AgentOrder
}

// Board #566: a cwd never changes anything but agent_cwd and agent_cwd_at —
// alone, inside a state write (the twin row without a cwd ends identical), or
// with the run mark.
func TestProj11_CwdWriteNeverTouchesTheState(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)

	alone := richCwdRow(t, d, pid, t0)
	before := rowExcept(t, d, alone, "agent_cwd", "agent_cwd_at")
	if !w(d.SetTerminalAgentCwd(alone, pid, agentStateUUID, "/tmp/wb/.claude/worktrees/mobile-a", t0.Add(time.Second))) {
		t.Fatal("the cwd alone did not write")
	}
	if got := rowExcept(t, d, alone, "agent_cwd", "agent_cwd_at"); got != before {
		t.Fatalf("the cwd alone moved other columns:\n%s\n%s", before, got)
	}

	for _, tc := range []cwdStateWrite{
		{name: "prompt", state: "working", prompt: true},
		{name: "tool run", state: "working", order: AgentOrder{ToolRun: true, SeenTurnEnd: sql.NullInt64{Int64: 100, Valid: true}}},
		{name: "stop", state: "waiting", order: stopWith(1)},
		{name: "approval", state: "approval"},
	} {
		plain, withCwd := richCwdRow(t, d, pid, t0), richCwdRow(t, d, pid, t0)
		at := t0.Add(time.Second)
		cwdOrder := tc.order
		cwdOrder.Cwd = "/tmp/wb"
		okPlain := w(d.SetTerminalAgentState(plain, pid, agentStateUUID, tc.state, at, "", nil, tc.prompt, tc.order))
		okCwd := w(d.SetTerminalAgentState(withCwd, pid, agentStateUUID, tc.state, at, "", nil, tc.prompt, cwdOrder))
		if !okPlain || !okCwd {
			t.Fatalf("%s: wrote %v (plain) / %v (cwd), want both", tc.name, okPlain, okCwd)
		}
		if a, b := rowExcept(t, d, plain, cwdRowSkip...), rowExcept(t, d, withCwd, cwdRowSkip...); a != b {
			t.Fatalf("%s: the cwd changed the state write:\n%s\n%s", tc.name, a, b)
		}
		if s := storedCwd(t, d, withCwd); s.Path != "/tmp/wb" || !s.At.Equal(at) {
			t.Fatalf("%s: cwd = %q at %v, want /tmp/wb at %v", tc.name, s.Path, s.At, at)
		}
	}

	plain, withCwd := richCwdRow(t, d, pid, t0), richCwdRow(t, d, pid, t0)
	mark := t0.Add(time.Second)
	if !w(d.MarkTerminalAgentRun(plain, pid, agentStateUUID, mark, "")) ||
		!w(d.MarkTerminalAgentRun(withCwd, pid, agentStateUUID, mark, "/tmp/wb")) {
		t.Fatal("a run mark did not write")
	}
	if a, b := rowExcept(t, d, plain, cwdRowSkip...), rowExcept(t, d, withCwd, cwdRowSkip...); a != b {
		t.Fatalf("the run's cwd changed the run mark:\n%s\n%s", a, b)
	}
}

// Board #566: a cwd reported earlier than (or at) the stored one's event
// writes nothing — alone or riding in a state write.
func TestProj11_OlderCwdNeverOverwritesANewerOne(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	newer := t0.Add(2 * time.Second)
	if !w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/b", newer)) {
		t.Fatal("the newer cwd did not write")
	}
	requireCwd := func(what string) {
		t.Helper()
		if s := storedCwd(t, d, id); s.Path != "/b" || !s.At.Equal(newer) {
			t.Fatalf("%s: cwd = %q at %v, want /b at %v", what, s.Path, s.At, newer)
		}
	}
	if w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/a", t0.Add(time.Second))) {
		t.Fatal("an older cwd alone wrote")
	}
	if w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/c", newer)) {
		t.Fatal("a cwd with an equal stamp alone wrote")
	}
	requireCwd("alone")

	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(time.Second), "", nil, true, AgentOrder{Cwd: "/a"})) {
		t.Fatal("the older state write did not land")
	}
	requireCwd("an older state write")
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", newer, "", nil, false, AgentOrder{Cwd: "/c"})) {
		t.Fatal("the equal-stamp state write did not land")
	}
	requireCwd("an equal-stamp state write")
}

func TestSetTerminalAgentCwdWritesOnlyAChange(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/a", t0)) {
		t.Fatal("the first cwd did not write")
	}
	before := terminalRowSnapshot(t, d, id)
	if w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/a", t0.Add(time.Second))) {
		t.Fatal("the same cwd wrote again")
	}
	if got := terminalRowSnapshot(t, d, id); got != before {
		t.Fatalf("the same cwd changed the row:\n%s\n%s", before, got)
	}
	if w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "", t0.Add(time.Second))) {
		t.Fatal("an empty cwd wrote")
	}
	// An unreadable stored stamp never blocks.
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_cwd_at = 'yesterday' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if !w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/b", t0)) {
		t.Fatal("an unreadable stamp blocked the cwd")
	}
	if s := storedCwd(t, d, id); s.Path != "/b" || !s.At.Equal(t0) {
		t.Fatalf("cwd = %q at %v, want /b at %v", s.Path, s.At, t0)
	}
}

func TestSetTerminalAgentCwdRowGuards(t *testing.T) {
	const otherUUID = "1b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	shell := newAgentStateRow(t, d, pid, "shell", agentStateUUID)
	for _, tc := range []struct {
		name      string
		row, wb   int64
		sessionID string
	}{
		{"another workbench", id, other, agentStateUUID},
		{"another conversation", id, pid, otherUUID},
		{"a shell row", shell, pid, agentStateUUID},
	} {
		if w(d.SetTerminalAgentCwd(tc.row, tc.wb, tc.sessionID, "/a", t0)) {
			t.Fatalf("%s: the cwd wrote", tc.name)
		}
	}
	if s := storedCwd(t, d, id); s.Path != "" {
		t.Fatalf("cwd = %q, want none", s.Path)
	}
}

func TestRunMarkStoresTheRunsCwdClearRemovesIt(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0, "/tmp/wb")) {
		t.Fatal("the run mark did not write")
	}
	if s := storedCwd(t, d, id); s.Path != "/tmp/wb" || !s.At.Equal(t0) {
		t.Fatalf("after the mark: cwd = %q at %v, want /tmp/wb at %v", s.Path, s.At, t0)
	}
	if !w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0.Add(time.Second), "")) {
		t.Fatal("the second run mark did not write")
	}
	if s := storedCwd(t, d, id); s.Path != "" || !s.At.IsZero() {
		t.Fatalf("a run with no cwd kept %q at %v", s.Path, s.At)
	}

	// A row holding only a cwd still has something to clear.
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state_at = NULL, agent_turns = NULL,
		agent_cwd = '/tmp/wb', agent_cwd_at = ? WHERE id = ?`, AgentStateStamp(t0), id); err != nil {
		t.Fatal(err)
	}
	if !w(d.ClearTerminalAgentState(id, pid, agentStateUUID)) {
		t.Fatal("the clear did not write")
	}
	if s := storedCwd(t, d, id); s.Path != "" || !s.At.IsZero() {
		t.Fatalf("the clear kept %q at %v", s.Path, s.At)
	}
}

func TestConversationSwitchKeepsTheCwd(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/tmp/wb", t0)) {
		t.Fatal("the cwd did not write")
	}
	if !w(d.SwitchTerminalAgentSessionID(id, pid, "new")) {
		t.Fatal("the switch did not write")
	}
	if s := storedCwd(t, d, id); s.Path != "/tmp/wb" || !s.At.Equal(t0) {
		t.Fatalf("the switch moved the cwd: %q at %v", s.Path, s.At)
	}
}

// Board #566 review: a run mark with no cwd leaves agent_cwd_at NULL; a
// cwd reported before the mark (a late async hook of the previous run) is
// still refused — alone or riding in a state write — and one at or after it
// is recorded.
func TestProj11_LateHookOfThePreviousRunWritesNoCwd(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0, "")) {
		t.Fatal("the run mark did not write")
	}
	early := t0.Add(-time.Second)
	if stored := storedCwd(t, d, id); !stored.RunStart.Equal(t0) || stored.WouldRecord("/old", early) {
		t.Fatalf("run start %v, WouldRecord(early) = %v; want %v and false",
			stored.RunStart, stored.WouldRecord("/old", early), t0)
	}
	if w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/old", early)) {
		t.Fatal("a cwd from before the run mark wrote")
	}
	// The state write's only path past the row's time guard with an older
	// stamp is a Stop over a tool run's `working`: it lands, so only the run
	// mark keeps its cwd out.
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0.Add(time.Second), "", nil, false,
		AgentOrder{ToolRun: true})) {
		t.Fatal("the new run's tool run did not write")
	}
	order := AgentOrder{Stop: true, Cwd: "/old"}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", early, "", nil, false, order)) {
		t.Fatal("the Stop over a tool run's working did not write")
	}
	if s := storedCwd(t, d, id); s.Path != "" || !s.At.IsZero() {
		t.Fatalf("the previous run's cwd landed: %q at %v", s.Path, s.At)
	}
	if !w(d.SetTerminalAgentCwd(id, pid, agentStateUUID, "/new", t0)) {
		t.Fatal("a cwd at the run mark did not write")
	}
	if s := storedCwd(t, d, id); s.Path != "/new" || !s.At.Equal(t0) {
		t.Fatalf("cwd = %q at %v, want /new at %v", s.Path, s.At, t0)
	}
}

// terminalSessionColumns reads every column of a row but id and the creation
// stamps, keyed by name, for comparing two rows.
func terminalSessionColumns(t *testing.T, d *DB, id int64) map[string]any {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM terminal_sessions WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("row %d missing", id)
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for i, c := range cols {
		switch c {
		case "id", "created_at", "last_active_at":
			continue
		}
		if b, ok := vals[i].([]byte); ok {
			vals[i] = string(b)
		}
		out[c] = vals[i]
	}
	return out
}

// The Go insert writes the same row as the Desktop's
// TerminalSessionQueries.create (its SQL copied here verbatim), for a target
// row in a worktree and for a codex row with every optional column NULL.
func TestCreateTerminalSessionMatchesDesktopColumns(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship it', '2026-01-01', '2026-12-31', ?)`, wb)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := res.LastInsertId()
	run := insertAutomationRunForTest(t, d)
	const desktopInsert = `INSERT INTO terminal_sessions
                    (project_id, kind, title, target_id, folder_path, agent_session_id,
                     worktree_branch, worktree_base, automation_run_id)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	for _, c := range []struct {
		name    string
		n       NewTerminalSession
		desktop []any
	}{
		{"claude in a worktree", NewTerminalSession{
			WorkbenchID: wb, Kind: "claude", Title: "Ship it", TargetID: target, FolderPath: "/repo/.claude/worktrees/a",
			AgentSessionID: "uuid-a", WorktreeBranch: "wt/a", WorktreeBase: "abc", AutomationRunID: run,
		}, []any{wb, "claude", "Ship it", target, "/repo/.claude/worktrees/a", "uuid-a", "wt/a", "abc", run}},
		{"codex in the folder", NewTerminalSession{
			WorkbenchID: wb, Kind: "codex", Title: "New session · 09:30", FolderPath: "/repo",
		}, []any{wb, "codex", "New session · 09:30", nil, "/repo", nil, nil, nil, nil}},
	} {
		goID, err := d.CreateTerminalSession(t.Context(), c.n)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		res, err := d.Exec(desktopInsert, c.desktop...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		swiftID, _ := res.LastInsertId()
		got, want := terminalSessionColumns(t, d, goID), terminalSessionColumns(t, d, swiftID)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s:\n go    %v\n swift %v", c.name, got, want)
		}
	}
	var before int
	if err := d.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	// The kind is the registered validator's to refuse (00262 dropped the
	// CHECKs naming the agents); a claude row's id is its caller's to supply
	// (sessionstart and the Desktop's create, by Caps.AppSessionID).
	if _, err := d.CreateTerminalSession(t.Context(), NewTerminalSession{WorkbenchID: wb, Kind: "gemini", Title: "x", FolderPath: "/repo"}); err == nil {
		t.Fatal("a row of an unknown kind was inserted")
	}
	var after int
	if err := d.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&after); err != nil || after != before {
		t.Fatalf("rows %d -> %d (%v): the refused row was written", before, after, err)
	}
}

func insertAutomationRunForTest(t *testing.T, d *DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO automations (slug, scope, path) VALUES ('a', 'personal', '/p/a.md')`)
	if err != nil {
		t.Fatal(err)
	}
	aid, _ := res.LastInsertId()
	res, err = d.Exec(`INSERT INTO automation_runs (automation_id, trigger, status) VALUES (?, 'manual', 'running')`, aid)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestPlaceTerminalSessionMovesTheRowAndRestampsIt(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id, err := d.CreateTerminalSession(t.Context(), NewTerminalSession{WorkbenchID: wb, Kind: "codex", Title: "s", FolderPath: "/repo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE terminal_sessions SET created_at = '2000-01-01T00:00:00Z' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if err := d.PlaceTerminalSession(t.Context(), id, "/repo/.claude/worktrees/s", "wt/s", "abc"); err != nil {
		t.Fatal(err)
	}
	var folder, branch, base, created string
	if err := d.QueryRow(`SELECT folder_path, worktree_branch, worktree_base, created_at FROM terminal_sessions WHERE id = ?`, id).
		Scan(&folder, &branch, &base, &created); err != nil {
		t.Fatal(err)
	}
	if folder != "/repo/.claude/worktrees/s" || branch != "wt/s" || base != "abc" || created == "2000-01-01T00:00:00Z" {
		t.Fatalf("placed row %q %q %q %q", folder, branch, base, created)
	}
	if err := d.PlaceTerminalSession(t.Context(), id+100, "/x", "wt/x", ""); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a gone row: %v", err)
	}
}

func TestSetTerminalSessionLaunchErrorIsAFailedWaiting(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, wb, "claude", "uuid-l")
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("é", 70)
	if err := d.SetTerminalSessionLaunchError(t.Context(), id, long, at); err != nil {
		t.Fatal(err)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentState.String != "waiting" || s.AgentFailure == nil || s.AgentFailure.At != AgentStateStamp(at) ||
		s.AgentFailure.Error != strings.Repeat("é", 60) || !s.AgentStateAt.Equal(at) {
		t.Fatalf("row %+v failure %+v", s, s.AgentFailure)
	}
	if err := d.SetTerminalSessionLaunchError(t.Context(), id+100, "x", at); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a gone row: %v", err)
	}
}

// The error of one launch is written while the row is still that launch's;
// launched again, moved to another conversation or gone, nothing is written.
func TestSetSessionLaunchErrorIsItsOwnLaunchsOnly(t *testing.T) {
	d := openTestDB(t)
	id := newAgentStateRow(t, d, newTestWorkbench(t, d), "claude", "uuid-l")
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	if _, err := d.Exec(`UPDATE terminal_sessions SET launch_gen = 3, finished_at = '2026-10-31T11:00:00Z' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	set := func(row int64, l SessionLaunch, keep bool) (reason string, finished bool) {
		t.Helper()
		if err := d.SetSessionLaunchError(t.Context(), row, l, "x", at, keep); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`SELECT COALESCE(agent_error, ''), finished_at IS NOT NULL FROM terminal_sessions WHERE id = ?`, id).
			Scan(&reason, &finished); err != nil {
			t.Fatal(err)
		}
		return reason, finished
	}
	own := SessionLaunch{Gen: 3, Conversation: "uuid-l"}
	for name, reason := range map[string]string{
		"an older launch":      func() string { r, _ := set(id, SessionLaunch{Gen: 2, Conversation: "uuid-l"}, false); return r }(),
		"another conversation": func() string { r, _ := set(id, SessionLaunch{Gen: 3}, false); return r }(),
		"a gone row":           func() string { r, _ := set(id+100, own, false); return r }(),
	} {
		if reason != "" {
			t.Fatalf("%s wrote %q", name, reason)
		}
	}
	if reason, finished := set(id, own, true); reason != "x" || !finished {
		t.Fatalf("a wake's own launch: %q, finished %v", reason, finished)
	}
	if reason, finished := set(id, own, false); reason != "x" || finished {
		t.Fatalf("its own launch: %q, finished %v", reason, finished)
	}
}

// The reason of a start that never reached its launch goes only on a row still
// as the insert left it: a recorded reason, a hook's state, a row launched
// again since and a gone row are not touched.
func TestSetSessionStartFailureIsForARowWithoutAState(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	type fields struct{ state, stateAt, failedAt, reason, finished string }
	read := func(id int64) (f fields) {
		t.Helper()
		if err := d.QueryRow(`SELECT COALESCE(agent_state, ''), COALESCE(agent_state_at, ''), COALESCE(agent_failed_at, ''),
			agent_error, COALESCE(finished_at, '') FROM terminal_sessions WHERE id = ?`, id).
			Scan(&f.state, &f.stateAt, &f.failedAt, &f.reason, &f.finished); err != nil {
			t.Fatal(err)
		}
		return f
	}
	set := func(id int64, reason string) bool {
		t.Helper()
		wrote, err := d.SetSessionStartFailure(t.Context(), id, 0, reason, at)
		if err != nil {
			t.Fatal(err)
		}
		return wrote
	}

	fresh, twin := newAgentStateRow(t, d, wb, "claude", "uuid-f"), newAgentStateRow(t, d, wb, "claude", "uuid-t")
	long := strings.Repeat("é", 70)
	if err := d.SetTerminalSessionLaunchError(t.Context(), twin, long, at); err != nil {
		t.Fatal(err)
	}
	if !set(fresh, long) || read(fresh) != read(twin) {
		t.Fatalf("a fresh row: %+v, want what the launch error writes: %+v", read(fresh), read(twin))
	}

	before := read(fresh)
	if set(fresh, "another reason") || read(fresh) != before {
		t.Fatalf("a row with a reason: %+v, want %+v", read(fresh), before)
	}

	working := newAgentStateRow(t, d, wb, "claude", "uuid-w")
	if _, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = ? WHERE id = ?`,
		AgentStateStamp(at), working); err != nil {
		t.Fatal(err)
	}
	before = read(working)
	if set(working, "x") || read(working) != before {
		t.Fatalf("a row with a running agent: %+v, want %+v", read(working), before)
	}
	if set(working+100, "x") {
		t.Fatal("a missing row: wrote")
	}

	// Launched again since (a reopen's touch), its agent silent so far: the
	// row is the newer launch's, finished_at included.
	again := newAgentStateRow(t, d, wb, "claude", "uuid-a")
	if _, err := d.Exec(`UPDATE terminal_sessions SET launch_gen = launch_gen + 1, finished_at = '2026-12-31T11:00:00Z' WHERE id = ?`,
		again); err != nil {
		t.Fatal(err)
	}
	before = read(again)
	if set(again, "x") || read(again) != before || before.finished == "" {
		t.Fatalf("a row launched again: %+v, want %+v", read(again), before)
	}
	if wrote, err := d.SetSessionStartFailure(t.Context(), again, 1, "x", at); err != nil || !wrote {
		t.Fatalf("the launch the row holds: wrote=%v err=%v", wrote, err)
	}
}

// Board #1019: an interrupt's `waiting` stores its turn end in the same
// UPDATE, under the tool run's SeenTurnEnd guard and the time order, and
// clears agent_tool_run; held back, it moves neither.
func TestSetTerminalAgentState_InterruptStoresTheTurnEnd(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := d.SetTerminalTurnEnd(id, pid, agentStateUUID, 100); err != nil {
		t.Fatal(err)
	}
	seen := sql.NullInt64{Int64: 100, Valid: true}
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "working", t0, "", nil, false,
		AgentOrder{ToolRun: true, SeenTurnEnd: seen}); err != nil || !ok {
		t.Fatalf("tool run: ok=%v err=%v", ok, err)
	}
	interrupt := func(at time.Time, seen sql.NullInt64) (bool, error) {
		return d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", at, "", nil, false,
			AgentOrder{Interrupt: true, SeenTurnEnd: seen, TurnEnd: sql.NullInt64{Int64: 250, Valid: true}})
	}
	for name, try := range map[string]func() (bool, error){
		"stale turn end": func() (bool, error) { return interrupt(t0.Add(time.Second), sql.NullInt64{}) },
		"older stamp":    func() (bool, error) { return interrupt(t0.Add(-time.Second), seen) },
	} {
		if ok, err := try(); err != nil || ok {
			t.Fatalf("%s: ok=%v err=%v", name, ok, err)
		}
		if s, _ := d.GetTerminalSession(id); s.AgentState.String != "working" || s.TurnEnd.Int64 != 100 {
			t.Fatalf("%s: state %q, turn end %v", name, s.AgentState.String, s.TurnEnd)
		}
	}
	if ok, err := interrupt(t0.Add(time.Second), seen); err != nil || !ok {
		t.Fatalf("interrupt: ok=%v err=%v", ok, err)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentState.String != "waiting" || s.ToolRun || s.TurnEnd.Int64 != 250 {
		t.Fatalf("state %q, tool run %v, turn end %v; want waiting, false, 250", s.AgentState.String, s.ToolRun, s.TurnEnd)
	}
}

// Board #1019: over a stored `waiting` (the turn opened without a
// UserPromptSubmit, no tool hook landed yet) an interrupt whose turn end
// moves still lands, storing it; one repeating the stored turn end does not.
func TestSetTerminalAgentState_InterruptOverWaitingMovesTheTurnEnd(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if ok, err := d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, AgentOrder{}); err != nil || !ok {
		t.Fatalf("waiting: ok=%v err=%v", ok, err)
	}
	interrupt := func(at time.Time, seen sql.NullInt64, end int64) (bool, error) {
		return d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", at, "", nil, false,
			AgentOrder{Interrupt: true, SeenTurnEnd: seen, TurnEnd: sql.NullInt64{Int64: end, Valid: true}})
	}
	if ok, err := interrupt(t0.Add(time.Second), sql.NullInt64{}, 300); err != nil || !ok {
		t.Fatalf("first interrupt: ok=%v err=%v", ok, err)
	}
	if s, _ := d.GetTerminalSession(id); s.AgentState.String != "waiting" || s.TurnEnd.Int64 != 300 {
		t.Fatalf("state %q, turn end %v; want waiting, 300", s.AgentState.String, s.TurnEnd)
	}
	seen := sql.NullInt64{Int64: 300, Valid: true}
	if ok, err := interrupt(t0.Add(2*time.Second), seen, 300); err != nil || ok {
		t.Fatalf("the same turn end is a repeat: ok=%v err=%v", ok, err)
	}
	if ok, err := interrupt(t0.Add(3*time.Second), seen, 420); err != nil || !ok {
		t.Fatalf("a later turn end: ok=%v err=%v", ok, err)
	}
	if s, _ := d.GetTerminalSession(id); s.TurnEnd.Int64 != 420 {
		t.Fatalf("turn end %v; want 420", s.TurnEnd)
	}
}

// Board #1712: the idle notice (KeepShells) ends the agent count but keeps a
// stored shell count and its stamp; over a row whose agents are already 0
// it is a repeat (nothing written); with no shells stored it clears all
// three as before.
func TestIdleNoticeKeepsBackgroundShells(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	w := writeResult(t)
	idle := AgentOrder{KeepShells: true}

	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWithShells(2, 1))) {
		t.Fatal("the Stop did not write")
	}
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Minute), "", nil, false, idle)) {
		t.Fatal("the idle notice over counted agents did not write")
	}
	requireBackground(t, d, id, 0, t0, "agents ended, the shells' stamp kept")
	if got := shellColumn(t, d, id); got.Int64 != 1 || !got.Valid {
		t.Fatalf("shells %v, want 1", got)
	}
	if w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(2*time.Minute), "", nil, false, idle)) {
		t.Fatal("a second idle notice over shells only wrote")
	}

	plain := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	if !w(d.SetTerminalAgentState(plain, pid, agentStateUUID, "waiting", t0, "", nil, false, stopWith(2))) {
		t.Fatal("the Stop did not write")
	}
	if !w(d.SetTerminalAgentState(plain, pid, agentStateUUID, "waiting", t0.Add(time.Minute), "", nil, false, idle)) {
		t.Fatal("the idle notice did not write")
	}
	requireNoBackground(t, d, plain, "no shells stored")
}

// Board #1712: EndTerminalBackgroundAgents ends only the agents, only on the
// stamp the probe read, only with shells counted; a second end is a no-op.
func TestEndTerminalBackgroundAgentsIsCompareAndClear(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	seen := t0.Format(agentStateAtLayout)
	w := writeResult(t)
	row := func(order AgentOrder) int64 {
		id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
		if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0, "", nil, false, order)) {
			t.Fatal("the Stop did not write")
		}
		return id
	}

	id := row(stopWithShells(2, 1))
	if w(d.EndTerminalBackgroundAgents(id, pid, agentStateUUID, t0.Add(-time.Second).Format(agentStateAtLayout))) {
		t.Fatal("ended on a stamp the probe did not read")
	}
	if !w(d.EndTerminalBackgroundAgents(id, pid, agentStateUUID, seen)) {
		t.Fatal("did not end the agents")
	}
	requireBackground(t, d, id, 0, t0, "agents ended")
	if got := shellColumn(t, d, id); got.Int64 != 1 {
		t.Fatalf("shells %v, want 1", got)
	}
	if w(d.EndTerminalBackgroundAgents(id, pid, agentStateUUID, seen)) {
		t.Fatal("a second end wrote")
	}
	if w(d.EndTerminalBackgroundAgents(row(stopWith(2)), pid, agentStateUUID, seen)) {
		t.Fatal("ended agents with no shells counted")
	}
}

// Board #1712: GetTerminalSession reads a database not yet migrated past
// 00186 (the readers that open without migrating) as no shells.
func TestGetTerminalSessionNeedsNoShellColumn(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	w := writeResult(t)
	if !w(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", time.Now(), "", nil, false, stopWith(2))) {
		t.Fatal("the Stop did not write")
	}
	if _, err := d.Exec(`ALTER TABLE terminal_sessions DROP COLUMN agent_background_shells`); err != nil {
		t.Fatal(err)
	}
	s, err := d.GetTerminalSession(id)
	if err != nil {
		t.Fatalf("GetTerminalSession on a pre-00186 schema: %v", err)
	}
	if s.BackgroundShells.Valid || s.Background.Int64 != 2 {
		t.Fatalf("background %v shells %v", s.Background, s.BackgroundShells)
	}
}

// closeRow is a finished-or-not terminal row of a new workbench for the
// phone close's helpers.
func closeRow(t *testing.T, d *DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'shell', 'Ship it', '/tmp/acme')`,
		newTestWorkbench(t, d))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

const (
	closeStampA = "2026-12-12T10:00:00.000000001Z"
	closeStampB = "2026-12-12T10:00:00.000000002Z"
)

// The phone close marks only an unmarked row (a Desktop delete that marked
// first wins), and keeps the first stamp.
func TestMarkTerminalDeleteRequested_OnlyWhenUnmarked(t *testing.T) {
	d := openTestDB(t)
	id := closeRow(t, d)
	ctx := t.Context()
	if ok, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampA); err != nil || !ok {
		t.Fatalf("first mark = %v, %v; want true", ok, err)
	}
	if ok, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampB); err != nil || ok {
		t.Fatalf("second mark = %v, %v; want false", ok, err)
	}
	if at, err := d.TerminalDeleteRequestedAt(ctx, id); err != nil || at != closeStampA {
		t.Fatalf("delete_requested_at = %q, %v; want %q", at, err, closeStampA)
	}
	if ok, err := d.MarkTerminalDeleteRequested(ctx, id+100, closeStampA); err != nil || ok {
		t.Fatalf("mark of a missing row = %v, %v; want false", ok, err)
	}
}

// The clear acts only on the close's own stamp: a mark another writer put
// there stays.
func TestClearTerminalDeleteRequested_OnlyItsOwnStamp(t *testing.T) {
	d := openTestDB(t)
	id := closeRow(t, d)
	ctx := t.Context()
	if _, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampA); err != nil {
		t.Fatal(err)
	}
	if err := d.ClearTerminalDeleteRequested(ctx, id, closeStampB); err != nil {
		t.Fatal(err)
	}
	if at, _ := d.TerminalDeleteRequestedAt(ctx, id); at != closeStampA {
		t.Fatalf("another stamp's clear left %q, want %q", at, closeStampA)
	}
	if err := d.ClearTerminalDeleteRequested(ctx, id, closeStampA); err != nil {
		t.Fatal(err)
	}
	if at, _ := d.TerminalDeleteRequestedAt(ctx, id); at != "" {
		t.Fatalf("its own clear left %q", at)
	}
}

// The DELETE removes the row only while it carries the close's own stamp.
func TestDeleteMarkedTerminalSession_OnlyItsOwnStamp(t *testing.T) {
	d := openTestDB(t)
	id := closeRow(t, d)
	ctx := t.Context()
	if _, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampA); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.DeleteMarkedTerminalSession(ctx, id, closeStampB); err != nil || ok {
		t.Fatalf("delete with another stamp = %v, %v; want false", ok, err)
	}
	if _, err := d.GetTerminalSession(id); err != nil {
		t.Fatalf("the row went with another stamp: %v", err)
	}
	if ok, err := d.DeleteMarkedTerminalSession(ctx, id, closeStampA); err != nil || !ok {
		t.Fatalf("delete with its own stamp = %v, %v; want true", ok, err)
	}
	if _, err := d.GetTerminalSession(id); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("the row stayed: %v", err)
	}
}

// A workbench's session rows, every kind, and no other workbench's.
func TestWorkbenchSessionIDs(t *testing.T) {
	d := openTestDB(t)
	a := closeRow(t, d)
	var wb int64
	if err := d.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, a).Scan(&wb); err != nil {
		t.Fatal(err)
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'claude', 'Ship', '/tmp/acme')`, wb)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := res.LastInsertId()
	closeRow(t, d) // another workbench
	got, err := d.WorkbenchSessionIDs(t.Context(), wb)
	if err != nil || !slices.Equal(got, []int64{a, b}) {
		t.Fatalf("ids = %v, %v; want [%d %d]", got, err, a, b)
	}
}

// close_session's DELETE keeps a parent that gained an agent sub-session
// (one being deleted included) after its own check; a shell row does not
// hold it, and the plain phone-close DELETE ignores children as before.
func TestDeleteMarkedChildlessTerminalSession_KeepsAParent(t *testing.T) {
	d := openTestDB(t)
	ctx := t.Context()
	id := closeRow(t, d)
	if _, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampA); err != nil {
		t.Fatal(err)
	}
	child := func(kind string) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, parent_session_id, delete_requested_at, agent_session_id)
			SELECT project_id, ?, 'Sub', folder_path, id, ?, CASE WHEN ? = 'shell' THEN NULL ELSE 'sess-child-' || ? END
			FROM terminal_sessions WHERE id = ?`, kind, closeStampB, kind, id, id)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := res.LastInsertId()
		return c
	}
	child("shell")
	if ok, err := d.DeleteMarkedChildlessTerminalSession(ctx, id, closeStampA, nil, nil); err != nil || !ok {
		t.Fatalf("delete with only a shell child = %v, %v; want true", ok, err)
	}

	id = closeRow(t, d)
	if _, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampA); err != nil {
		t.Fatal(err)
	}
	agent := child("claude")
	if ok, err := d.DeleteMarkedChildlessTerminalSession(ctx, id, closeStampA, nil, nil); err != nil || ok {
		t.Fatalf("delete with an agent child = %v, %v; want false", ok, err)
	}
	if at, _ := d.TerminalDeleteRequestedAt(ctx, id); at != closeStampA {
		t.Fatalf("the held row's mark = %q, want %q", at, closeStampA)
	}
	if _, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, agent); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.DeleteMarkedChildlessTerminalSession(ctx, id, closeStampA, nil, nil); err != nil || !ok {
		t.Fatalf("delete once the child is gone = %v, %v; want true", ok, err)
	}

	id = closeRow(t, d)
	if _, err := d.MarkTerminalDeleteRequested(ctx, id, closeStampA); err != nil {
		t.Fatal(err)
	}
	child("claude")
	if ok, err := d.DeleteMarkedTerminalSession(ctx, id, closeStampA); err != nil || !ok {
		t.Fatalf("the phone close's delete with a child = %v, %v; want true (unchanged)", ok, err)
	}
}

// What a launch asks of its row: a run's mark or a transcript path of that
// conversation. The mark outlives a turn and a change of the session id;
// broken agent_turns hold none. A row that holds another conversation, is
// being deleted or is gone does not answer.
func TestTerminalConversationRan(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := newAgentStateRow(t, d, pid, "claude", agentStateUUID)
	set := func(assign string) {
		t.Helper()
		if _, err := d.Exec(`UPDATE terminal_sessions SET `+assign+` WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	check := func(why, uuid string, want bool, wantErr error) {
		t.Helper()
		ran, err := d.TerminalConversationRan(context.Background(), id, uuid)
		if ran != want || !errors.Is(err, wantErr) {
			t.Errorf("%s: ran=%v err=%v, want %v %v", why, ran, err, want, wantErr)
		}
	}
	wrote := writeResult(t)
	check("new row", agentStateUUID, false, nil)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	if !wrote(d.MarkTerminalAgentRun(id, pid, agentStateUUID, t0, "")) {
		t.Fatal("not marked")
	}
	check("marked", agentStateUUID, true, nil)
	if !wrote(d.SetTerminalAgentState(id, pid, agentStateUUID, "waiting", t0.Add(time.Second), "", nil, false, AgentOrder{})) {
		t.Fatal("no state")
	}
	check("after a turn", agentStateUUID, true, nil)
	if !wrote(d.SwitchTerminalAgentSessionID(id, pid, codexOtherUUID)) {
		t.Fatal("not switched")
	}
	check("switched", codexOtherUUID, true, nil)
	check("the conversation before", agentStateUUID, false, ErrTerminalSessionNotFound)
	set(`agent_turns = NULL`)
	check("cleared", codexOtherUUID, false, nil)
	set(`agent_turns = '{"since":'`)
	check("broken turns", codexOtherUUID, false, nil)
	set(`agent_transcript_path = '/opt/acme/events.jsonl'`)
	check("a path", codexOtherUUID, true, nil)
	set(`delete_requested_at = '2026-01-01T00:00:00Z'`)
	check("being deleted", codexOtherUUID, false, ErrTerminalSessionNotFound)
}
