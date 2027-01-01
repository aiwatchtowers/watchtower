package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Watchman orchestrator storage (migration 00225, spec
// 2026-12-09-watchman-orchestrator-design.md §6.1, §6.3, §6.4, §6.6).

// OrchestratorContextType is chat_conversations.context_type of a workbench's
// orchestrator chat; its context_id is the workbench id and project_id stays
// NULL (that column points at AI Chat projects).
const OrchestratorContextType = "orchestrator"

// orchestratorTime is the stamp of every column of these tables: RFC 3339 UTC.
func orchestratorTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// OrchestratorTurnAccess is what a console turn's tools may do, as its
// starter said: Origin (orchestrator.OriginMac, OriginPhone, or anything else
// = reads only), Grants (the phone's JSON grants) and SentAt (RFC 3339, the
// phone's send time). A check-in's Grants are the sessions whose owner's lines
// its prompt shows, with their number (orchestrator.CheckinGrants). The turn's MCP child
// reads it from the turn's row.
// PickDropped says the chat's (or the message's) model pick was not offered
// and the turn ran on Auto; the phone's feed marks the message with it.
type OrchestratorTurnAccess struct {
	Origin, Grants, SentAt string
	PickDropped            bool
}

// OrchestratorTurnRecord is one orchestrator_turns row.
type OrchestratorTurnRecord struct {
	OwnerMessageID int64
	Access         OrchestratorTurnAccess
}

// InsertOrchestratorTurnTx records turn turnID of conversation conv with its
// access, in the transaction that stores the owner's message. created_at
// keeps at's full precision (RFC 3339 with fractions): the MCP child judges
// a phone turn's age at it, and a whole second would let a turn just over
// ten minutes old keep its grants. The pruning compares it as a time
// (julianday), never as a string: "…:00.5Z" sorts before "…:00Z".
func InsertOrchestratorTurnTx(tx *sql.Tx, turnID string, conv, ownerMessageID int64, access OrchestratorTurnAccess, at time.Time) error {
	if _, err := tx.Exec(`INSERT INTO orchestrator_turns (turn_id, conversation_id, owner_message_id, created_at, origin, grants, sent_at, pick_dropped)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, turnID, conv, ownerMessageID, at.UTC().Format(time.RFC3339Nano),
		access.Origin, access.Grants, access.SentAt, access.PickDropped); err != nil {
		return fmt.Errorf("recording orchestrator turn %q: %w", turnID, err)
	}
	return nil
}

// RenewOrchestratorTurnTx gives turn turnID of conversation conv the access and
// the time of a new run of it, under the same owner message: a check-in's slot
// reruns with its turn id, and the new run reads the owner's lines anew.
func RenewOrchestratorTurnTx(tx *sql.Tx, turnID string, conv int64, access OrchestratorTurnAccess, at time.Time) error {
	if _, err := tx.Exec(`UPDATE orchestrator_turns SET created_at = ?, origin = ?, grants = ?, sent_at = ?, pick_dropped = ?
		WHERE conversation_id = ? AND turn_id = ?`, at.UTC().Format(time.RFC3339Nano),
		access.Origin, access.Grants, access.SentAt, access.PickDropped, conv, turnID); err != nil {
		return fmt.Errorf("renewing orchestrator turn %q: %w", turnID, err)
	}
	return nil
}

// OrchestratorTurn finds turn turnID of conversation conv.
func OrchestratorTurn(q Querier, conv int64, turnID string) (OrchestratorTurnRecord, bool, error) {
	var r OrchestratorTurnRecord
	err := q.QueryRowContext(context.Background(), `SELECT owner_message_id, origin, grants, sent_at, pick_dropped FROM orchestrator_turns
		WHERE conversation_id = ? AND turn_id = ?`, conv, turnID).Scan(&r.OwnerMessageID, &r.Access.Origin, &r.Access.Grants, &r.Access.SentAt, &r.Access.PickDropped)
	if errors.Is(err, sql.ErrNoRows) {
		return OrchestratorTurnRecord{}, false, nil
	}
	if err != nil {
		return OrchestratorTurnRecord{}, false, fmt.Errorf("reading orchestrator turn %q: %w", turnID, err)
	}
	return r, true, nil
}

// OrchestratorTurnRecordedAt is when turn turnID of conversation conv was
// recorded: the moment its `ai query` composed it, so the turn's MCP child
// judges a phone turn's age (orchestrator.TurnOrigin) on the same clock
// reading as the prompt's stale note. For a check-in it is the moment before
// its prompt's owner lines were read (orchestrator.CheckinOwner.Since). found is false without the row; an
// unreadable time is an error.
func OrchestratorTurnRecordedAt(q Querier, conv int64, turnID string) (at time.Time, found bool, err error) {
	var raw string
	err = q.QueryRowContext(context.Background(), `SELECT created_at FROM orchestrator_turns
		WHERE conversation_id = ? AND turn_id = ?`, conv, turnID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("reading orchestrator turn %q: %w", turnID, err)
	}
	at, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, true, fmt.Errorf("reading orchestrator turn %q: created_at: %w", turnID, err)
	}
	return at, true, nil
}

// NewestOrchestratorTurn is the turn id of conversation conv's newest turn
// row ("" = none): the one a running turn's MCP child must be.
func NewestOrchestratorTurn(q Querier, conv int64) (string, error) {
	var id string
	err := q.QueryRowContext(context.Background(), `SELECT turn_id FROM orchestrator_turns
		WHERE conversation_id = ? ORDER BY rowid DESC LIMIT 1`, conv).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the newest orchestrator turn: %w", err)
	}
	return id, nil
}

// DeleteOrchestratorHistoryBefore is the retention sweep, one transaction:
// the messages of orchestrator conversations older than cutoff, then their
// turn keys older than cutoff (a goal chat's keys stay with their
// conversation). chat_messages.parent_id cascades, and real messages form a
// chain (each reply's parent is the message before it), so the old rows are
// detached and the children that stay are re-rooted (parent_id NULL) before
// the old rows go. agent_actions rows (the audit) and every other chat stay.
// It returns the number of messages deleted.
func (db *DB) DeleteOrchestratorHistoryBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	const old = `SELECT id FROM chat_messages WHERE created_at < ?
		AND conversation_id IN (SELECT id FROM chat_conversations WHERE context_type = ?)`
	at := float64(cutoff.UnixNano()) / 1e9
	var n int64
	// BeginTx on ctx, not WithTx: the daemon's retention phase runs under
	// the cycle's ctx, so a shutdown stops the wait for the write lock too.
	err := db.withTxContext(ctx, func(tx *sql.Tx) error {
		convs, err := sweptConsolesTx(ctx, tx, at)
		if err != nil {
			return err
		}
		// An older binary's unlinked tail is chained first, as the next link
		// would chain it: tail_floor below then freezes every row with no
		// parent as a root on purpose.
		for _, conv := range convs {
			if err := ChainChatTailTx(ctx, tx, conv); err != nil {
				return err
			}
		}
		// Every old row is detached too, not only the children that stay:
		// since 00241 the old rows chain to each other, and a cascade down a
		// chain deeper than SQLite's trigger depth (1000) fails the DELETE.
		if _, err := tx.ExecContext(ctx, `UPDATE chat_messages SET parent_id = NULL
			WHERE parent_id IS NOT NULL AND (id IN (`+old+`) OR parent_id IN (`+old+`))`,
			at, OrchestratorContextType, at, OrchestratorContextType); err != nil {
			return fmt.Errorf("re-rooting the orchestrator messages that stay: %w", err)
		}
		// Counted first: a cascade through parent_id is not in RowsAffected.
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+old+`)`, at, OrchestratorContextType).Scan(&n); err != nil {
			return fmt.Errorf("counting old orchestrator messages: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE id IN (`+old+`)`, at, OrchestratorContextType); err != nil {
			return fmt.Errorf("deleting old orchestrator messages: %w", err)
		}
		// The sweep's survivors that lost their parent are roots on purpose:
		// a sibling reply re-rooted newer than every linked row must not read
		// as an older binary's unlinked tail (#3014 D3b, 00243). A leaf that
		// no longer names a row of the chat (the sweep deleted it) moves to
		// the newest row that stays, so the path, the replay and the next
		// link all go on from it instead of from nothing; a leaf that stays
		// is left alone.
		for _, conv := range convs {
			if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET
				tail_floor = (SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?),
				active_leaf_message_id = CASE WHEN EXISTS (SELECT 1 FROM chat_messages
					WHERE id = active_leaf_message_id AND conversation_id = ?) THEN active_leaf_message_id
					ELSE (SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?) END
				WHERE id = ?`, conv, conv, conv, conv); err != nil {
				return fmt.Errorf("marking the roots of orchestrator chat %d: %w", conv, err)
			}
		}
		// Console keys only: a Watchman goal chat's keys (its turns record
		// here too) live as long as its conversation, whose delete cascades.
		if _, err := tx.ExecContext(ctx, `DELETE FROM orchestrator_turns WHERE julianday(created_at) < julianday(?)
			AND conversation_id IN (SELECT id FROM chat_conversations WHERE context_type = ?)`,
			cutoff.UTC().Format(time.RFC3339Nano), OrchestratorContextType); err != nil {
			return fmt.Errorf("deleting old orchestrator turns: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// sweptConsolesTx answers the orchestrator chats with messages older than at.
func sweptConsolesTx(ctx context.Context, tx *sql.Tx, at float64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT conversation_id FROM chat_messages WHERE created_at < ?
		AND conversation_id IN (SELECT id FROM chat_conversations WHERE context_type = ?)`, at, OrchestratorContextType)
	if err != nil {
		return nil, fmt.Errorf("reading the orchestrator chats to sweep: %w", err)
	}
	defer rows.Close()
	var convs []int64
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("reading the orchestrator chats to sweep: %w", err)
		}
		convs = append(convs, c)
	}
	return convs, rows.Err()
}

