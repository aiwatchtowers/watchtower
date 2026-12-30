package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/text/cases"
)

// SessionDecision is one row of the session decisions journal (00219). The
// journal is append-only (SDEC-02): there is no update or delete here.
type SessionDecision struct {
	ID, WorkbenchID            int64
	SessionID, TargetID, AskID sql.NullInt64
	DecidedBy, Decision, Why   string
	IfWrong, OwnerQuote        string
	CreatedAt                  string
}

// SessionDecisionInsert is what record_decision writes. DecidedBy is derived
// by the caller from the session's own state, never from the agent's word
// (SDEC-01); the table's CHECK refuses anything but owner, watchman, agent.
type SessionDecisionInsert struct {
	WorkbenchID, SessionID   int64
	TargetID, AskID          sql.NullInt64
	DecidedBy, Decision, Why string
	IfWrong, OwnerQuote      string
}

// SessionDecisionCounts is a session's decisions by who decided them.
type SessionDecisionCounts struct{ Total, Owner, Watchman, Agent int }

const sessionDecisionColumns = `id, workbench_id, session_id, target_id, ask_id, decided_by, decision, why, if_wrong, owner_quote, created_at`

// InsertSessionDecision appends a decision. A retry of the same (session,
// decision) writes nothing and returns the existing row's id with
// duplicate == true. Autocommit: the insert and the read-back are separate
// statements, so no transaction is held across them.
func (db *DB) InsertSessionDecision(ctx context.Context, in SessionDecisionInsert) (id int64, duplicate bool, err error) {
	res, err := db.ExecContext(ctx, `INSERT INTO session_decisions
		(workbench_id, session_id, target_id, ask_id, decided_by, decision, why, if_wrong, owner_quote)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, decision) DO NOTHING`,
		in.WorkbenchID, in.SessionID, in.TargetID, in.AskID, in.DecidedBy, in.Decision, in.Why, in.IfWrong, in.OwnerQuote)
	if err != nil {
		return 0, false, fmt.Errorf("inserting session decision: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("inserting session decision: %w", err)
	}
	if n == 1 {
		id, err = res.LastInsertId()
		if err != nil {
			return 0, false, fmt.Errorf("inserting session decision: %w", err)
		}
		return id, false, nil
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM session_decisions WHERE session_id = ? AND decision = ?`,
		in.SessionID, in.Decision).Scan(&id); err != nil {
		return 0, false, fmt.Errorf("reading the existing session decision: %w", err)
	}
	return id, true, nil
}

// OwnerChatDecisionWhy is the `why` of every decision the owner stated in a
// Watchman chat; it marks those rows, which name no session. A session's row
// loses its session_id when the session is deleted, so the empty session
// alone does not tell the two apart.
const OwnerChatDecisionWhy = "Said in the Watchman chat"

// OwnerChatDecisionSQL picks the rows RecordOwnerChatDecision wrote.
const OwnerChatDecisionSQL = `(decided_by = 'owner' AND session_id IS NULL AND why = '` + OwnerChatDecisionWhy + `')`

// ErrOwnerDecisionTarget refuses a decision on a target that is not on the
// workbench (any more).
var ErrOwnerDecisionTarget = errors.New("the target was deleted or is on another workbench")

// RecordOwnerChatDecision appends a decision the owner stated in the Watchman
// chat of goalTargetID, with the owner's words. The same decision on the same
// goal, compared without case and with whitespace runs as one space, is not
// written again: the row's id comes back with created == false. The table's
// unique key does not cover a row without a session, so the read and the
// insert are one write transaction: of two calls at once the second reads the
// first one's row.
func (db *DB) RecordOwnerChatDecision(ctx context.Context, workbenchID, goalTargetID int64, decision, ownerQuote string) (id int64, created bool, err error) {
	fold := cases.Fold() // keeps state: one per call
	norm := func(s string) string { return fold.String(strings.Join(strings.Fields(s), " ")) }
	want := norm(decision)
	if want == "" {
		return 0, false, errors.New("recording the owner's decision: it is empty")
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		var there bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM targets WHERE id = ? AND project_id = ?)`,
			goalTargetID, workbenchID).Scan(&there); err != nil {
			return err
		}
		if !there {
			return ErrOwnerDecisionTarget
		}
		var err error
		if id, err = findOwnerChatDecision(ctx, tx, goalTargetID, want, norm); err != nil || id != 0 {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO session_decisions (workbench_id, target_id, decided_by, decision, why, owner_quote)
			VALUES (?, ?, 'owner', ?, ?, ?)`, workbenchID, goalTargetID, decision, OwnerChatDecisionWhy, ownerQuote)
		if err != nil {
			return err
		}
		created = true
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("recording the owner's decision: %w", err)
	}
	return id, created, nil
}

// findOwnerChatDecision is the oldest owner's chat decision on goal whose
// normalized text is want, 0 without one.
func findOwnerChatDecision(ctx context.Context, tx *sql.Tx, goal int64, want string, norm func(string) string) (int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, decision FROM session_decisions WHERE target_id = ? AND `+OwnerChatDecisionSQL+` ORDER BY id`, goal)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return 0, err
		}
		if norm(text) == want {
			return id, nil
		}
	}
	return 0, rows.Err()
}

// CountSessionDecisions counts a session's decisions by decided_by.
func (db *DB) CountSessionDecisions(ctx context.Context, sessionID int64) (SessionDecisionCounts, error) {
	var c SessionDecisionCounts
	err := db.QueryRowContext(ctx, `SELECT COUNT(*),
			COALESCE(SUM(decided_by = 'owner'), 0),
			COALESCE(SUM(decided_by = 'watchman'), 0),
			COALESCE(SUM(decided_by = 'agent'), 0)
		FROM session_decisions WHERE session_id = ?`, sessionID).Scan(&c.Total, &c.Owner, &c.Watchman, &c.Agent)
	if err != nil {
		return SessionDecisionCounts{}, fmt.Errorf("counting session decisions: %w", err)
	}
	return c, nil
}

// GetSessionDecision returns one decision, or (nil, nil) when there is none.
func (db *DB) GetSessionDecision(ctx context.Context, id int64) (*SessionDecision, error) {
	var d SessionDecision
	err := db.QueryRowContext(ctx, `SELECT `+sessionDecisionColumns+` FROM session_decisions WHERE id = ?`, id).
		Scan(&d.ID, &d.WorkbenchID, &d.SessionID, &d.TargetID, &d.AskID, &d.DecidedBy, &d.Decision, &d.Why, &d.IfWrong, &d.OwnerQuote, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading session decision %d: %w", id, err)
	}
	return &d, nil
}

// FindSessionDecision returns session sessionID's decision with exactly this
// text, or (nil, nil) when it has none — the row a retry of record_decision
// answers.
func (db *DB) FindSessionDecision(ctx context.Context, sessionID int64, decision string) (*SessionDecision, error) {
	var d SessionDecision
	err := db.QueryRowContext(ctx, `SELECT `+sessionDecisionColumns+` FROM session_decisions WHERE session_id = ? AND decision = ?`,
		sessionID, decision).
		Scan(&d.ID, &d.WorkbenchID, &d.SessionID, &d.TargetID, &d.AskID, &d.DecidedBy, &d.Decision, &d.Why, &d.IfWrong, &d.OwnerQuote, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("finding session %d's decision: %w", sessionID, err)
	}
	return &d, nil
}
