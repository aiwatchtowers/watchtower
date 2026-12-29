// Package agentbus holds the agent bus's rules between the sessions of one
// workbench (spec 2026-12-13-agent-bus-design). wake.go is the wake rule: a
// queued message to a stopped session resumes it when Wakeable says so,
// within limits, and every wake is a session_wakes row.
package agentbus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
)

// Wake limits (spec §4.4): every session_wakes row in the window counts,
// whatever its state, so a broken receiver is not retried endlessly.
const (
	WakesPerReceiverPerHour = 3
	WakesPerWorkbenchPerDay = 30
	// WakeCooldown is how long a receiver is not woken after a failed wake.
	WakeCooldown = time.Hour
)

// session_wakes states.
const (
	WakeWaking  = "waking"
	WakeResumed = "resumed"
	WakeFailed  = "failed"
)

// ReasonUnknownAfterRestart is a waking row's reason when the daemon found
// it at start with no live run.
const ReasonUnknownAfterRestart = "unknown_after_restart"

// ReasonStaleOpenWake is a waking row's reason when a later wake found it
// still open (its settle was never written): it is settled, not relaunched.
const ReasonStaleOpenWake = "stale_open_wake"

// ReasonNotStarted is Wakeable's reason for a session that never had a
// run its hooks reported: its own first launch brings it up. A Claude row
// stores its conversation id before that launch (the table's CHECK), so
// "ran" is read from what only a run leaves (db.TerminalRanSQL): the run's mark
// (agent_turns' since, written by MarkTerminalAgentRun at every
// SessionStart in a folder with the state hooks) or a transcript path
// (Codex's SessionStart; Claude's never writes one).
//
// The mark's writers: MarkTerminalAgentRun sets it; RecordTerminalAgentTurn,
// SetTerminalAgentState (approval_turn) and SwitchTerminalAgentSessionID (the
// same process moved to another conversation: /clear, compact, a fork)
// keep it; ClearTerminalAgentState (a run without the hooks),
// SetTerminalAgentSessionID (a codex row's first id) and the Desktop's
// Start fresh (TerminalSessionQueries.conversationResetColumns: a
// conversation no run has opened yet) clear it; Start fresh's undo
// (restoreConversation) puts the replaced mark back. A failed launch
// (SetTerminalSessionLaunchError) never touches it: a launch that never ran
// is no run, and a launch error after a real run keeps that run. No hook
// races the launch error over it: the error is written before the child
// starts, and the next launch's SessionStart replaces the whole value. A
// wake's failed launch (SetSessionLaunchError) also keeps finished_at, so a
// finished sub-session stays one the parent alone wakes.
//
// A state, a failure or a finish alone is not a run: a run without the
// hooks is never fed a line (sessionline), so waking it would be wasted.
const ReasonNotStarted = "not_started"

// stampLayout is the session_wakes timestamps' format (the column default's).
const stampLayout = "2006-01-02T15:04:05Z"

func stamp(t time.Time) string { return t.UTC().Format(stampLayout) }

// WakeDecision is Wakeable's answer. OK: wake it (Workbench is the
// receiver's workbench as read). FolderGone: never wakeable, the message
// fails at once (Path is the missing folder). Else Reason says, in a few
// words, why the message waits for the next run.
type WakeDecision struct {
	OK         bool
	Reason     string
	FolderGone bool
	Path       string
	Workbench  int64
}

func wait(reason string) WakeDecision { return WakeDecision{Reason: reason} }

// HeldByConsent is dec under the owner's Background AI consent (BGAI-01):
// while background AI is paused, a wake the rule allows waits instead, with
// the pause as its reason. list_sessions' wakeable, send_to_session's answer
// and the deliverer all apply it to Wakeable's answer, so they agree.
func HeldByConsent(dec WakeDecision, consent aiconsent.State) WakeDecision {
	if !dec.OK || consent.Allowed() {
		return dec
	}
	held := wait(aiconsent.ErrPaused.Error())
	held.Workbench = dec.Workbench
	return held
}

// receiverRow is what Wakeable reads of the receiving session.
type receiverRow struct {
	workbench, parent, target sql.NullInt64
	kind                      string
	agentCwd, folder          string
	ran, finished             bool
}

