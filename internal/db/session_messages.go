package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// SessionMessage is a session_messages row (00209): a message between two
// live sessions of one workbench, delivered by the daemon at most once.
type SessionMessage struct {
	ID, WorkbenchID int64
	FromSessionID   sql.NullInt64 // NULL once the sender's row is gone
	ToSessionID     sql.NullInt64 // NULL once the receiver's row is gone
	Kind            string        // message | finished | failure
	Text            string
	CreatedAt       string
	State           string // queued | delivering | delivered | failed
	Reason          string
	// HoldReason is why a queued row is held now (00282): agent_busy,
	// needs_approval, prompt_has_text, …; '' = nothing holds it. The
	// deliverer is its only writer.
	HoldReason  string
	DeliveredAt sql.NullString
	// PromptClearedAt is, on a typed_not_submitted row, when the text left
	// the receiver's prompt; NULL while it may still sit there.
	PromptClearedAt sql.NullString
	// Notice marks the deliverer's notice to a sender (00236): it never
	// wakes a session.
	Notice bool
	// GoalTargetID ties a row a Watchman goal chat queued to its goal
	// (00234): the deliverer types it only while the receiver is still the
	// goal's (SessionInGoalScope); NULL for every other sender.
	GoalTargetID sql.NullInt64
	// GoalArmed: the goal's scope is its handed-over sessions
	// (watchman_agent_line), not its whole session tree.
	GoalArmed bool
	// AboutFrom marks a notice whose text is about its From session (a
	// parent's notice about its child) and sends the reader to look it up:
	// it is dropped once that row is gone. Not stored.
	AboutFrom bool
}

// ErrSessionMessageNotPending is a settle or requeue of a message that is
// not in the state the move starts from (another tick settled it, or the
// row is gone).
var ErrSessionMessageNotPending = errors.New("session message is not pending")

// The states a message settles in, and the reason of a delivery that
// waits in the receiver's prompt.
const (
	SessionMessageDelivered = "delivered"
	SessionMessageFailed    = "failed"
	// SessionMessageTypedNotSubmitted: the text was typed into the
	// receiver's prompt and not submitted when the row settled. The session
	// host may still press a Return it holds; prompt_cleared_at then says
	// that the text left the prompt.
	SessionMessageTypedNotSubmitted = "typed_not_submitted"
)

const sessionMessageCols = `id, workbench_id, from_session_id, to_session_id, kind, text, created_at, state, reason,
	delivered_at, prompt_cleared_at, notice, goal_target_id, goal_armed, hold_reason`

// InsertSessionMessage queues m (its State, Reason and stamps are ignored;
// an empty CreatedAt takes the default) and returns its id.
func (db *DB) InsertSessionMessage(ctx context.Context, m SessionMessage) (int64, error) {
	return insertSessionMessage(ctx, db, m)
}

// InsertSessionMessageTx is InsertSessionMessage in the caller's transaction:
// the row is there when what it follows from is, and only then.
func InsertSessionMessageTx(ctx context.Context, tx *sql.Tx, m SessionMessage) (int64, error) {
	return insertSessionMessage(ctx, tx, m)
}

