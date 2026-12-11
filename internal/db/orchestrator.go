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

// OrchestratorNow is a workbench's Now paragraph. Error and ErrorAt are the
// last failed build's; Body and BuiltAt stay from the last good one.
type OrchestratorNow struct {
	WorkbenchID                            int64
	Body, Trigger, BuiltAt, Error, ErrorAt string
}

// GetOrchestratorNow reads workbench wb's Now row; false when it has none.
func (db *DB) GetOrchestratorNow(ctx context.Context, wb int64) (OrchestratorNow, bool, error) {
	var n OrchestratorNow
	var e, eAt sql.NullString
	err := db.QueryRowContext(ctx, `SELECT workbench_id, body, trigger, built_at, error, error_at
		FROM orchestrator_now WHERE workbench_id = ?`, wb).Scan(&n.WorkbenchID, &n.Body, &n.Trigger, &n.BuiltAt, &e, &eAt)
	if errors.Is(err, sql.ErrNoRows) {
		return OrchestratorNow{}, false, nil
	}
	if err != nil {
		return OrchestratorNow{}, false, fmt.Errorf("reading the Now paragraph of workbench %d: %w", wb, err)
	}
	n.Error, n.ErrorAt = e.String, eAt.String
	return n, true, nil
}

// SaveOrchestratorNow is the one writer of a good build: an upsert that also
// clears the error.
func (db *DB) SaveOrchestratorNow(ctx context.Context, wb int64, body, trigger string, builtAt time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO orchestrator_now (workbench_id, body, trigger, built_at, error, error_at)
		VALUES (?, ?, ?, ?, NULL, NULL)
		ON CONFLICT(workbench_id) DO UPDATE SET body = excluded.body, trigger = excluded.trigger,
			built_at = excluded.built_at, error = NULL, error_at = NULL`,
		wb, body, trigger, orchestratorTime(builtAt))
	if err != nil {
		return fmt.Errorf("saving the Now paragraph of workbench %d: %w", wb, err)
	}
	return nil
}

// FailOrchestratorNow records a failed build: body and built_at stay; with no
// row yet both are "".
func (db *DB) FailOrchestratorNow(ctx context.Context, wb int64, trigger, msg string, at time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO orchestrator_now (workbench_id, body, trigger, built_at, error, error_at)
		VALUES (?, '', ?, '', ?, ?)
		ON CONFLICT(workbench_id) DO UPDATE SET trigger = excluded.trigger,
			error = excluded.error, error_at = excluded.error_at`,
		wb, trigger, msg, orchestratorTime(at))
	if err != nil {
		return fmt.Errorf("recording the failed Now build of workbench %d: %w", wb, err)
	}
	return nil
}

// OrchestratorUndo is what Undo of one orchestrator action restores.
type OrchestratorUndo struct {
	ActionID                              int64
	Kind, BeforeJSON, AfterJSON, UndoneAt string
}

// InsertOrchestratorUndo stores an action's undo row (inside the tool's
// transaction when q is a *sql.Tx).
func InsertOrchestratorUndo(q Querier, u OrchestratorUndo) error {
	if _, err := q.ExecContext(context.Background(), `INSERT INTO orchestrator_undo (action_id, kind, before_json, after_json)
		VALUES (?, ?, ?, ?)`, u.ActionID, u.Kind, u.BeforeJSON, u.AfterJSON); err != nil {
		return fmt.Errorf("storing the undo of action %d: %w", u.ActionID, err)
	}
	return nil
}

// GetOrchestratorUndo reads an action's undo row; false when it has none.
func GetOrchestratorUndo(q Querier, actionID int64) (OrchestratorUndo, bool, error) {
	var u OrchestratorUndo
	var at sql.NullString
	err := q.QueryRowContext(context.Background(), `SELECT action_id, kind, before_json, after_json, undone_at
		FROM orchestrator_undo WHERE action_id = ?`, actionID).Scan(&u.ActionID, &u.Kind, &u.BeforeJSON, &u.AfterJSON, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return OrchestratorUndo{}, false, nil
	}
	if err != nil {
		return OrchestratorUndo{}, false, fmt.Errorf("reading the undo of action %d: %w", actionID, err)
	}
	u.UndoneAt = at.String
	return u, true, nil
}

