package sessionline

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionstate"
)

var (
	runStart = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	gateNow  = runStart.Add(10 * time.Minute)
)

func ptr[T any](v T) *T { return &v }

// row is a live session of kind whose hooks wrote state at the time at (state "" is
// the run's mark: a stamp and no state).
func row(kind, state string, at time.Time) sessionstate.Row {
	r := sessionstate.Row{ID: 7, Kind: kind, RunStartedAt: db.AgentStateStamp(runStart), AgentStateAt: ptr(db.AgentStateStamp(at))}
	if state != "" {
		r.AgentState = ptr(state)
	}
	return r
}

// lost is row's session after its plugin lost its events.
func lost(state string) sessionstate.Row {
	r := row("opencode", state, runStart.Add(time.Minute))
	r.AgentWatchIssue = db.WatchIssueUnreadable
	return r
}

// Lost events hold the line whatever state is stored beside the mark, for an
// agent that takes lines while it works too, and refuse the Return.
func TestGate_LostEventsHoldEveryState(t *testing.T) {
	claude := sessionagent.CapsOf("claude")
	if !claude.TakesLineWhileWorking() {
		t.Fatal("claude takes no line while working: pick another row")
	}
	for _, state := range []string{"", "waiting", "working", "approval"} {
		r := lost(state)
		if hold, busy := GateWith(r, gateNow, claude); hold != HoldAgentBusy || busy {
			t.Errorf("%q: GateWith = (%q, %v), want held", state, hold, busy)
		}
		s := sessionstate.Resolve(r, gateNow)
		if fresh, submit, dialog, _ := Vouch(r, s, true); !fresh || submit || !dialog {
			t.Errorf("%q: Vouch = (%v, %v, %v), want no submit into a possible dialog", state, fresh, submit, dialog)
		}
	}
	codex := row("codex", "waiting", runStart.Add(time.Minute))
	codex.AgentWatchIssue = db.WatchIssueUnreadable // the rollout watch's own `unreadable`
	if hold, _ := Gate(codex, gateNow); hold != "" {
		t.Errorf("codex unreadable: hold = %q, want none", hold)
	}
}

type gateCase struct {
	name      string
	row       sessionstate.Row
	hold      string
	whileBusy bool
}

func runGate(t *testing.T, cases []gateCase) {
	t.Helper()
	for _, c := range cases {
		hold, busy := Gate(c.row, gateNow)
		if hold != c.hold || busy != c.whileBusy {
			t.Errorf("%s: Gate = (%q, %v), want (%q, %v)", c.name, hold, busy, c.hold, c.whileBusy)
		}
	}
}

// A Claude Code session takes the line while it works (Claude queues it to
// its next step), sent while busy; idle, it takes it plainly. Without a hook
// of this run it is neither idle nor known to work: held.
func TestGate_ClaudeTakesTheLineWhileWorking(t *testing.T) {
	at := runStart.Add(time.Minute)
	agentsWorking := row("claude", "waiting", at)
	agentsWorking.AgentBackground, agentsWorking.AgentBackgroundAt = ptr(2), ptr(db.AgentStateStamp(at))
	notLive := row("claude", "waiting", at)
	notLive.RunStartedAt = ""
	runGate(t, []gateCase{
		{"working", row("claude", "working", at), "", true},
		{"agents working", agentsWorking, "", true},
		{"stopped", row("claude", "waiting", at), "", false},
		{"marked idle", row("claude", "", at), "", false},
		{"no hook this run", row("claude", "working", runStart.Add(-time.Minute)), HoldAgentBusy, false},
		{"not live", notLive, HoldAgentBusy, false},
	})
}

// A Codex session takes the line only when idle: working holds it. The rule
// is the capability row's, never the kind's: a row that takes lines while
// working gets the line.
func TestGate_CodexOnlyWhenIdle(t *testing.T) {
	if _, ok := sessionagent.For(sessionagent.Kind("codex")); !ok {
		t.Fatal("the codex adapter is not registered: the cases below would read zero caps")
	}
	at := runStart.Add(time.Minute)
	runGate(t, []gateCase{
		{"working", row("codex", "working", at), HoldAgentBusy, false},
		{"stopped", row("codex", "waiting", at), "", false},
		{"marked idle", row("codex", "", at), "", false},
	})
	hold, busy := GateWith(row("codex", "working", at), gateNow, sessionagent.CapsOf("claude"))
	if hold != "" || !busy {
		t.Fatalf("GateWith(claude caps) = (%q, %v), want (\"\", true)", hold, busy)
	}
	if hold, _ := GateWith(row("claude", "waiting", at), gateNow, sessionagent.Caps{}); hold != "" {
		t.Fatalf("an idle row with no caps = %q, want the line", hold)
	}
}