// Wakeable says whether a queued message from sender to the stopped session
// receiver may resume it now (spec §4.4): the workbench's switch is on; the
// receiver is a Claude session (see notWakeableKind); its folder is on
// disk (agent_cwd and the launch folder, else FolderGone); a finished one
// only for its parent; not being deleted; no other session of its chain of
// Watchman's restarts runs or is starting (replacedRule);
// its target not closed; fewer live sessions under its armed Watchman target
// than parallel_sessions; within the limits and the cooldown after a failed
// wake; it has run before (ReasonNotStarted). live is the sessions with a run.
func Wakeable(ctx context.Context, q db.Querier, receiver, sender int64, live map[int64]bool, now time.Time) (WakeDecision, error) {
	r, ok, err := loadReceiver(ctx, q, receiver)
	if err != nil {
		return WakeDecision{}, err
	}
	if !ok {
		return wait("it is gone or being deleted"), nil
	}
	if gone := missingFolder(r); gone != "" {
		return WakeDecision{FolderGone: true, Path: gone, Reason: "its folder is gone (" + gone + ")"}, nil
	}
	if !r.workbench.Valid {
		return wait("it belongs to no workbench"), nil
	}
	on, err := WakesOn(ctx, q, r.workbench.Int64)
	if err != nil {
		return WakeDecision{}, err
	}
	if !on {
		return wait("agent wakes are off for this workbench"), nil
	}
	if !sessionagent.CapsOf(r.kind).Wake {
		return wait(notWakeableKind(r.kind)), nil
	}
	if !r.ran {
		// No run ever reported (a new session whose first launch, Finish,
		// has not happened yet, or a run without the state hooks): resuming
		// it would launch it without its brief and race that launch, or
		// start a run no line is ever submitted to, so the message waits.
		return wait(ReasonNotStarted), nil
	}
	if r.finished && (!r.parent.Valid || r.parent.Int64 != sender) {
		return wait("it finished; only its parent may wake it"), nil
	}
	if d, err := replacedRule(ctx, q, receiver, live, now); err != nil || !d.OK {
		return d, err
	}
	if d, err := targetRule(ctx, q, r, receiver, live); err != nil || !d.OK {
		return d, err
	}
	d, err := limits(ctx, q, receiver, r.workbench.Int64, now)
	d.Workbench = r.workbench.Int64
	return d, err
}

// notWakeableKind is the reason a session of kind is not woken (v1 wakes
// only Claude). A Codex run fires its SessionStart hook lazily, with its
// first prompt, so a resumed Codex run that no one types into never
// reports a state, and the deliverer's line gate (sessionline) never opens
// for the message the wake was for: the message waits for the run its
// owner opens. A kind this version does not know is never launched.
func notWakeableKind(kind string) string {
	return "a " + kind + " session is not woken by a message"
}

