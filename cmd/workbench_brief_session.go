package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
	"watchtower/internal/tools"
)

// terminalSessionEnv names the terminal_sessions row a Desktop-launched
// claude runs in; TerminalCenter sets it for a claude row's process only (a
// dual path with Swift `TerminalLaunch.sessionRowEnv`). The ask tools read
// the same variable.
const terminalSessionEnv = tools.TerminalSessionEnv

// sessionRecordBusyTimeout bounds one wait for the write lock of a
// synchronous hook write — the Stop hook's, the SessionStart's run mark or
// clear, a codex hook's: a daemon holding it fails the record as one line
// instead of eating the hook's budget. The async state hooks and the
// SessionStart's id move wait longer (stateHookLockWait, board #988).
const sessionRecordBusyTimeout = time.Second

// sessionStartInputWait bounds the wait for the hook input: Claude Code
// writes it and closes stdin at once. A var for tests.
var sessionStartInputWait = time.Second

// sessionSwitchSources are the SessionStart sources that may put the
// terminal on another conversation than the stored one: /clear starts a new
// session id, a resume (the --resume launch, --continue or the in-session
// /resume picker) continues the picked one, a fork branches into a new one,
// and compaction is taken whether or not it rotates the id (a same id is a
// no-op). "startup" is left out on purpose: the launch's own id is already
// stored, and a nested headless `claude -p` the agent runs from its shell
// inherits the env var and starts with "startup" — it must not take the row.
var sessionSwitchSources = map[string]bool{"clear": true, "compact": true, "resume": true, "fork": true}

// newRunSources are the SessionStart sources of a new process run — the
// Desktop's launch (`--session-id`) and its relaunch (`--resume`): the row's
// agent state from the previous run is cleared (board #312), and with the
// session state hooks the run is marked (board #396). /clear and compaction
// — a manual /compact or one Claude Code runs by itself while idle —
// continue the same run, so its state stays.
var newRunSources = map[string]bool{"startup": true, "resume": true}

