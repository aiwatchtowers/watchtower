package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