// An OpenCode session takes the line only when idle. What is typed into its
// composer mid-turn is a steer message (L0-6: typed bytes, not a paste), but a
// form it opens mid-turn may raise no state, so the hold is Watchtower's.
func TestGate_OpenCodeOnlyWhenIdle(t *testing.T) {
	c := sessionagent.CapsOf("opencode")
	if !c.MidturnInput || !c.PhoneInput || c.TakesLineWhileWorking() {
		t.Fatalf("opencode caps = %+v", c)
	}
	at := runStart.Add(time.Minute)
	runGate(t, []gateCase{
		{"working", row("opencode", "working", at), HoldAgentBusy, false},
		{"stopped", row("opencode", "waiting", at), "", false},
		{"marked idle", row("opencode", "", at), "", false},
		{"no hook this run", row("opencode", "working", runStart.Add(-time.Minute)), HoldAgentBusy, false},
	})
}

// A Copilot session takes the line only at the end of a turn: its run mark
// comes with the first prompt, so a marked row has a turn starting, and it is
// not known to take a line mid-turn (no MidturnInput). The rule is the
// capability's: a row with MidturnInput takes the line at the mark.
func TestGate_CopilotOnlyAfterATurnEnded(t *testing.T) {
	if _, ok := sessionagent.For(sessionagent.Kind("copilot")); !ok {
		t.Fatal("the copilot adapter is not registered: the cases below would read zero caps")
	}
	at := runStart.Add(time.Minute)
	started := row("copilot", "", at)
	started.AgentStateAt = nil
	runGate(t, []gateCase{
		{"started, no prompt yet", started, HoldAgentBusy, false},
		{"the mark of an earlier run", row("copilot", "", runStart.Add(-time.Minute)), HoldAgentBusy, false},
		{"idle in an earlier run", row("copilot", "waiting", runStart.Add(-time.Minute)), HoldAgentBusy, false},
		{"the mark, a turn is starting", row("copilot", "", at), HoldAgentBusy, false},
		{"working", row("copilot", "working", at), HoldAgentBusy, false},
		{"needs approval", row("copilot", "approval", at), HoldNeedsApproval, false},
		{"stopped", row("copilot", "waiting", at), "", false},
	})
	if hold, _ := GateWith(row("copilot", "", at), gateNow, sessionagent.Caps{MidturnInput: true}); hold != "" {
		t.Fatalf("a marked row that takes mid-turn input = %q, want the line", hold)
	}
}

// The Return after a paste: an agent with no mid-turn input gets it only
// while the row still reads idle; any other keeps Vouch's word alone.
func TestMayReturn_OnlyAnIdleRowWithoutMidturnInput(t *testing.T) {
	at := runStart.Add(time.Minute)
	for _, c := range []struct {
		kind, state string
		want        bool
	}{
		{"copilot", "waiting", true}, {"copilot", "", false}, {"copilot", "working", false}, {"copilot", "approval", false},
		{"codex", "working", true}, {"claude", "working", true},
	} {
		if got := MayReturn(row(c.kind, c.state, at), gateNow, sessionagent.CapsOf(c.kind)); got != c.want {
			t.Errorf("MayReturn(%s, %q) = %v, want %v", c.kind, c.state, got, c.want)
		}
	}
}

// A permission prompt holds the line for every agent.
func TestGate_PermissionPromptHolds(t *testing.T) {
	at := runStart.Add(time.Minute)
	runGate(t, []gateCase{
		{"claude", row("claude", "approval", at), HoldNeedsApproval, false},
		{"codex", row("codex", "approval", at), HoldNeedsApproval, false},
		{"opencode", row("opencode", "approval", at), HoldNeedsApproval, false},
	})
}

// A line just submitted holds the next until a hook reports after it, or
// BusyAfterSubmit passed.
func TestGate_JustSubmittedHoldsUntilAHook(t *testing.T) {
	submitted := runStart.Add(5 * time.Minute)
	before := row("claude", "waiting", submitted.Add(-time.Second))
	cases := []struct {
		name      string
		submitted time.Time
		row       sessionstate.Row
		now       time.Time
		want      bool
	}{
		{"never submitted", time.Time{}, before, submitted.Add(time.Second), false},
		{"no hook since", submitted, before, submitted.Add(BusyAfterSubmit - time.Second), true},
		{"no trusted hook", submitted, row("claude", "", submitted.Add(-time.Second)), submitted.Add(time.Second), true},
		{"a hook at the submit", submitted, row("claude", "working", submitted), submitted.Add(time.Second), true},
		{"a hook since", submitted, row("claude", "working", submitted.Add(time.Second)), submitted.Add(2 * time.Second), false},
		{"settled", submitted, before, submitted.Add(BusyAfterSubmit), false},
	}
	for _, c := range cases {
		if got := JustSubmitted(c.submitted, c.row, c.now); got != c.want {
			t.Errorf("%s: JustSubmitted = %v, want %v", c.name, got, c.want)
		}
	}
}

