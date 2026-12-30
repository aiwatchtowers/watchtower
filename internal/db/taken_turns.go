package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// chat_taken_turns (00288, spec 2026-12-29-watchman-manager 6.3): the messages
// of a Watchman goal chat the Mac took from a phone and has not started yet.
//
// Writers: the hub's tune_turn (InsertTakenTurn), the message's own `ai query`
// (DeleteWaitingTakenTurn, in the transaction that writes the owner's
// message), the hub's drain (FailTakenTurn and CountFailedTakenStart, which
// also delete the failed messages over MaxFailedTakenTurns,
// DeleteTakenTurnsOfDevice for an unlinked phone and DeleteTakenTurn for a
// message whose turn exists), the hub's unlink of a phone
// (DeleteTakenTurnsOfDevice), tune_cancel (DeleteTakenTurnOfSender) and the
// delete of the chat (the foreign key's cascade: Clear, a deleted target, the
// undo of a first goal). A check-in only reads it, and no writer of
// watchman_arming writes it. Between two of them the first commit wins: an
// error is written only on a row that still waits, and a row that is gone or
// has an error is never started. The files of a deleted row are unsent files
// again: chatstore's sweep of those frees them.

// MaxFailedTakenTurns is how many failed messages one chat keeps for their
// phones to collect; an older phone collects none.
const MaxFailedTakenTurns = 10

// TakenTurn is one chat_taken_turns row. Provider "" is Auto; Error "" means
// the message still waits.
type TakenTurn struct {
	TurnID          string
	ConversationID  int64
	Device          string // the phone that sent it
	Text            string
	AttachmentIDs   []int64
	Provider, Model string
	SentAt, TakenAt time.Time
	Attempts        int
	Error           string
}

const takenTurnCols = `turn_id, conversation_id, device, text, attachment_ids, COALESCE(provider, ''), COALESCE(model, ''),
	sent_at, taken_at, attempts, error`

// InsertTakenTurn stores t as a waiting message (Attempts and Error are not
// read). It fails when the chat is gone.
func InsertTakenTurn(ctx context.Context, q Querier, t TakenTurn) error {
	ids := t.AttachmentIDs
	if ids == nil {
		ids = []int64{}
	}
	files, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("storing taken turn %q: %w", t.TurnID, err)
	}
	pick := func(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
	if _, err := q.ExecContext(ctx, `INSERT INTO chat_taken_turns
		(turn_id, conversation_id, device, text, attachment_ids, provider, model, sent_at, taken_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.TurnID, t.ConversationID, t.Device, t.Text, string(files),
		pick(t.Provider), pick(t.Model), wmArmTime(t.SentAt), wmArmTime(t.TakenAt)); err != nil {
		return fmt.Errorf("storing taken turn %q: %w", t.TurnID, err)
	}
	return nil
}

// TakenTurns are conversation conv's taken messages, failed ones included,
// the oldest first.
func TakenTurns(ctx context.Context, q Querier, conv int64) ([]TakenTurn, error) {
	return takenTurns(ctx, q, `WHERE conversation_id = ?`, conv)
}

// WaitingTakenTurns are the messages of every chat that still wait, the
// oldest first.
func WaitingTakenTurns(ctx context.Context, q Querier) ([]TakenTurn, error) {
	return takenTurns(ctx, q, `WHERE error = ''`)
}

// TakenTurnByID finds conversation conv's taken message turnID.
func TakenTurnByID(ctx context.Context, q Querier, conv int64, turnID string) (TakenTurn, bool, error) {
	ts, err := takenTurns(ctx, q, `WHERE conversation_id = ? AND turn_id = ?`, conv, turnID)
	if err != nil || len(ts) == 0 {
		return TakenTurn{}, false, err
	}
	return ts[0], true, nil
}

func takenTurns(ctx context.Context, q Querier, where string, args ...any) ([]TakenTurn, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+takenTurnCols+` FROM chat_taken_turns `+where+` ORDER BY rowid`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading the taken turns: %w", err)
	}
	defer rows.Close()
	var out []TakenTurn
	for rows.Next() {
		var t TakenTurn
		var files, sent, taken string
		if err := rows.Scan(&t.TurnID, &t.ConversationID, &t.Device, &t.Text, &files, &t.Provider, &t.Model,
			&sent, &taken, &t.Attempts, &t.Error); err != nil {
			return nil, fmt.Errorf("reading the taken turns: %w", err)
		}
		if err := json.Unmarshal([]byte(files), &t.AttachmentIDs); err != nil {
			return nil, fmt.Errorf("reading taken turn %q: attachment_ids: %w", t.TurnID, err)
		}
		if t.SentAt, err = time.Parse(time.RFC3339Nano, sent); err != nil {
			return nil, fmt.Errorf("reading taken turn %q: sent_at: %w", t.TurnID, err)
		}
		if t.TakenAt, err = time.Parse(time.RFC3339Nano, taken); err != nil {
			return nil, fmt.Errorf("reading taken turn %q: taken_at: %w", t.TurnID, err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the taken turns: %w", err)
	}
	return out, nil
}

// TakenTurnWaitsSince reports whether conversation conv has a waiting message
// taken at since or later.
func TakenTurnWaitsSince(ctx context.Context, q Querier, conv int64, since time.Time) (bool, error) {
	var waits bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_taken_turns
		WHERE conversation_id = ? AND error = '' AND taken_at >= ?)`, conv, wmArmTime(since)).Scan(&waits); err != nil {
		return false, fmt.Errorf("reading the taken turns: %w", err)
	}
	return waits, nil
}

