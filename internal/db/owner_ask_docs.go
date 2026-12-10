package db

import (
	"context"
	"fmt"
)

// SessionDocAsk is one review ask of a session, as the order of documents
// reads it (spec 2026-12-10-watchman-checkpoints §4).
type SessionDocAsk struct {
	ID, PreviousAskID int64 // PreviousAskID 0 = none
	// DocType is '' on a row filed before 00158.
	DocType, DocPath, Status, Answer string
}

// SessionDocAsks returns the session's review asks in every status, hidden in
// their author loop or not, oldest first; q is the db or the insert's tx.
func SessionDocAsks(q Querier, sessionID int64) ([]SessionDocAsk, error) {
	rows, err := q.QueryContext(context.Background(), `SELECT id, COALESCE(previous_ask_id, 0), doc_type, doc_path, status, answer
		FROM owner_asks WHERE session_id = ? AND kind = 'review' ORDER BY id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("listing the review asks of session %d: %w", sessionID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []SessionDocAsk
	for rows.Next() {
		var a SessionDocAsk
		if err := rows.Scan(&a.ID, &a.PreviousAskID, &a.DocType, &a.DocPath, &a.Status, &a.Answer); err != nil {
			return nil, fmt.Errorf("reading a review ask of session %d: %w", sessionID, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the review asks of session %d: %w", sessionID, err)
	}
	return out, nil
}
