package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The long calls the owner was asked about (watchman_long_calls, spec
// 2026-12-29-watchman-manager-design §5.4). The stall watch's long-call pass
// alone writes a row, in the transaction that files the card. A row stays when
// its card closes, so a call is asked about once, and goes with its session
// (cascade), so the pass finds its cards by their argument, not by this table.
// A row is deleted so that the pass asks again, in three cases: the owner's
// yes could not be checked and stopped nothing (restart_session), the owner
// took the session back (the pass, with the close of its card), or the carded
// call ended while a parallel one of the same start still runs (either). Each
// delete names the start, so a newer call's row stays.

// WatchmanLongCallArg is the restart_session argument that makes a proposal
// the card of a long call: the call's start. WatchmanLongCallIDArg is the
// call's id in the agent's log, as parallel calls share a start; absent when
// the log names none. Go alone sets them.
const (
	WatchmanLongCallArg   = "long_call_started_at"
	WatchmanLongCallIDArg = "long_call_id"
)

const longCallStartSQL = `CASE WHEN json_valid(args_json) THEN json_extract(args_json, '$.` + WatchmanLongCallArg + `') END`

// NotLongCallCardSQL keeps the agent_actions rows that are no long call's card.
const NotLongCallCardSQL = `(` + longCallStartSQL + `) IS NULL`

// WatchmanLongCallTime is a call's start as the table and the cards keep it.
func WatchmanLongCallTime(t time.Time) string { return wmStallTime(t) }

// WatchmanLongCallCarded is the start of the call sessionID's owner was asked
// about, zero without one.
func (db *DB) WatchmanLongCallCarded(sessionID int64) (time.Time, error) {
	var started sql.NullString
	err := db.QueryRow(`SELECT call_started_at FROM watchman_long_calls WHERE session_id = ? AND card_at IS NOT NULL`, sessionID).Scan(&started)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("reading the long call of session %d: %w", sessionID, err)
	}
	at, err := wmParseStallTime("call_started_at", started)
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// PutWatchmanLongCallTx records, with its card, that the owner is asked about
// sessionID's call; put is false when the row names that call already.
func PutWatchmanLongCallTx(tx *sql.Tx, sessionID int64, started, cardAt time.Time) (put bool, err error) {
	res, err := tx.Exec(`INSERT INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET call_started_at = excluded.call_started_at, card_at = excluded.card_at
		WHERE call_started_at <> excluded.call_started_at`, sessionID, wmStallTime(started), wmStallTime(cardAt))
	if err != nil {
		return false, fmt.Errorf("writing the long call of session %d: %w", sessionID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("writing the long call of session %d: %w", sessionID, err)
	}
	return n > 0, nil
}

// DeleteWatchmanLongCallTx forgets that the owner was asked about sessionID's
// call begun at started, so the next pass may ask again. Another call's row
// stays.
func DeleteWatchmanLongCallTx(tx *sql.Tx, sessionID int64, started time.Time) error {
	if _, err := tx.Exec(`DELETE FROM watchman_long_calls WHERE session_id = ? AND call_started_at = ?`,
		sessionID, wmStallTime(started)); err != nil {
		return fmt.Errorf("deleting the long call of session %d: %w", sessionID, err)
	}
	return nil
}

// LongCallCard is a long call's card that still waits for the owner.
type LongCallCard struct {
	ActionID, SessionID int64
	// CallID is the call's id in the agent's log, "" when it named none.
	CallID string
	// Started is the start of the call it asks about; zero when the argument
	// is no time.
	Started time.Time
}

// PendingLongCallCards reads the long calls' cards that wait for the owner.
func (db *DB) PendingLongCallCards() ([]LongCallCard, error) {
	rows, err := db.Query(`SELECT id, COALESCE(json_extract(args_json, '$.session_id'), 0), CAST(` + longCallStartSQL + ` AS TEXT),
		COALESCE(CAST(json_extract(args_json, '$.` + WatchmanLongCallIDArg + `') AS TEXT), '')
		FROM agent_actions WHERE status = 'pending' AND tool = 'restart_session' AND NOT (` + NotLongCallCardSQL + `) ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("reading the long calls' cards: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []LongCallCard
	for rows.Next() {
		var c LongCallCard
		var started string
		if err := rows.Scan(&c.ActionID, &c.SessionID, &started, &c.CallID); err != nil {
			return nil, fmt.Errorf("reading the long calls' cards: %w", err)
		}
		if at, err := time.Parse(time.RFC3339Nano, started); err == nil {
			c.Started = at
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
