// Package sessionstate is the Go twin of the Desktop's SessionAgentStatus
// (WatchtowerCore/Models/SessionAgentStatus.swift): what a Claude Code or
// Codex session's workbench hooks last reported, resolved with the open asks
// into one state. The two sides are pinned by testdata/status_cases.json.
package sessionstate

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"watchtower/internal/db"
)

// Querier is the one read the package needs; *sql.DB, *sql.Tx and *sql.Conn
// satisfy it.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Row is what the state is resolved from: a terminal_sessions row, its open
// asks, and the start of the process run the caller (the session host) knows.
type Row struct {
	ID   int64
	Kind string
	// AgentState is the raw column; a value this build does not know reads as
	// no state.
	AgentState        *string
	AgentStateAt      *string
	FinishedAt        *string
	AgentFailedAt     *string
	AgentBackgroundAt *string
	ChatQuestionAt    *string
	AgentCwdAt        *string
	// AgentWatchIssue is agent_watch_issue; "" = none.
	AgentWatchIssue string
	AgentBackground *int
	// AgentBackgroundShells is agent_background_shells (board #1712).
	AgentBackgroundShells *int
	// Open asks of the session; the question and review ones are subsets.
	OpenAsks         int
	OpenQuestionAsks int
	OpenReviewAsks   int
	// SpecReviewRound is the highest round among the session's open asks
	// hidden in the spec review's author loop (db.AskInSpecLoopSQL); 0 = none.
	// Those asks are in none of the counts above.
	SpecReviewRound int
	// TerminalDialog: a call that may draw a dialog only the terminal answers
	// is under way (#3700, db.OpenTerminalDialog). It moves no state — the
	// hook writes `approval` for one that stays — but holds lines (DialogUp).
	TerminalDialog bool
	// AgentOpenTools is agent_open_tools, the tool calls open now of an agent
	// that reports no permission prompt; nil = none. ToolOpen reads it.
	AgentOpenTools *string
	// ToolsUnrecordedAt is db.ToolsUnrecorded of the row's own kind: the stamp of a change of
	// those calls the database refused; "" = none.
	ToolsUnrecordedAt string
	// RunStartedAt is the start of the live process run in the agent-state
	// stamp layout; "" = the session is not live. Load leaves it empty: only
	// the host knows the run.
	RunStartedAt string
	// LiveChildren is how many of the session's sub-sessions
	// (terminal_sessions.parent_session_id = ID, not being deleted) are live:
	// the session host has a run for them (spec 2026-11-18 §6.6 "live").
	// Load leaves it 0: only a caller that knows the host's runs fills it
	// (CountLiveChildren).
	LiveChildren int
	// DisplayOver is the Desktop's "shown over" background count (#411: two
	// failed staleness probes in a row), which only the Desktop knows and
	// reports to the hub (desktop_view); Load leaves it false. A count shown
	// over is no longer agents working.
	DisplayOver bool
}

// State is a session's effective status.
type State string

const (
	StateNotStarted    State = "not_started"
	StateRunning       State = "running"        // live, no hook state in this run
	StateMarkedIdle    State = "marked_idle"    // live, the run's mark and no turn yet
	StateWorking       State = "working"        //
	StateAgentsWorking State = "agents_working" // main turn over, background agents or shells run
	StateNeedsApproval State = "needs_approval"
	StateError         State = "error"
	StateStopped       State = "stopped"
	StateWaitingForYou State = "waiting_for_you" // an open question ask
	StateReadyToCheck  State = "ready_to_check"  // open asks, none a question
	StateFinished      State = "finished"
	StateSpecReview    State = "spec_review" // an ask in the spec review author loop, turn over
	// StateSubSessionsWorking: a live session whose own turn ended (idle, or
	// finished with no open ask) while at least one of its sub-sessions is
	// live (PROJ-11, spec 2026-11-18 §6.5 "a parent waiting for its children").
	StateSubSessionsWorking State = "sub_sessions_working"
)

// backgroundGrace is how long a background count of zero still shows as
// agents working (SessionBackgroundPolicy.grace).
const backgroundGrace = 120 * time.Second

// BackgroundShellCap is how long after their last report background shells
// still show as working (SessionBackgroundPolicy.shellCap, board #1712): a
// shell that never exits (a dev server) must not read as working forever,
// and nothing tells it from a long CI watch.
const BackgroundShellCap = 2 * time.Hour