func loadReceiver(ctx context.Context, q db.Querier, id int64) (receiverRow, bool, error) {
	var r receiverRow
	var finished sql.NullString
	// A row being deleted (#1716) reads as gone: it is never woken.
	err := q.QueryRowContext(ctx, `SELECT project_id, parent_session_id, target_id, kind,
			COALESCE(agent_cwd, ''), COALESCE(folder_path, ''), `+db.TerminalRanSQL+`, finished_at
		FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, id).Scan(&r.workbench, &r.parent, &r.target, &r.kind,
		&r.agentCwd, &r.folder, &r.ran, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("reading session %d: %w", id, err)
	}
	r.finished = finished.Valid && finished.String != ""
	return r, true, nil
}

// missingFolder is the first of the receiver's working directory and its
// launch folder (where a resume runs: its worktree, else its bench folder)
// that is not on disk; "" when both are (or are not recorded).
func missingFolder(r receiverRow) string {
	for _, p := range []string{r.agentCwd, r.folder} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
	}
	return ""
}

// replacedRule: a session waits while another one of its chain of Watchman's
// restarts runs, finished or not, before it or after it, or while a replacement
// of it or of another one is being started: they work one worktree. Handed over
// or not, armed or not.
func replacedRule(ctx context.Context, q db.Querier, receiver int64, live map[int64]bool, now time.Time) (WakeDecision, error) {
	ids, err := db.WatchmanReplacementsIn(ctx, q, receiver)
	if err != nil {
		return WakeDecision{}, err
	}
	for _, id := range ids {
		if live[id] {
			return wait("session #" + strconv.FormatInt(id, 10) + " replaced it and runs"), nil
		}
	}
	replaced, starting, err := db.WatchmanChainStartingIn(ctx, q, receiver, 0, now)
	if err != nil {
		return WakeDecision{}, err
	}
	if starting {
		if replaced == receiver {
			return wait("its replacement is starting"), nil
		}
		return wait("another session of its chain of restarts is starting"), nil
	}
	if ids, err = db.WatchmanRestartChainIn(ctx, q, receiver); err != nil {
		return WakeDecision{}, err
	}
	for _, id := range ids {
		if live[id] {
			return wait("session #" + strconv.FormatInt(id, 10) + " of the same chain of restarts runs"), nil
		}
	}
	return WakeDecision{OK: true}, nil
}

// targetRule: the receiver's target is not closed, and when it sits under
// an armed Watchman target fewer than parallel_sessions other sessions of that
// subtree run: a resumed session takes a place as a started one does
// (db.WatchmanStartRoom). Finished sessions that run count too. A sub-session
// takes no place, so it is not counted and is woken at the limit as well.
func targetRule(ctx context.Context, q db.Querier, r receiverRow, receiver int64, live map[int64]bool) (WakeDecision, error) {
	if !r.target.Valid {
		return WakeDecision{OK: true}, nil
	}
	var status string
	err := q.QueryRowContext(ctx, `SELECT status FROM targets WHERE id = ?`, r.target.Int64).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return WakeDecision{}, fmt.Errorf("reading target %d: %w", r.target.Int64, err)
	}
	if status == "done" || status == "dismissed" {
		return wait("its target is " + status), nil
	}
	root, err := db.WatchmanArmedAncestorIn(ctx, q, r.target.Int64)
	if err != nil || root == 0 {
		return WakeDecision{OK: err == nil}, err
	}
	if r.parent.Valid {
		return WakeDecision{OK: true}, nil
	}
	ids, limit, err := db.WatchmanGoalSessionsIn(ctx, q, root)
	if err != nil {
		return WakeDecision{}, err
	}
	n := 0
	for _, id := range ids {
		if id != receiver && live[id] {
			n++
		}
	}
	if n >= limit {
		noun := " sessions"
		if n == 1 {
			noun = " session"
		}
		return wait("its Watchman target already runs " + strconv.Itoa(n) + noun), nil
	}
	return WakeDecision{OK: true}, nil
}

// limits: the cooldown after a failed wake, then 3 per receiver per hour
// and 30 per workbench per day, counting every wake row.
func limits(ctx context.Context, q db.Querier, receiver, wb int64, now time.Time) (WakeDecision, error) {
	var failed, perReceiver, perBench int
	err := q.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM session_wakes WHERE session_id = ?1 AND state = 'failed'
				AND COALESCE(finished_at, created_at) > ?3),
			(SELECT COUNT(*) FROM session_wakes WHERE session_id = ?1 AND created_at > ?3),
			(SELECT COUNT(*) FROM session_wakes WHERE workbench_id = ?2 AND created_at > ?4)`,
		receiver, wb, stamp(now.Add(-time.Hour)), stamp(now.Add(-24*time.Hour))).Scan(&failed, &perReceiver, &perBench)
	if err != nil {
		return WakeDecision{}, fmt.Errorf("counting the wakes of session %d: %w", receiver, err)
	}
	switch {
	case failed > 0:
		return wait("a wake of it failed less than an hour ago"), nil
	case perReceiver >= WakesPerReceiverPerHour:
		return wait("it was woken " + strconv.Itoa(WakesPerReceiverPerHour) + " times in the last hour"), nil
	case perBench >= WakesPerWorkbenchPerDay:
		return wait("this workbench used its " + strconv.Itoa(WakesPerWorkbenchPerDay) + " wakes of the day"), nil
	}
	return WakeDecision{OK: true}, nil
}