// ClaimOrchestratorUndoTx sets undone_at only where it is NULL, so two undos of
// one action do one write; false when the action was already undone (or has no
// undo row).
func ClaimOrchestratorUndoTx(tx *sql.Tx, actionID int64, at time.Time) (bool, error) {
	res, err := tx.Exec(`UPDATE orchestrator_undo SET undone_at = ? WHERE action_id = ? AND undone_at IS NULL`,
		orchestratorTime(at), actionID)
	if err != nil {
		return false, fmt.Errorf("claiming the undo of action %d: %w", actionID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claiming the undo of action %d: %w", actionID, err)
	}
	return n > 0, nil
}

// InsertOrchestratorTurnTx records the phone turn turnID of conversation conv,
// in the transaction that stores the owner's message.
func InsertOrchestratorTurnTx(tx *sql.Tx, turnID string, conv, ownerMessageID int64, at time.Time) error {
	if _, err := tx.Exec(`INSERT INTO orchestrator_turns (turn_id, conversation_id, owner_message_id, created_at)
		VALUES (?, ?, ?, ?)`, turnID, conv, ownerMessageID, orchestratorTime(at)); err != nil {
		return fmt.Errorf("recording orchestrator turn %q: %w", turnID, err)
	}
	return nil
}

// OrchestratorTurn finds turn turnID of conversation conv.
func OrchestratorTurn(q Querier, conv int64, turnID string) (ownerMessageID int64, found bool, err error) {
	err = q.QueryRowContext(context.Background(), `SELECT owner_message_id FROM orchestrator_turns
		WHERE conversation_id = ? AND turn_id = ?`, conv, turnID).Scan(&ownerMessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("reading orchestrator turn %q: %w", turnID, err)
	}
	return ownerMessageID, true, nil
}

// DeleteOrchestratorHistoryBefore is the retention sweep: one DELETE for the
// messages of orchestrator conversations older than cutoff, then one for
// orchestrator_turns. A rerun after a failure between them is idempotent.
// agent_actions rows (the audit) and every other chat stay. It returns the
// number of messages deleted.
func (db *DB) DeleteOrchestratorHistoryBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM chat_messages WHERE created_at < ?
		AND conversation_id IN (SELECT id FROM chat_conversations WHERE context_type = ?)`,
		float64(cutoff.UnixNano())/1e9, OrchestratorContextType)
	if err != nil {
		return 0, fmt.Errorf("deleting old orchestrator messages: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("deleting old orchestrator messages: %w", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM orchestrator_turns WHERE created_at < ?`, orchestratorTime(cutoff)); err != nil {
		return n, fmt.Errorf("deleting old orchestrator turns: %w", err)
	}
	return n, nil
}

// deleteWorkbenchOrchestratorTx drops workbench id's orchestrator chat (its
// messages go by cascade), the turn keys of that chat and its Now row.
func deleteWorkbenchOrchestratorTx(tx *sql.Tx, id int64) error {
	if _, err := tx.Exec(`DELETE FROM orchestrator_turns WHERE conversation_id IN
		(SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT))`,
		OrchestratorContextType, id); err != nil {
		return fmt.Errorf("deleting workbench %d orchestrator turns: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)`,
		OrchestratorContextType, id); err != nil {
		return fmt.Errorf("deleting workbench %d orchestrator chat: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM orchestrator_now WHERE workbench_id = ?`, id); err != nil {
		return fmt.Errorf("deleting workbench %d Now paragraph: %w", id, err)
	}
	return nil
}

// MergeOrchestratorChatTx is the orchestrator's part of a workbench merge. When
// only from has a chat, it becomes into's, and so does the context of its
// open actions. When both have one, into's stays: from's chat and turn keys
// are deleted and from's open actions are rejected. (from's Now row is dropped
// by the merge's own table list.) The returned notify tells the approval hook
// of the rejected actions; the caller runs it once tx committed.
func (db *DB) MergeOrchestratorChatTx(tx *sql.Tx, from, into int64) (notify func(), err error) {
	notify = func() {}
	var intoHas bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM chat_conversations
		WHERE context_type = ? AND context_id = CAST(? AS TEXT))`, OrchestratorContextType, into).Scan(&intoHas); err != nil {
		return notify, fmt.Errorf("reading the orchestrator chat of workbench %d: %w", into, err)
	}
	if !intoHas {
		if _, err := tx.Exec(`UPDATE chat_conversations SET context_id = CAST(? AS TEXT)
			WHERE context_type = ? AND context_id = CAST(? AS TEXT)`, into, OrchestratorContextType, from); err != nil {
			return notify, fmt.Errorf("moving the orchestrator chat of workbench %d: %w", from, err)
		}
		if _, err := tx.Exec(`UPDATE agent_actions SET context_id = CAST(? AS TEXT)
			WHERE context_type = ? AND context_id = CAST(? AS TEXT) AND status IN ('pending', 'approved')`,
			into, OrchestratorContextType, from); err != nil {
			return notify, fmt.Errorf("moving the orchestrator actions of workbench %d: %w", from, err)
		}
		return notify, nil
	}
	ids, err := openOrchestratorActionsTx(tx, from)
	if err != nil {
		return notify, err
	}
	now := orchestratorTime(time.Now())
	var rejected []int64
	for _, id := range ids {
		res, err := tx.Exec(`UPDATE agent_actions SET status = 'rejected', decided_at = ?
			WHERE id = ? AND status IN ('pending', 'approved')`, now, id)
		if err != nil {
			return notify, fmt.Errorf("rejecting orchestrator action %d: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			rejected = append(rejected, id)
		}
	}
	if err := deleteWorkbenchOrchestratorTx(tx, from); err != nil {
		return notify, err
	}
	return func() {
		for _, id := range rejected {
			db.approvalChanged(ActionRef(id))
		}
	}, nil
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