// Resolve is SessionAgentStatus.effective: the hook states count only for a
// live session and only when written during the current run; finished and the
// open asks are not run-scoped. A count the Desktop shows over
// (Row.DisplayOver) is not agents working, as SessionAgentStatus.effective's
// displayOver.
//
// A live session that rests idle, or finished with no open ask, while
// sub-sessions of it are live (Row.LiveChildren) is sub_sessions_working: its
// turn is its children's, not the owner's. Once the last child is no longer
// live it shows its own state again.
// Background shells alone (no background agents) do not hold that back: the
// turn rests as it would without them, so a parent with a dev server running
// is still waiting on its children (no stop notice meanwhile).
func Resolve(r Row, now time.Time) State {
	s := resolveOwn(r, now)
	if r.LiveChildren == 0 || r.RunStartedAt == "" {
		return s
	}
	resting := s
	if s == StateAgentsWorking && !BackgroundAgentsRun(r, now) {
		bare := r
		bare.AgentBackgroundShells = nil
		resting = resolveOwn(bare, now)
	}
	if resting == StateStopped || (resting == StateFinished && r.OpenAsks == 0) {
		return StateSubSessionsWorking
	}
	return s
}

// resolveOwn is the session's own state, its sub-sessions aside.
func resolveOwn(r Row, now time.Time) State {
	live := r.RunStartedAt != ""
	hook := trustedHook(r)
	failed := hook == "waiting" && r.AgentFailedAt != nil && r.AgentStateAt != nil && *r.AgentFailedAt == *r.AgentStateAt
	switch {
	case hook == "approval":
		return StateNeedsApproval
	case failed:
		return StateError
	case hook == "working":
		return StateWorking
	case hook == "waiting" && !r.DisplayOver && backgroundRuns(r, now):
		return StateAgentsWorking
	}
	switch {
	case r.OpenAsks > 0 && r.OpenQuestionAsks == 0:
		return StateReadyToCheck
	case r.FinishedAt != nil:
		return StateFinished
	case r.OpenAsks > 0:
		return StateWaitingForYou
	case r.SpecReviewRound > 0:
		return StateSpecReview
	case hook == "waiting":
		return StateStopped
	case !live:
		return StateNotStarted
	case runMarked(r):
		return StateMarkedIdle
	}
	return StateRunning
}

// HooksReported reports whether the hooks wrote during the current run (a state or the run's
// mark) and are still heard, so a permission prompt on screen would show as needs_approval.
func HooksReported(r Row) bool {
	return r.RunStartedAt != "" && !EventsLost(r) && (trustedHook(r) != "" || runMarked(r))
}

// EventsLost reports whether the session's plugin lost its events in this run
// (db.EventsLost): its state is not known until the session is started again.
// SessionAgentStatus.eventsLost.
func EventsLost(r Row) bool { return db.EventsLost(r.Kind, r.AgentWatchIssue) }

// ToolOpen reports whether a tool call opened by the running process is still
// open, a subagent's too (db.ToolCallOpen). Such a call may be waiting at a
// permission prompt nothing reports, so a Return of ours is held; so is one
// while a change of the calls could not be written (ToolsUnrecordedAt). The state
// stays what the hooks say. SessionAgentStatus.toolOpen.
func ToolOpen(r Row) bool {
	return r.RunStartedAt != "" && (r.ToolsUnrecordedAt >= r.RunStartedAt ||
		r.AgentOpenTools != nil && db.ToolCallOpen(*r.AgentOpenTools, r.RunStartedAt))
}

// MayShowDialog reports whether a permission dialog may wait in the session's
// terminal: one does (NeedsApproval), a call of the session may be drawing one
// (DialogUp), or nobody can tell (EventsLost). It is
// the one test before every paste, Return and Esc of ours, since each of them
// could answer the dialog. s is Resolve's answer over r.
// Swift's TerminalCenter.dialogMayBeUp (SessionAgentStatus.mayShowDialog alone
// leaves the call out: the keys the owner types are judged by it).
func MayShowDialog(r Row, s State) bool { return DialogUp(r, s) || EventsLost(r) }

// TrustedHookAt is SessionAgentStatus.at: the agent_state_at of the hook
// state Resolve trusts (a known state written during the current run); ""
// when it trusts none.
func TrustedHookAt(r Row) string {
	if trustedHook(r) == "" {
		return ""
	}
	return *r.AgentStateAt
}