// The Return goes only where the hooks vouch for the run (PROJ-12): a fresh
// read, hooks reported this run, no dialog; a dialog is answered, never
// submitted into.
func TestVouch_HooksVouchForTheRun(t *testing.T) {
	at := runStart.Add(time.Minute)
	cases := []struct {
		name              string
		row               sessionstate.Row
		fresh             bool
		canSubmit, dialog bool
	}{
		{"reported, fresh", row("claude", "waiting", at), true, true, false},
		{"marked, fresh", row("claude", "", at), true, true, false},
		{"stale read", row("claude", "waiting", at), false, false, false},
		{"no hooks this run", row("claude", "waiting", runStart.Add(-time.Minute)), true, false, false},
		{"dialog", row("claude", "approval", at), true, false, true},
	}
	for _, c := range cases {
		s := sessionstate.Resolve(c.row, gateNow)
		fresh, can, dlg, _ := Vouch(c.row, s, c.fresh)
		if fresh != c.fresh || can != c.canSubmit || dlg != c.dialog {
			t.Errorf("%s: Vouch = (%v, %v, %v), want (%v, %v, %v)", c.name, fresh, can, dlg, c.fresh, c.canSubmit, c.dialog)
		}
	}
}

// Load reads the row, stamps the live run's start and resolves its state; a
// row that is gone is sql.ErrNoRows.
func TestLoad_StampsTheRunAndResolves(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := db.AgentStateStamp(runStart.Add(time.Minute))
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'claude', '/tmp/acme', 'c-1', 'working', ?)`, wb, at)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	ctx := t.Context()

	s, r, err := Load(ctx, d, sid, runStart, gateNow)
	if err != nil {
		t.Fatal(err)
	}
	if r.RunStartedAt != db.AgentStateStamp(runStart) || s != sessionstate.StateWorking {
		t.Fatalf("Load = %q, run %q; want working in the run", s, r.RunStartedAt)
	}
	if s, _, err := Load(ctx, d, sid, time.Time{}, gateNow); err != nil || s != sessionstate.StateNotStarted {
		t.Fatalf("Load without a run = %q, %v; want not_started", s, err)
	}
	if _, _, err := Load(ctx, d, sid+100, runStart, gateNow); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Load missing = %v, want sql.ErrNoRows", err)
	}
}

// #3700: a call that may draw a terminal dialog holds lines from its start,
// before the state says approval, and gives them back when it ends.
func TestProj12_TerminalDialogHoldsLinesWhileWorking(t *testing.T) {
	r := row("claude", "working", runStart.Add(time.Minute))
	r.TerminalDialog = true
	if hold, _ := Gate(r, gateNow); hold != HoldNeedsApproval {
		t.Fatalf("hold = %q", hold)
	}
	if _, submit, dialog, _ := Vouch(r, sessionstate.StateWorking, true); submit || !dialog {
		t.Fatalf("Vouch = submit %v, dialog %v", submit, dialog)
	}
	r.TerminalDialog = false
	if hold, busy := Gate(r, gateNow); hold != "" || !busy {
		t.Fatalf("released: hold = %q, busy %v", hold, busy)
	}
	if _, submit, _, _ := Vouch(r, sessionstate.StateWorking, true); !submit {
		t.Fatal("released: no Return")
	}
}

// An open tool call may be waiting at a permission prompt the agent does not
// report: no Return while it is open, and toolOpen says it is the only
// reason. At a dialog, without hooks or on a stale read it is not.
func TestProj12_OpenToolCallHoldsTheReturn(t *testing.T) {
	at := runStart.Add(time.Minute)
	open := `{"c-1":{"3":"` + db.AgentStateStamp(at) + `"}}`
	for _, c := range []struct {
		name                string
		row                 sessionstate.Row
		fresh               bool
		canSubmit, toolOpen bool
	}{
		{"working", row("agy", "working", at), true, false, true},
		{"idle, a subagent's call", row("agy", "waiting", at), true, false, true},
		{"stale read", row("agy", "working", at), false, false, false},
		{"no hooks this run", row("agy", "waiting", runStart.Add(-time.Minute)), true, false, false},
		{"dialog", row("claude", "approval", at), true, false, false},
	} {
		c.row.AgentOpenTools = &open
		s := sessionstate.Resolve(c.row, gateNow)
		if _, can, _, tool := Vouch(c.row, s, c.fresh); can != c.canSubmit || tool != c.toolOpen {
			t.Errorf("%s: Vouch = submit %v, tool open %v; want %v, %v", c.name, can, tool, c.canSubmit, c.toolOpen)
		}
	}
	r := row("agy", "working", at)
	if _, can, _, tool := Vouch(r, sessionstate.StateWorking, true); !can || tool {
		t.Errorf("no call open: Vouch = submit %v, tool open %v", can, tool)
	}
}