// recordTerminalSessionID keeps an embedded terminal's row on the Claude
// Code conversation it is in (board #160): the Desktop relaunches the stored
// id, so after /clear it would otherwise resume the pre-clear conversation.
// A new process run also starts the row's agent state anew
// (`newRunSources`), after the id moved, so the write's guard sees the final
// id; a nested `claude -p` has another id and writes nothing. nil when there is nothing
// to record — no env var (not a Desktop-launched session), another source,
// a row that is gone or already current; an error means the row may still
// name the previous conversation or keep the previous run's state. Never
// panics: the hook must exit 0.
func recordTerminalSessionID(h harness.Harness, stdin io.Reader, workbenchID int64) (start sessionStart, err error) {
	defer func() {
		if r := recover(); r != nil {
			start, err = sessionStart{}, fmt.Errorf("panic: %v", r)
		}
	}()
	rowID, ok, err := terminalSessionRowID()
	if !ok || err != nil {
		return sessionStart{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionStartInputWait)
	hook, err := readHookEvent(ctx, stdin, hookStdinLimit, h)
	cancel()
	if errors.Is(err, io.EOF) {
		return sessionStart{}, nil // a manual run with stdin closed
	}
	if err != nil {
		return sessionStart{}, fmt.Errorf("reading the hook input: %w", err)
	}
	start.ev = hook
	switches, newRun := sessionSwitchSources[hook.Source], newRunSources[hook.Source]
	if !switches && !newRun {
		return start, nil
	}
	if !harness.ValidSessionID(h.ID(), hook.SessionID) {
		return start, fmt.Errorf("the %s hook input carries no session id (%q)", hook.Source, briefClip(hook.SessionID, 40))
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return start, err
	}
	defer database.Close()
	err = applySessionStart(database, rowID, workbenchID, agentkind.Kind(h.ID()), hook.SessionID, hookCwd("SessionStart", "", hook.Cwd),
		switches, newRun)
	own, ownErr := rowOnConversation(database, rowID, hook.SessionID)
	start.own = own
	return start, errors.Join(err, ownErr)
}

// applySessionStart moves row rowID to conversation sessionID when the
// source switched conversations, and on a new run marks it when the
// workbench's folder has the session state hooks (MarkTerminalAgentRun: the
// hooks run, no turn yet — PROJ-12's Return, board #396), else clears the
// previous run's state without a stamp. cwd is the run's working directory
// (hookCwd), stored with the mark.
func applySessionStart(database *db.DB, rowID, workbenchID int64, kind agentkind.Kind, sessionID, cwd string, switches, newRun bool) error {
	// Read first: a relaunch without the state hooks and with nothing to
	// clear must not wait for the write lock.
	row, err := database.GetTerminalSession(rowID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return nil // deleted while its terminal ran
	}
	if err != nil {
		return err
	}
	if row.Kind != string(kind) {
		// A nested claude run from another agent's row (a codex shell)
		// inherits the env var: it never takes that row, not even a NULL id.
		return nil
	}
	writes, planErr := planSessionStart(database, row, workbenchID, sessionID, switches, newRun)
	writes.cwd = cwd
	if err := writes.apply(database, rowID, workbenchID, sessionID); err != nil {
		return errors.Join(err, planErr)
	}
	return planErr
}

// sessionStartWrites is what a SessionStart hook writes on its row.
type sessionStartWrites struct {
	moveID, markRun, clearState bool
	cwd                         string // the run's working directory the mark stores; "" = none
}

// planSessionStart decides the writes for row. A nested `claude -p`
// (another id, no switch) owns no run of the row and is not even asked
// about the hooks; a failed read of the hooks (or of the cwd a clear
// decides on) neither marks nor clears, but the id still moves (board #160)
// and the error is returned with the plan.
func planSessionStart(database *db.DB, row *db.TerminalSession, workbenchID int64, sessionID string,
	switches, newRun bool) (sessionStartWrites, error) {
	moveID := switches && row.AgentSessionID.String != sessionID
	if !newRun || (!moveID && row.AgentSessionID.String != sessionID) {
		return sessionStartWrites{moveID: moveID}, nil
	}
	hooks, err := workbenchHasStateHooks(database, workbenchID)
	if err != nil {
		return sessionStartWrites{moveID: moveID}, fmt.Errorf("reading the workbench's state hooks: %w", err)
	}
	if hooks {
		return sessionStartWrites{moveID: moveID, markRun: true}, nil
	}
	clearState, err := hasRunState(database, row)
	return sessionStartWrites{moveID: moveID, clearState: clearState}, err
}

// hasRunState says the row keeps anything of a run: a state, its stamp, a
// turn order or a working directory (read apart, TerminalAgentCwd, only
// when the row holds nothing else).
func hasRunState(database *db.DB, row *db.TerminalSession) (bool, error) {
	if row.AgentState.Valid || !row.AgentStateAt.IsZero() || row.TurnEnd.Valid || row.ToolRun {
		return true, nil
	}
	cwd, err := database.TerminalAgentCwd(row.ID)
	if err != nil {
		return false, fmt.Errorf("reading the row's working directory: %w", err)
	}
	return cwd.Path != "" || !cwd.At.IsZero(), nil
}

// apply makes the writes, the id move first so the mark's or the clear's
// guard sees the final id; with none it does not wait for the write lock.
func (w sessionStartWrites) apply(database *db.DB, rowID, workbenchID int64, sessionID string) error {
	if !w.moveID && !w.markRun && !w.clearState {
		return nil
	}
	before := closeEndedDialogs(database, rowID)
	writeErr := w.write(database, rowID, workbenchID, sessionID)
	after := closeEndedDialogs(database, rowID)
	return errors.Join(before, writeErr, after)
}

// closeEndedDialogs closes the terminal dialogs (#3700) of the run or
// conversation that ended, before the id moves and again after the writes. A
// hook of theirs that runs after the writes is foreign or older than the run
// mark, and opens nothing; the second close takes one that ran before them. No
// dialog of the new run is open yet: no tool of it runs until this sync hook
// returns. A failure never costs the id move; the read keeps the common case
// off the lock.
func closeEndedDialogs(database *db.DB, rowID int64) error {
	open, err := database.OpenTerminalDialogs(rowID)
	if err != nil || len(open) == 0 {
		return err
	}
	return hookLockWait{}.write(database, func() error { return database.CloseTerminalDialogs(rowID, open, hookNow()) })
}

// write is apply's writes.
func (w sessionStartWrites) write(database *db.DB, rowID, workbenchID int64, sessionID string) error {
	if w.moveID {
		// The state hooks' longer wait with one retry (board #988, ask
		// #525): a lost move leaves the row on the old conversation, and
		// every later hook of the new one is dropped as foreign. Bounded by
		// stateHookBudget: with the 1 s input wait, the mark's or clear's
		// 1 s and the channel registration's 1 s (registerRouteWait), at
		// most ~7.5 s of waiting before the brief prints (1 s more for each
		// closeEndedDialogs that finds a terminal dialog, two at most),
		// inside the hook's 10 s timeout. A Codex hook registers no channel (codex-run's relay
		// does), and spends that 1 s on the route thread's wait instead.
		move := stateHookLockWait.until(lockNow().Add(stateHookBudget))
		if err := move.write(database, func() error {
			_, err := switchTerminalAgentSessionID(database, rowID, workbenchID, sessionID)
			return err
		}); err != nil {
			return err
		}
	}
	if err := database.SetBusyTimeout(sessionRecordBusyTimeout); err != nil {
		return err
	}
	if w.markRun {
		if _, err := database.MarkTerminalAgentRun(rowID, workbenchID, sessionID, hookNow(), w.cwd); err != nil {
			return fmt.Errorf("marking the new run: %w", err)
		}
	}
	if w.clearState {
		if _, err := database.ClearTerminalAgentState(rowID, workbenchID, sessionID); err != nil {
			return fmt.Errorf("clearing the previous run's agent state: %w", err)
		}
	}
	return nil
}

// switchTerminalAgentSessionID is the SessionStart's id move; a seam for tests.
var switchTerminalAgentSessionID = (*db.DB).SwitchTerminalAgentSessionID

// sessionStartPlan is the id write a Codex SessionStart makes on its row
// (spec 2026-10-12-codex-workbench-agent §5).
type sessionStartPlan string

const (
	// sessionStartSet stores the first id over the row's NULL one
	// (SetTerminalAgentSessionID) and marks the run.
	sessionStartSet sessionStartPlan = "set"
	// sessionStartMark marks a new run of the stored id.
	sessionStartMark sessionStartPlan = "mark"
	// sessionStartMove moves the row to another id (/clear, a fork, a
	// resume onto another session); a resume also marks the run.
	sessionStartMove sessionStartPlan = "move"
	// sessionStartNone writes no id and no mark.
	sessionStartNone sessionStartPlan = "none"
)

// startSource is ev's source as the Codex mapping reads it: an
// unknown or missing source is a startup.
func startSource(ev hookEvent) string {
	if sessionSwitchSources[ev.Source] || newRunSources[ev.Source] {
		return ev.Source
	}
	return "startup"
}

// planCodexSessionStart decides a Codex SessionStart's write on a row
// storing stored. A row with no id yet takes the payload's on any source.
// The stored id on a new run (startup, resume) is marked; a compaction keeps
// the same id and the live turn's state (capture note, answer 3). Another
// id moves the row on a switch source and is a stale or foreign start on a
// startup, unless it is routeThread: under codex-run the screen's own thread
// as its relay registered it (spec 2026-12-21 P32), so /new's startup moves
// the row while a nested `codex exec`'s, another id, does not. "" is no
// thread known. A missing id, or one not in kind's format, writes nothing.
func planCodexSessionStart(kind string, stored sql.NullString, ev hookEvent, routeThread string) sessionStartPlan {
	source := startSource(ev)
	switch {
	case !harness.ValidSessionID(harness.ID(kind), ev.SessionID):
		return sessionStartNone
	case !stored.Valid:
		return sessionStartSet
	case stored.String == ev.SessionID && newRunSources[source]:
		return sessionStartMark
	case stored.String != ev.SessionID && sessionSwitchSources[source]:
		return sessionStartMove
	case stored.String != ev.SessionID && source == "startup" && routeThread == ev.SessionID:
		return sessionStartMove // the screen's /new
	}
	return sessionStartNone
}

// recordCodexSessionStart is the Codex SessionStart's write on row (spec
// §5), read from stdin; database is open. nil when there is nothing to
// record: no input, a missing or non-UUID session id, a stale start (one
// stderr line names a start dropped for another stored id). Never
// panics: the brief is printed after it whatever it returns.
func recordCodexSessionStart(h harness.Harness, stdin io.Reader, stderr io.Writer, database *db.DB, row db.TerminalSession) (start sessionStart, err error) {
	defer func() {
		if r := recover(); r != nil {
			start, err = sessionStart{}, fmt.Errorf("panic: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), sessionStartInputWait)
	ev, err := readHookEvent(ctx, stdin, hookStdinLimit, h)
	cancel()
	if errors.Is(err, io.EOF) {
		return sessionStart{}, nil // a manual run with stdin closed
	}
	if err != nil {
		return sessionStart{}, fmt.Errorf("reading the hook input: %w", err)
	}
	start.ev = ev
	thread := startRouteThread(stderr, row, ev, os.Getenv)
	if planCodexSessionStart(row.Kind, row.AgentSessionID, ev, thread) == sessionStartNone {
		noteForeignCodexSession(stderr, row, ev.SessionID, "SessionStart ("+startSource(ev)+")")
	}
	err = applyLaunchSessionStart(database, row, ev, thread, hookNow())
	own, ownErr := rowOnConversation(database, row.ID, ev.SessionID)
	start.own = own
	return start, errors.Join(err, ownErr)
}

// startRouteThread is the thread codex-run's relay registered for this run,
// asked only where it decides the plan: under codex-run, on a startup of an
// id the row does not store. The relay registers the new thread as it hands
// the screen the reply, so the hook may come first: it waits for its own id
// within registerRouteWait and takes no other (a nested run's, P32). "" when
// not asked, and when the host does not answer (one stderr line with a code
// alone) or is too old to tell: the start is then planned as without
// codex-run.
func startRouteThread(stderr io.Writer, row db.TerminalSession, ev hookEvent, getenv func(string) string) string {
	if startSource(ev) != "startup" {
		return ""
	}
	return askRouteThread(stderr, "workbench brief", row, ev.SessionID, registerRouteWait, getenv)
}

// underScreenRelay: this hook runs under a harness's screen relay.
func underScreenRelay(getenv func(string) string) bool {
	return slices.ContainsFunc(harness.With[harness.ScreenRelay](), func(h harness.Harness) bool {
		r, _ := harness.As[harness.ScreenRelay](h)
		return r.ScreenRelay().Active(getenv)
	})
}

// askRouteThread asks the run's session host for the relay's thread
// when sessionID could be it: under codex-run (its socket, the run token and
// the host socket in the environment), a valid id that row does not store
// while it stores one, waiting up to wait for it. The row is compared
// first, so a hook of the row's own session never dials. "" when not asked
// or the host does not tell (one stderr line prefixed with what, with a code
// alone; none for a host from before the relay). A panic costs the line, not the hook.
func askRouteThread(stderr io.Writer, what string, row db.TerminalSession, sessionID string,
	wait time.Duration, getenv func(string) string) (thread string) {
	defer func() {
		if recover() != nil {
			thread = ""
			fmt.Fprintf(stderr, "watchtower: %s: route thread not read: internal_error\n", what)
		}
	}()
	if !harness.ValidSessionID(harness.ID(row.Kind), sessionID) || !row.AgentSessionID.Valid || row.AgentSessionID.String == sessionID {
		return ""
	}
	token, host := getenv(sessionhost.RunTokenEnv), getenv(sessionhost.RunHostSocketEnv)
	if !underScreenRelay(getenv) || token == "" || host == "" {
		return ""
	}
	got, err := sessionstart.Dialer(dialSessionHost).RouteThread(context.Background(), token, sessionID, host, wait)
	if errors.Is(err, sessionhost.ErrFeatureMissing) {
		return "" // a host from before the relay: the hook as it always was
	}
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: %s: route thread not read: %s\n", what, routeFailureCode(err))
		return ""
	}
	return got
}

// applyLaunchSessionStart makes planCodexSessionStart's writes on row: the id
// first, so the mark's and the path's guards see the final id, then the
// run's mark (a codex row has its state hooks by construction, spec §6.3),
// then the absolute transcript path every accepted start stores, then the
// watch issue's clear. The id, the mark and the path are one transaction
// (#3436): a failure part-way leaves the row on its old id, so the next
// SessionStart or route-thread prompt finds the id still to move and makes
// the whole start again; a row on the new id without its path could not be
// told apart from one that moved, and nothing would repair it. The clear
// comes after the commit on its own: it is idempotent and every later hook
// repeats it. A start with nothing to write, foreign or the current
// session's unchanged compaction, does not wait for the write lock (the
// clear reads first and writes only a set issue).
// The mark is stamped at.
func applyLaunchSessionStart(database *db.DB, row db.TerminalSession, ev hookEvent, routeThread string, at time.Time) error {
	plan := planCodexSessionStart(row.Kind, row.AgentSessionID, ev, routeThread)
	path := codexPathToStore(row, ev, plan)
	current := row.AgentSessionID.Valid && row.AgentSessionID.String == ev.SessionID
	if plan == sessionStartNone && path == "" && !current {
		return nil
	}
	if err := database.SetBusyTimeout(sessionRecordBusyTimeout); err != nil {
		return err
	}
	// The current session with nothing to store (an unchanged compaction)
	// takes no write lock: only the clear below.
	if plan != sessionStartNone || path != "" {
		if moved, err := writeLaunchSessionStart(database, row, ev, plan, path, at); err != nil || !moved {
			return err
		}
	}
	// A SessionStart is a hook event too, a compaction of the current
	// session with nothing else to store included: the session host's watch
	// re-arms on the (maybe new) path (spec 2026-11-05 §3.5).
	if _, err := database.ClearAgentWatchIssue(row.ID); err != nil {
		return fmt.Errorf("clearing the watch issue: %w", err)
	}
	return nil
}

// writeLaunchSessionStart is applyLaunchSessionStart's one transaction: the
// id, the run's mark, the path and, for an agent that takes its brief from its
// hook, the brief a conversation begun here is owed. moved is false when the id write lost a
// race, and nothing was written then.
func writeLaunchSessionStart(database *db.DB, row db.TerminalSession, ev hookEvent, plan sessionStartPlan, path string, at time.Time) (moved bool, err error) {
	cwd := hookCwd("SessionStart", "", ev.Cwd) // read before the write lock is taken
	owedBy := owedBriefRun(row.Kind, ev)
	err = database.WithAgentStartTx(func(w db.AgentStartTx) error {
		ok, err := writeCodexSessionID(w, row, ev, plan)
		if err != nil || !ok {
			return err
		}
		moved = true
		wb := row.WorkbenchID.Int64
		if codexStartMarksRun(plan, ev) {
			if _, err := w.MarkTerminalAgentRun(row.ID, wb, ev.SessionID, at, cwd); err != nil {
				return fmt.Errorf("marking the new run: %w", err)
			}
		}
		if path != "" {
			if _, err := w.SetTerminalTranscriptPath(row.ID, wb, ev.SessionID, path); err != nil {
				return fmt.Errorf("storing the transcript path: %w", err)
			}
		}
		if owedBy != "" {
			return w.OweRunBrief(row.ID, wb, ev.SessionID, owedBy)
		}
		return nil
	})
	return moved && err == nil, err
}

// writeCodexSessionID is the plan's id write: a NULL id takes the payload's
// (with its transcript path) through SetTerminalAgentSessionID, which never
// changes an id once set, so not one the app gave at launch; a move goes
// through the switch write. ok is false when a set lost a race (another
// start stored an id first): nothing more is written then.
func writeCodexSessionID(database db.AgentStartTx, row db.TerminalSession, ev hookEvent, plan sessionStartPlan) (ok bool, err error) {
	switch plan {
	case sessionStartSet:
		return database.SetTerminalAgentSessionID(row.ID, row.WorkbenchID.Int64, ev.SessionID,
			absTranscriptPath(ev.TranscriptPath))
	case sessionStartMove:
		_, err := database.SwitchTerminalAgentSessionID(row.ID, row.WorkbenchID.Int64, ev.SessionID)
		return err == nil, err
	case sessionStartMark, sessionStartNone:
	}
	return true, nil
}

// codexStartMarksRun: the start begins a new run of the row — its first id,
// the stored id's startup or resume, or a resume onto another session.
func codexStartMarksRun(plan sessionStartPlan, ev hookEvent) bool {
	switch plan {
	case sessionStartSet, sessionStartMark:
		return true
	case sessionStartMove:
		return newRunSources[startSource(ev)]
	case sessionStartNone:
	}
	return false
}

// codexPathToStore is the transcript path the start stores after its id
// write, "" for none: a relative or missing path, a set (it stores the path
// with the id), a start of another session, or a path already stored.
func codexPathToStore(row db.TerminalSession, ev hookEvent, plan sessionStartPlan) string {
	path := absTranscriptPath(ev.TranscriptPath)
	switch {
	case path == "" || plan == sessionStartSet:
		return ""
	case plan == sessionStartMove:
		return path // the move cleared the old session's path
	case row.AgentSessionID.String == ev.SessionID && row.TranscriptPath.String != path:
		return path
	}
	return ""
}

// absTranscriptPath is a hook's transcript path when it is absolute, "" for
// a relative or missing one (never stored: the readers open it as is).
func absTranscriptPath(p string) string {
	if !filepath.IsAbs(p) {
		return ""
	}
	return p
}