// OpenWake records a wake of sessionID as waking and returns its id with
// opened true. A session has at most one open wake (the partial unique
// index): when one is open already, nothing is inserted and its id comes
// back with opened false — the caller settles it, never launches on it.
// cause is the queued session_messages row the wake is for (the one whose
// Wakeable check admitted it); 0 records no cause.
func OpenWake(ctx context.Context, d *db.DB, sessionID, workbenchID, cause int64, now time.Time) (id int64, opened bool, err error) {
	res, err := d.ExecContext(ctx, `INSERT OR IGNORE INTO session_wakes (session_id, workbench_id, state, created_at, cause_message_id)
		VALUES (?, ?, 'waking', ?, NULLIF(?, 0))`, sessionID, workbenchID, stamp(now), cause)
	if err != nil {
		return 0, false, fmt.Errorf("opening a wake of session %d: %w", sessionID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("opening a wake of session %d: %w", sessionID, err)
	}
	if err := d.QueryRowContext(ctx, `SELECT id FROM session_wakes WHERE session_id = ? AND state = 'waking'`,
		sessionID).Scan(&id); err != nil {
		return 0, false, fmt.Errorf("reading the open wake of session %d: %w", sessionID, err)
	}
	return id, n == 1, nil
}

// FinishWake settles open wake id as state (resumed or failed) with reason;
// a wake already settled (by ResolveOrphanWakes) is left as it is.
func FinishWake(ctx context.Context, d *db.DB, id int64, state, reason string, now time.Time) error {
	if state != WakeResumed && state != WakeFailed {
		return fmt.Errorf("finishing wake %d: unknown state %q", id, state)
	}
	if _, err := d.ExecContext(ctx, `UPDATE session_wakes SET state = ?, reason = NULLIF(?, ''), finished_at = ?
		WHERE id = ? AND state = 'waking'`, state, reason, stamp(now), id); err != nil {
		return fmt.Errorf("finishing wake %d: %w", id, err)
	}
	return nil
}

// DropWake removes open wake id: the wake lost its row to another launch
// (the session runs, the wake did not bring it up), so it is no wake — no
// limit counts it and no woke line names it. A wake already settled is
// left as it is.
func DropWake(ctx context.Context, d *db.DB, id int64) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM session_wakes WHERE id = ? AND state = 'waking'`, id); err != nil {
		return fmt.Errorf("dropping wake %d: %w", id, err)
	}
	return nil
}

// ResolveOrphanWakes settles every wake an earlier daemon left waking: one
// whose session has a run now resumed, any other failed
// unknown_after_restart.
func ResolveOrphanWakes(ctx context.Context, d *db.DB, live map[int64]bool, now time.Time) error {
	rows, err := d.QueryContext(ctx, `SELECT id, session_id FROM session_wakes WHERE state = 'waking'`)
	if err != nil {
		return fmt.Errorf("reading open wakes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type open struct{ id, session int64 }
	var all []open
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.id, &o.session); err != nil {
			return fmt.Errorf("reading open wakes: %w", err)
		}
		all = append(all, o)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading open wakes: %w", err)
	}
	// The rows are read: close them before the writes on a single-writer pool.
	_ = rows.Close()
	var errs []error
	for _, o := range all {
		state, reason := WakeFailed, ReasonUnknownAfterRestart
		if live[o.session] {
			state, reason = WakeResumed, ""
		}
		errs = append(errs, FinishWake(ctx, d, o.id, state, reason, now))
	}
	return errors.Join(errs...)
}

// SetWakes turns workbench workbenchID's agent wakes on or off (last write
// wins; the deliverer reads it per decision).
func SetWakes(ctx context.Context, d *db.DB, workbenchID int64, on bool, now time.Time) error {
	v := "off"
	if on {
		v = "on"
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO workbench_bus_settings (workbench_id, agent_wakes, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(workbench_id) DO UPDATE SET agent_wakes = excluded.agent_wakes, updated_at = excluded.updated_at`,
		workbenchID, v, stamp(now)); err != nil {
		return fmt.Errorf("setting the agent wakes of workbench %d: %w", workbenchID, err)
	}
	return nil
}