// IsIdle mirrors SessionControl.isIdle: the agent is idle for the current run
// when the session is live and either a hook state of this run says its turn
// ended (stopped, finished, waiting_for_you, ready_to_check, spec_review, error) or the run
// is marked and no turn began (marked_idle, whatever the asks say). Without a
// hook state of this run, finished and the asks alone do not make it idle.
// agents_working is not idle: it is in IsWorking only.
func IsIdle(r Row, s State) bool {
	if r.RunStartedAt == "" {
		return false
	}
	if trustedHook(r) == "" {
		return runMarked(r)
	}
	switch s {
	case StateStopped, StateFinished, StateWaitingForYou, StateReadyToCheck, StateSpecReview, StateError,
		StateSubSessionsWorking:
		return true
	case StateNotStarted, StateRunning, StateMarkedIdle, StateWorking, StateAgentsWorking, StateNeedsApproval:
	}
	return false
}

// IsWorking mirrors SessionControl.isWorking: the current turn works, or the
// main turn is over and background agents run. agents_working is in IsWorking
// and not in IsIdle.
func IsWorking(s State) bool { return s == StateWorking || s == StateAgentsWorking }

// MayEscalate reports whether the session's unanswered chat question may be
// raised to an owner ask now: never while a sub-session of it is live
// (PROJ-11, spec 2026-11-18 §6.5) — the parent waits on its children, not on
// the owner; once the last child stops the escalation's own rules apply.
func MayEscalate(r Row) bool { return r.LiveChildren == 0 }

// NeedsApproval reports whether a permission dialog waits (the lineCheck test
// on the needs-approval kind).
func NeedsApproval(s State) bool { return s == StateNeedsApproval }

// DialogUp reports whether a line typed now could answer a dialog: the state
// is Needs approval, or a call that draws a terminal dialog is under way and
// its `approval` is not written yet (the hook waits a few seconds, #3700).
func DialogUp(r Row, s State) bool { return NeedsApproval(s) || r.TerminalDialog }

// trustedHook is the stored hook state when the session is live and it was
// written at or after the run's start; "" otherwise (an unreadable stamp or an
// unknown value counts as none). Once the run's events are lost it is
// `working`, whatever a hook still under way then wrote.
func trustedHook(r Row) string {
	if !writtenThisRun(r) {
		return ""
	}
	if EventsLost(r) {
		return "working"
	}
	if r.AgentState == nil {
		return ""
	}
	switch s := *r.AgentState; s {
	case "working", "waiting", "approval":
		return s
	}
	return ""
}

func writtenThisRun(r Row) bool {
	if r.RunStartedAt == "" || r.AgentStateAt == nil {
		return false
	}
	start, ok := db.ParseAgentStateStamp(r.RunStartedAt)
	if !ok {
		return false
	}
	at, ok := db.ParseAgentStateStamp(*r.AgentStateAt)
	return ok && !at.Before(start)
}

// runMarked: no state at all (an unknown value may be a dialog of its own, so
// it vouches for nothing) and a stamp of this run.
func runMarked(r Row) bool { return r.AgentState == nil && writtenThisRun(r) }

// backgroundRuns is SessionBackgroundPolicy.verdict over the row's agent
// count, or its shellsRun over the row's shells.
func backgroundRuns(r Row, now time.Time) bool {
	return BackgroundAgentsRun(r, now) || BackgroundShells(r, now) > 0
}

// BackgroundAgentsRun is SessionBackgroundPolicy.verdict over the row's
// agent count: above zero, or lowered to zero within backgroundGrace.
func BackgroundAgentsRun(r Row, now time.Time) bool {
	if r.AgentBackground == nil {
		return false
	}
	reported, ok := backgroundReport(r, now)
	return ok && (*r.AgentBackground > 0 || now.Sub(reported) < backgroundGrace)
}

// BackgroundShells is the row's background shell count while
// SessionBackgroundPolicy.shellsRun says they run (reported under
// BackgroundShellCap ago); 0 otherwise.
func BackgroundShells(r Row, now time.Time) int {
	// Shells never count without the Stop's agent count beside them (the
	// Stop stores both), as SessionAgentStatus.backgroundWork.
	if r.AgentBackground == nil || r.AgentBackgroundShells == nil || *r.AgentBackgroundShells <= 0 {
		return 0
	}
	reported, ok := backgroundReport(r, now)
	if !ok || now.Sub(reported) >= BackgroundShellCap {
		return 0
	}
	return *r.AgentBackgroundShells
}