// withTxContext is WithTx with the transaction begun on ctx.
func (db *DB) withTxContext(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteWorkbenchOrchestratorTx drops workbench id's orchestrator chat (its
// messages and turn keys go by cascade) and its Now row.
func deleteWorkbenchOrchestratorTx(tx *sql.Tx, id int64) error {
	if _, err := tx.Exec(`DELETE FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)`,
		OrchestratorContextType, id); err != nil {
		return fmt.Errorf("deleting workbench %d orchestrator chat: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM orchestrator_now WHERE workbench_id = ?`, id); err != nil {
		return fmt.Errorf("deleting workbench %d Now paragraph: %w", id, err)
	}
	return nil
}

// closeOrchestratorActionsTx rejects every pending or approved orchestrator
// action of workbench wb with reason (status rejected, decided_at stamped,
// error = reason) and returns the ids it closed and a notify for the approval
// hook (run it once tx committed). A merge or delete never moves them: the
// approval hash covers the arguments, not the workbench.
func (db *DB) closeOrchestratorActionsTx(tx *sql.Tx, wb int64, reason string) (closed []int64, notify func(), err error) {
	ids, err := openOrchestratorActionsTx(tx, wb)
	if err != nil {
		return nil, nil, err
	}
	now := orchestratorTime(time.Now())
	for _, id := range ids {
		res, err := tx.Exec(`UPDATE agent_actions SET status = 'rejected', decided_at = ?, error = ?
			WHERE id = ? AND status IN ('pending', 'approved')`, now, reason, id)
		if err != nil {
			return nil, nil, fmt.Errorf("closing orchestrator action %d: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			closed = append(closed, id)
		}
	}
	return closed, func() {
		for _, id := range closed {
			db.approvalChanged(ActionRef(id))
		}
	}, nil
}

// MergeOrchestratorChatTx is the orchestrator's part of a workbench merge.
// from's pending and approved orchestrator actions are rejected with reason in
// every case (never moved: the approval hash does not cover the workbench). When
// only from has a chat, it becomes into's; when both have one, into's stays and
// from's chat (messages and turn keys by cascade) is deleted. (from's Now row is
// dropped by the merge's own table list.) It returns the closed action ids and a
// notify for the approval hook; the caller runs it once tx committed.
func (db *DB) MergeOrchestratorChatTx(tx *sql.Tx, from, into int64, reason string) (closed []int64, notify func(), err error) {
	closed, notify, err = db.closeOrchestratorActionsTx(tx, from, reason)
	if err != nil {
		return nil, func() {}, err
	}
	var intoHas bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM chat_conversations
		WHERE context_type = ? AND context_id = CAST(? AS TEXT))`, OrchestratorContextType, into).Scan(&intoHas); err != nil {
		return nil, func() {}, fmt.Errorf("reading the orchestrator chat of workbench %d: %w", into, err)
	}
	if !intoHas {
		if _, err := tx.Exec(`UPDATE chat_conversations SET context_id = CAST(? AS TEXT)
			WHERE context_type = ? AND context_id = CAST(? AS TEXT)`, into, OrchestratorContextType, from); err != nil {
			return nil, func() {}, fmt.Errorf("moving the orchestrator chat of workbench %d: %w", from, err)
		}
		return closed, notify, nil
	}
	if err := deleteWorkbenchOrchestratorTx(tx, from); err != nil {
		return nil, func() {}, err
	}
	return closed, notify, nil
}

// openOrchestratorActionsTx is the ids of workbench wb's orchestrator actions
// still waiting (pending or approved).
func openOrchestratorActionsTx(tx *sql.Tx, wb int64) ([]int64, error) {
	rows, err := tx.Query(`SELECT id FROM agent_actions
		WHERE context_type = ? AND context_id = CAST(? AS TEXT) AND status IN ('pending', 'approved')`,
		OrchestratorContextType, wb)
	if err != nil {
		return nil, fmt.Errorf("reading the orchestrator actions of workbench %d: %w", wb, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the orchestrator actions of workbench %d: %w", wb, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the orchestrator actions of workbench %d: %w", wb, err)
	}
	return ids, nil
}