// InsertSessionMessages queues all of ms, or none, in their order; first is
// the id of the first.
func (db *DB) InsertSessionMessages(ctx context.Context, ms ...SessionMessage) (first int64, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("queueing session messages: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for i, m := range ms {
		id, err := insertSessionMessage(ctx, tx, m)
		if err != nil {
			return 0, err
		}
		if i == 0 {
			first = id
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("queueing session messages: %w", err)
	}
	return first, nil
}

func insertSessionMessage(ctx context.Context, q Querier, m SessionMessage) (int64, error) {
	var createdAt any
	if m.CreatedAt != "" {
		createdAt = m.CreatedAt
	}
	res, err := q.ExecContext(ctx, `INSERT INTO session_messages (workbench_id, from_session_id, to_session_id, kind, text,
		created_at, notice, goal_target_id, goal_armed) VALUES (?, ?, ?, ?, ?, COALESCE(?, strftime('%Y-%m-%dT%H:%M:%SZ','now')), ?, ?, ?)`,
		m.WorkbenchID, m.FromSessionID, m.ToSessionID, m.Kind, m.Text, createdAt, m.Notice, m.GoalTargetID, m.GoalArmed)
	if err != nil {
		return 0, fmt.Errorf("queueing a session message: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("queueing a session message: %w", err)
	}
	return id, nil
}

// ErrSessionLeftGoal is ClaimSessionMessage finding a goal chat's row whose
// receiver is no longer that goal's (SessionInGoalScope). The row stays
// queued for the caller to fail.
var ErrSessionLeftGoal = errors.New("the session left this goal")

// ClaimSessionMessage moves message id from queued to delivering; true when
// this call took it (two ticks never both do). A goal chat's row
// (goal_target_id set) is claimed only while its receiver is still in the
// goal's scope, read in the same write transaction as the claim, so a
// take-back commits either before it (ErrSessionLeftGoal, nothing claimed)
// or after the claim.
func (db *DB) ClaimSessionMessage(ctx context.Context, id int64) (claimed bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("claiming session message %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	var goal, to sql.NullInt64
	var armed bool
	err = tx.QueryRowContext(ctx, `SELECT goal_target_id, goal_armed, to_session_id FROM session_messages
		WHERE id = ? AND state = 'queued'`, id).Scan(&goal, &armed, &to)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claiming session message %d: %w", id, err)
	}
	if goal.Valid {
		in, err := inGoalScopeTx(tx, goal.Int64, to.Int64, armed)
		if err != nil {
			return false, fmt.Errorf("claiming session message %d: %w", id, err)
		}
		if !in {
			return false, fmt.Errorf("session message %d: %w", id, ErrSessionLeftGoal)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_messages SET state = 'delivering' WHERE id = ?`, id); err != nil {
		return false, fmt.Errorf("claiming session message %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("claiming session message %d: %w", id, err)
	}
	return true, nil
}

// SettleSessionMessage ends message id as delivered (delivered_at = at) or
// failed, with reason, from queued (a held line that expired) or delivering.
// A row in neither state is ErrSessionMessageNotPending.
func (db *DB) SettleSessionMessage(ctx context.Context, id int64, state, reason string, at time.Time) error {
	if state != SessionMessageDelivered && state != SessionMessageFailed {
		return fmt.Errorf("settling session message %d: state %q is not delivered or failed", id, state)
	}
	var deliveredAt, failedAt any
	if state == SessionMessageFailed {
		failedAt = at.UTC().Format(time.RFC3339)
	} else {
		// Millisecond precision (agent_state_at's layout): a hook stamped in
		// the same second but before the paste is not after it.
		deliveredAt = at.UTC().Format(agentStateAtLayout)
	}
	res, err := db.ExecContext(ctx, `UPDATE session_messages SET state = ?, reason = ?, hold_reason = '', delivered_at = ?, failed_at = ?
		WHERE id = ? AND state IN ('queued','delivering')`, state, reason, deliveredAt, failedAt, id)
	return requireMessageMoved(res, err, id, "settling")
}

// failMessageSQL fails a row now, with the reason it binds.
const failMessageSQL = `state = 'failed', reason = ?, hold_reason = '', failed_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`

// FailQueuedSessionMessage fails message id with reason only while it is
// still queued (never a row another tick has claimed); a row in any other
// state is ErrSessionMessageNotPending.
func (db *DB) FailQueuedSessionMessage(ctx context.Context, id int64, reason string) error {
	res, err := db.ExecContext(ctx, `UPDATE session_messages SET `+failMessageSQL+` WHERE id = ? AND state = 'queued'`,
		reason, id)
	return requireMessageMoved(res, err, id, "failing")
}

// SessionMessageWaitingPrefix starts the reason of a queued message whose
// stopped receiver may not be woken (agent bus, spec 2026-12-13 §4.4): its
// sender was told once.
const SessionMessageWaitingPrefix = "waiting:"

// MarkSessionMessageWaiting stores on queued message id that its sender was
// told why it waits (SessionMessageWaitingPrefix + reason) and, when it
// changed the row and notice is set, queues notice (the sender's line) in
// the same transaction: the mark and the line land together or not at all,
// so a crash between them never leaves a row marked with no line sent. The
// update is guarded: only a queued row with no reason yet changes, so the
// line goes to the sender once, across ticks and daemon restarts. changed
// is false when the row was already marked, settled or gone.
func (db *DB) MarkSessionMessageWaiting(ctx context.Context, id int64, reason string, notice *SessionMessage) (changed bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE session_messages SET reason = ?
			WHERE id = ? AND state = 'queued' AND (reason IS NULL OR reason = '')`,
			SessionMessageWaitingPrefix+reason, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		changed = n == 1
		if changed && notice != nil {
			_, err = insertSessionMessage(ctx, tx, *notice)
		}
		return err
	})
	if err != nil {
		return false, fmt.Errorf("marking session message %d waiting: %w", id, err)
	}
	return changed, nil
}

// RequeueSessionMessage puts claimed message id back in the queue: the
// session host held it over hold, or nothing was sent (hold ""): nothing was
// pasted. A row not delivering is ErrSessionMessageNotPending.
func (db *DB) RequeueSessionMessage(ctx context.Context, id int64, hold string) error {
	res, err := db.ExecContext(ctx, `UPDATE session_messages SET state = 'queued', hold_reason = ?
		WHERE id = ? AND state = 'delivering'`, hold, id)
	return requireMessageMoved(res, err, id, "requeueing")
}

// SetSessionMessageHold stores why queued message id is held now ("" = nothing
// holds it). A row that is not queued any more is left alone: the update that
// moved it wrote its own.
func (db *DB) SetSessionMessageHold(ctx context.Context, id int64, hold string) error {
	if _, err := db.ExecContext(ctx, `UPDATE session_messages SET hold_reason = ?
		WHERE id = ? AND state = 'queued'`, hold, id); err != nil {
		return fmt.Errorf("storing the hold of session message %d: %w", id, err)
	}
	return nil
}

func requireMessageMoved(res sql.Result, err error, id int64, verb string) error {
	if err != nil {
		return fmt.Errorf("%s session message %d: %w", verb, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s session message %d: %w", verb, id, err)
	}
	if n == 0 {
		return fmt.Errorf("%s session message %d: %w", verb, id, ErrSessionMessageNotPending)
	}
	return nil
}

// QueuedSessionMessages is every queued message, oldest first; never nil.
func (db *DB) QueuedSessionMessages(ctx context.Context) ([]SessionMessage, error) {
	return db.sessionMessages(ctx, "queued session messages", `state = 'queued'`)
}

// UnclearedPromptMessages is every message typed into a prompt and not
// submitted whose text may still sit there (prompt_cleared_at NULL).
func (db *DB) UnclearedPromptMessages(ctx context.Context) ([]SessionMessage, error) {
	return db.sessionMessages(ctx, "messages waiting in a prompt",
		`state = 'delivered' AND reason = '`+SessionMessageTypedNotSubmitted+`' AND prompt_cleared_at IS NULL`)
}

func (db *DB) sessionMessages(ctx context.Context, what, where string) ([]SessionMessage, error) {
	return db.scanSessionMessages(ctx, "reading "+what,
		`SELECT `+sessionMessageCols+` FROM session_messages WHERE `+where+` ORDER BY id`)
}

// scanSessionMessages runs query (selecting or returning sessionMessageCols)
// and scans its rows, sorted by id; never nil. what names the failure.
func (db *DB) scanSessionMessages(ctx context.Context, what, query string, args ...any) ([]SessionMessage, error) {
	return scanSessionMessagesQ(ctx, db, what, query, args...)
}

func scanSessionMessagesQ(ctx context.Context, q Querier, what, query string, args ...any) ([]SessionMessage, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := []SessionMessage{}
	for rows.Next() {
		var m SessionMessage
		if err := rows.Scan(&m.ID, &m.WorkbenchID, &m.FromSessionID, &m.ToSessionID, &m.Kind, &m.Text, &m.CreatedAt,
			&m.State, &m.Reason, &m.DeliveredAt, &m.PromptClearedAt, &m.Notice, &m.GoalTargetID, &m.GoalArmed, &m.HoldReason); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	slices.SortFunc(out, func(a, b SessionMessage) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// FailInFlightSessionMessages fails, with reason, every message left
// delivering (a daemon start: whether its Deliver landed is unknown, so it
// is never retried) and returns them as they are now, oldest first; never
// nil. notice (may be nil, or answer nil) is the row to queue about each
// one, in the same transaction, so a crash never leaves a row failed with
// its notice unwritten or written twice (#3436).
func (db *DB) FailInFlightSessionMessages(ctx context.Context, reason string, notice func(SessionMessage) *SessionMessage) ([]SessionMessage, error) {
	var failed []SessionMessage
	err := db.WithTx(func(tx *sql.Tx) error {
		var err error
		failed, err = scanSessionMessagesQ(ctx, tx, "failing in-flight session messages",
			`UPDATE session_messages SET `+failMessageSQL+` WHERE state = 'delivering' RETURNING `+sessionMessageCols, reason)
		if err != nil || notice == nil {
			return err
		}
		for _, m := range failed {
			if err := insertNoticeTx(ctx, tx, notice(m)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the steps name the failure
	}
	return failed, nil
}

// FailSessionMessage fails claimed message id with reason and queues notice
// (nil: none) in the same transaction, so the notice is written exactly
// when the row fails here (#3436). A row no longer delivering is
// ErrSessionMessageNotPending, and nothing is queued.
func (db *DB) FailSessionMessage(ctx context.Context, id int64, reason string, notice *SessionMessage) error {
	return db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE session_messages SET `+failMessageSQL+`
			WHERE id = ? AND state = 'delivering'`, reason, id)
		if err := requireMessageMoved(res, err, id, "failing"); err != nil {
			return err
		}
		return insertNoticeTx(ctx, tx, notice)
	})
}

// insertNoticeTx queues notice n (nil: none) against the sessions as they
// are now: a session deleted while its line was out leaves the notice
// without that end, and a notice whose receiver is gone is dropped (nobody
// is left to tell), as is an AboutFrom notice whose From is gone (nothing
// left to look up); the row's failure is still written. A row in its
// delete's Undo window still exists, except as an AboutFrom notice's From:
// list_sessions hides it, so the notice would point at nothing.
func insertNoticeTx(ctx context.Context, tx *sql.Tx, n *SessionMessage) error {
	if n == nil {
		return nil
	}
	out := *n
	for _, end := range []*sql.NullInt64{&out.FromSessionID, &out.ToSessionID} {
		if !end.Valid {
			continue
		}
		q := `SELECT 1 FROM terminal_sessions WHERE id = ?`
		if out.AboutFrom && end == &out.FromSessionID {
			q = `SELECT 1 FROM terminal_sessions WHERE id = ? AND ` + NotDeletingSQL
		}
		var one int
		err := tx.QueryRowContext(ctx, q, end.Int64).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			*end = sql.NullInt64{}
			continue
		}
		if err != nil {
			return fmt.Errorf("queueing a notice: reading session %d: %w", end.Int64, err)
		}
	}
	if !out.ToSessionID.Valid || out.AboutFrom && !out.FromSessionID.Valid {
		return nil
	}
	_, err := insertSessionMessage(ctx, tx, out)
	return err
}

// ClearPromptFlag records that message id's text left the receiver's
// prompt at at; a row already cleared keeps its first time.
func (db *DB) ClearPromptFlag(ctx context.Context, id int64, at time.Time) error {
	if _, err := db.ExecContext(ctx, `UPDATE session_messages SET prompt_cleared_at = ?
		WHERE id = ? AND prompt_cleared_at IS NULL`, at.UTC().Format(time.RFC3339), id); err != nil {
		return fmt.Errorf("clearing the prompt flag of session message %d: %w", id, err)
	}
	return nil
}

// SessionInGoalScope reports whether session is still goal target's, as a
// goal chat's queued row needs it to be typed: handed to Watchman on the
// goal (armed: WatchmanGoalSessionsTx, watchman_agent_line's scope) or in
// the goal's session tree (InGoalSessionTreeTx, the session tools' scope).
// A deleted target or session is not.
func (db *DB) SessionInGoalScope(ctx context.Context, target, session int64, armed bool) (bool, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("checking session %d against goal %d: %w", session, target, err)
	}
	defer func() { _ = tx.Rollback() }()
	return inGoalScopeTx(tx, target, session, armed)
}

// inGoalScopeTx is SessionInGoalScope inside tx.
func inGoalScopeTx(tx *sql.Tx, target, session int64, armed bool) (bool, error) {
	if !armed {
		return InGoalSessionTreeTx(tx, target, session)
	}
	sessions, err := WatchmanGoalSessionsTx(tx, target)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(sessions, func(s WatchmanGoalSession) bool { return s.ID == session }), nil
}