// FailTakenTurn ends the waiting message turnID with reason; done is false
// when it does not wait any more (gone, or ended before), and nothing changes.
func FailTakenTurn(ctx context.Context, d *DB, turnID, reason string) (done bool, err error) {
	return failTakenTurn(ctx, d, turnID, `UPDATE chat_taken_turns SET error = ? WHERE turn_id = ? AND error = ''`, reason, turnID)
}

// CountFailedTakenStart counts one failed start of the waiting message
// turnID; the one that reaches limit also ends it with reason. done as
// FailTakenTurn's.
func CountFailedTakenStart(ctx context.Context, d *DB, turnID string, limit int, reason string) (done bool, err error) {
	return failTakenTurn(ctx, d, turnID, `UPDATE chat_taken_turns SET attempts = attempts + 1,
		error = CASE WHEN attempts + 1 >= ? THEN ? ELSE '' END WHERE turn_id = ? AND error = ''`, limit, reason, turnID)
}

// failTakenTurn runs stmt, a change of turnID, and in its transaction deletes
// the oldest failed messages of the chat over MaxFailedTakenTurns, never
// turnID, whose failure is news to its phone.
func failTakenTurn(ctx context.Context, d *DB, turnID, stmt string, args ...any) (done bool, err error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("writing the taken turns: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if done, err = changeTakenTurns(ctx, tx, stmt, args...); err != nil || !done {
		return false, err
	}
	if _, err := changeTakenTurns(ctx, tx, `DELETE FROM chat_taken_turns WHERE rowid IN (
		SELECT o.rowid FROM chat_taken_turns o
		JOIN chat_taken_turns t ON t.conversation_id = o.conversation_id AND t.turn_id = ? AND t.error <> ''
		WHERE o.error <> '' AND o.turn_id <> t.turn_id ORDER BY o.rowid DESC LIMIT -1 OFFSET ?)`,
		turnID, MaxFailedTakenTurns-1); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("writing the taken turns: %w", err)
	}
	return true, nil
}

// DeleteWaitingTakenTurn deletes the message turnID only while it waits.
func DeleteWaitingTakenTurn(ctx context.Context, q Querier, turnID string) (done bool, err error) {
	return changeTakenTurns(ctx, q, `DELETE FROM chat_taken_turns WHERE turn_id = ? AND error = ''`, turnID)
}

// DeleteTakenTurn deletes the message turnID, waiting or failed.
func DeleteTakenTurn(ctx context.Context, q Querier, turnID string) error {
	_, err := changeTakenTurns(ctx, q, `DELETE FROM chat_taken_turns WHERE turn_id = ?`, turnID)
	return err
}

// DeleteTakenTurnOfSender deletes conversation conv's message turnID, waiting
// or failed, only when device sent it.
func DeleteTakenTurnOfSender(ctx context.Context, q Querier, conv int64, turnID, device string) (done bool, err error) {
	return changeTakenTurns(ctx, q, `DELETE FROM chat_taken_turns WHERE conversation_id = ? AND turn_id = ? AND device = ?`,
		conv, turnID, device)
}

// DeleteTakenTurnsOfDevice deletes every message device sent, in every chat:
// a phone that is unlinked neither runs one nor collects its text. The id's
// case does not matter, as in the hub's list of phones.
func DeleteTakenTurnsOfDevice(ctx context.Context, q Querier, device string) error {
	_, err := changeTakenTurns(ctx, q, `DELETE FROM chat_taken_turns WHERE device = ? COLLATE NOCASE`, device)
	return err
}

func changeTakenTurns(ctx context.Context, q Querier, stmt string, args ...any) (bool, error) {
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return false, fmt.Errorf("writing the taken turns: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("writing the taken turns: %w", err)
	}
	return n > 0, nil
}

// WatchmanGoalReached reports whether targetID's goal is reached.
func WatchmanGoalReached(ctx context.Context, q Querier, targetID int64) (bool, error) {
	var reached bool
	err := q.QueryRowContext(ctx, `SELECT reached_at IS NOT NULL FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&reached)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the goal of target %d: %w", targetID, err)
	}
	return reached, nil
}