// WakesOn says whether workbench workbenchID's agent wakes are on (no row:
// on).
func WakesOn(ctx context.Context, q db.Querier, workbenchID int64) (bool, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT agent_wakes FROM workbench_bus_settings WHERE workbench_id = ?`,
		workbenchID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the agent wakes of workbench %d: %w", workbenchID, err)
	}
	return v == "on", nil
}

// WokeAt is when session sessionID was last woken for message messageID,
// queued at queuedAt, into the run that started at runStarted: the latest
// resumed wake finished at or after the run's start (second precision, the
// columns') whose cause is that message. A wake row with no cause (one
// written before causes were stored) matches by time instead: opened at or
// after queuedAt. ok is false when no wake brought that run up for that
// message, so of several rows one wake answered only its cause carries the
// woke line.
func WokeAt(ctx context.Context, q db.Querier, sessionID, messageID int64, queuedAt, runStarted time.Time) (at time.Time, ok bool, err error) {
	var s string
	err = q.QueryRowContext(ctx, `SELECT created_at FROM session_wakes
		WHERE session_id = ? AND state = 'resumed' AND finished_at >= ?
			AND (cause_message_id = ? OR (cause_message_id IS NULL AND created_at >= ?))
		ORDER BY id DESC LIMIT 1`, sessionID, stamp(runStarted.Truncate(time.Second)), messageID, stamp(queuedAt)).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("reading the wakes of session %d: %w", sessionID, err)
	}
	at, err = time.Parse(stampLayout, s)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("reading the wakes of session %d: %w", sessionID, err)
	}
	return at, true, nil
}

// WakeListWindow is how far back ListWakes reads (spec §4.5: the last 7
// days of wakes).
const WakeListWindow = 7 * 24 * time.Hour

// WakeEntry is one wake as ListWakes reads it: its outcome (State, Reason,
// FinishedAt; a waking row has none yet) and its cause, the queued row it
// was opened for (nil when none was recorded or that row is gone).
type WakeEntry struct {
	ID           int64
	SessionID    int64
	SessionTitle string
	State        string
	Reason       string
	At           string
	FinishedAt   string
	Cause        *WakeCause
}

// WakeCause is the row a wake was opened for: the message, finish line or
// start failure whose Wakeable check admitted the wake
// (session_wakes.cause_message_id), whatever became of that row since.
// FromSessionID is 0 when the sender row was deleted.
type WakeCause struct {
	MessageID     int64
	FromSessionID int64
	Kind          string
}

// ListWakes is workbench workbenchID's wakes opened in the WakeListWindow
// before now, newest first, each with its cause. A session being deleted
// has left every list (PROJ-17), its wakes with it.
func ListWakes(ctx context.Context, q db.Querier, workbenchID int64, now time.Time) ([]WakeEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT w.id, w.session_id, COALESCE(s.title, ''), w.state,
			COALESCE(w.reason, ''), w.created_at, COALESCE(w.finished_at, ''),
			m.id, COALESCE(m.from_session_id, 0), COALESCE(m.kind, '')
		FROM session_wakes w
		JOIN terminal_sessions s ON s.id = w.session_id AND s.`+db.NotDeletingSQL+`
		LEFT JOIN session_messages m ON m.id = w.cause_message_id
		WHERE w.workbench_id = ? AND w.created_at > ?
		ORDER BY w.id DESC`, workbenchID, stamp(now.Add(-WakeListWindow)))
	if err != nil {
		return nil, fmt.Errorf("listing the wakes of workbench %d: %w", workbenchID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []WakeEntry
	for rows.Next() {
		var e WakeEntry
		var msg sql.NullInt64
		var from int64
		var kind string
		if err := rows.Scan(&e.ID, &e.SessionID, &e.SessionTitle, &e.State, &e.Reason, &e.At, &e.FinishedAt,
			&msg, &from, &kind); err != nil {
			return nil, fmt.Errorf("reading a wake: %w", err)
		}
		if msg.Valid {
			e.Cause = &WakeCause{MessageID: msg.Int64, FromSessionID: from, Kind: kind}
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the wakes of workbench %d: %w", workbenchID, err)
	}
	return out, nil
}