// StoppedSince is when a session Resolve reads as stopped became stopped:
// the stamp of its trusted hook state (the turn's end), or the end of its
// background when that came later — backgroundGrace after the agent count's
// report, BackgroundShellCap after it when shells were reported beside it.
// false when no hook state of this run is trusted.
func StoppedSince(r Row) (time.Time, bool) {
	at, ok := db.ParseAgentStateStamp(TrustedHookAt(r))
	if !ok {
		return time.Time{}, false
	}
	if r.AgentBackground == nil || r.AgentBackgroundAt == nil {
		return at, true
	}
	reported, ok := db.ParseAgentStateStamp(*r.AgentBackgroundAt)
	if !ok {
		return at, true
	}
	end := reported.Add(backgroundGrace)
	if r.AgentBackgroundShells != nil && *r.AgentBackgroundShells > 0 {
		end = reported.Add(BackgroundShellCap)
	}
	if end.After(at) {
		at = end
	}
	return at, true
}

// backgroundReport is the row's agent_background_at; false when absent,
// unreadable or in the future.
func backgroundReport(r Row, now time.Time) (time.Time, bool) {
	if r.AgentBackgroundAt == nil {
		return time.Time{}, false
	}
	reported, ok := db.ParseAgentStateStamp(*r.AgentBackgroundAt)
	if !ok || reported.After(now) {
		return time.Time{}, false
	}
	return reported, true
}

// Load reads the session's row and its open asks. RunStartedAt stays empty.
// A row being deleted (delete_requested_at, #1716) reads as missing:
// sql.ErrNoRows, as for a row that is gone.
func Load(ctx context.Context, q Querier, sessionID int64) (Row, error) {
	r := Row{ID: sessionID}
	// Before the row, as a kept tool change is written there first and then
	// removed, and after it, for one kept meanwhile.
	var file string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(file), '') FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return Row{}, fmt.Errorf("load session %d state: %w", sessionID, err)
	}
	kept := db.ToolsUnrecorded(file, sessionID)
	err := q.QueryRowContext(ctx, `
SELECT t.kind, t.agent_state, t.agent_state_at, t.finished_at, t.agent_failed_at,
       t.agent_background, t.agent_background_at, t.agent_background_shells, t.chat_question_at, t.agent_cwd_at,
       COALESCE(t.agent_watch_issue, ''),
       (SELECT COUNT(*) FROM owner_asks a WHERE a.session_id = t.id AND a.status = 'open' AND NOT `+db.AskInSpecLoopSQL("a")+`),
       (SELECT COUNT(*) FROM owner_asks a WHERE a.session_id = t.id AND a.status = 'open' AND NOT `+db.AskInSpecLoopSQL("a")+` AND a.kind = 'question'),
       (SELECT COUNT(*) FROM owner_asks a WHERE a.session_id = t.id AND a.status = 'open' AND NOT `+db.AskInSpecLoopSQL("a")+` AND a.kind = 'review'),
       `+db.SpecLoopRoundSQL("t.id")+`,
       EXISTS (SELECT 1 FROM permission_requests p WHERE p.terminal_session_id = t.id
               AND p.status = 'pending' AND p.terminal_call_id <> ''),
       t.agent_open_tools
FROM terminal_sessions t WHERE t.id = ? AND t.`+db.NotDeletingSQL, sessionID).Scan(
		&r.Kind, &r.AgentState, &r.AgentStateAt, &r.FinishedAt, &r.AgentFailedAt,
		&r.AgentBackground, &r.AgentBackgroundAt, &r.AgentBackgroundShells, &r.ChatQuestionAt, &r.AgentCwdAt,
		&r.AgentWatchIssue,
		&r.OpenAsks, &r.OpenQuestionAsks, &r.OpenReviewAsks, &r.SpecReviewRound, &r.TerminalDialog,
		&r.AgentOpenTools)
	if err != nil {
		return Row{}, fmt.Errorf("load session %d state: %w", sessionID, err)
	}
	r.ToolsUnrecordedAt = max(kept[r.Kind], db.ToolsUnrecorded(file, sessionID)[r.Kind])
	return r, nil
}

// RowsQuerier is the read CountLiveChildren needs; *sql.DB, *sql.Tx and
// *sql.Conn satisfy it.
type RowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// CountLiveChildren is Row.LiveChildren for session parentID: its direct
// sub-sessions (parent_session_id, not being deleted) for which live reports
// a run in the session host (spec 2026-11-18 §6.6).
func CountLiveChildren(ctx context.Context, q RowsQuerier, parentID int64, live func(int64) bool) (int, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id FROM terminal_sessions WHERE parent_session_id = ? AND `+db.NotDeletingSQL, parentID)
	if err != nil {
		return 0, fmt.Errorf("reading the sub-sessions of %d: %w", parentID, err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, fmt.Errorf("reading the sub-sessions of %d: %w", parentID, err)
		}
		if live(id) {
			n++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("reading the sub-sessions of %d: %w", parentID, err)
	}
	return n, nil
}
