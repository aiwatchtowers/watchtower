package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Owner actions (always-on hub, Phase 1 plan Task 18, spec P4 (a)): an
// insert into a journalled table keyed by its host-local id (ideas) that a
// host without the writer lease must not make itself — both hosts would
// hand out the same next id. It queues the insert in
// handback_action_outbox instead; the runner (internal/aoh/actions) sends
// it to the holder as act/<self>/<n>, the holder applies it once
// (ApplyOwnerActionTx, recorded in owner_actions, which ships with the
// inserted row) and the sender copies the answer back into its outbox row
// (FinishOwnerActionTx).

// The owner action kinds.
const (
	// OwnerActionIdeaCreate is ideas.create: a manual idea, its owner
	// mention with it.
	OwnerActionIdeaCreate = "idea.create"
	// OwnerActionChatIdea is a chat-born idea (ideas.create_from_chat, the
	// chat's knowledge prefix). The holder inserts the idea; its chat
	// mention quotes the chat and stays on the sender (P7), added there
	// when the idea is here.
	OwnerActionChatIdea = "idea.from_chat"
)

// IdeaCreatePayload is OwnerActionIdeaCreate's payload.
type IdeaCreatePayload struct {
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Essence string `json:"essence"`
}

// ChatIdeaPayload is OwnerActionChatIdea's payload: what the holder needs.
type ChatIdeaPayload struct {
	Kind string `json:"kind"`
	Body string `json:"body"`
}

// ChatIdeaLocal is OwnerActionChatIdea's sender-only part.
type ChatIdeaLocal struct {
	ConversationID int64 `json:"conversation_id"`
	MessageID      int64 `json:"message_id"`
}

// OwnerAction is one handback_action_outbox row.
type OwnerAction struct {
	N        int64
	Kind     string
	Payload  string
	Local    string
	Saved    bool
	Done     bool
	ResultID int64
	Refusal  string
}

// ideaKinds are ideas.kind's values (its CHECK).
var ideaKinds = map[string]bool{"idea": true, "decision": true, "note": true}

// ErrOwnerActionRefused wraps a payload the holder will not apply; the
// refusal is recorded and the sender sees it.
var ErrOwnerActionRefused = errors.New("owner action refused")

// MaxOwnerActionPayload caps an owner action's payload: its act record,
// sealed and encoded, must stay well under peer's envelope limit, or it
// could never be sent. A bigger one is refused when it is queued.
const MaxOwnerActionPayload = 256 << 10

// SubmitIdeaCreateTx queues ideas.create in the caller's write; n is the
// action's number.
func SubmitIdeaCreateTx(tx *sql.Tx, kind, title, essence string) (int64, error) {
	if !ideaKinds[kind] {
		return 0, fmt.Errorf("owner action: idea kind %q: %w", kind, ErrOwnerActionRefused)
	}
	return submitOwnerActionTx(tx, OwnerActionIdeaCreate, IdeaCreatePayload{Kind: kind, Title: title, Essence: essence}, nil)
}

// SubmitChatIdeaTx queues a chat-born idea in the caller's write.
func SubmitChatIdeaTx(tx *sql.Tx, kind, body string, conversationID, messageID int64) (int64, error) {
	if !ideaKinds[kind] {
		return 0, fmt.Errorf("owner action: idea kind %q: %w", kind, ErrOwnerActionRefused)
	}
	return submitOwnerActionTx(tx, OwnerActionChatIdea, ChatIdeaPayload{Kind: kind, Body: body},
		ChatIdeaLocal{ConversationID: conversationID, MessageID: messageID})
}

// SaveChatIdea records a chat's knowledge prefix in one write: the idea
// and its chat mention (CreateIdeaFromChatTx) while holds says this host
// holds the always-on hub's writer lease (nil: always), else an owner
// action (SubmitChatIdeaTx). holds is asked under the write lock, right
// before the insert, so a lease lost while the write waited for the lock
// queues instead; it must not touch the database. It returns the idea's id
// or the owner action's number, the other 0.
func (db *DB) SaveChatIdea(kind, body string, conversationID, messageID int64, holds func() bool) (id, pending int64, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		var err error
		if holds == nil || holds() {
			id, err = CreateIdeaFromChatTx(tx, kind, body, conversationID, messageID)
		} else {
			pending, err = SubmitChatIdeaTx(tx, kind, body, conversationID, messageID)
		}
		return err
	})
	return id, pending, err
}

func submitOwnerActionTx(tx *sql.Tx, kind string, payload, local any) (int64, error) {
	p, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("owner action %s: %w", kind, err)
	}
	if len(p) > MaxOwnerActionPayload {
		return 0, fmt.Errorf("owner action %s: %d bytes, over %d: %w", kind, len(p), MaxOwnerActionPayload, ErrOwnerActionRefused)
	}
	l := ""
	if local != nil {
		b, err := json.Marshal(local)
		if err != nil {
			return 0, fmt.Errorf("owner action %s: %w", kind, err)
		}
		l = string(b)
	}
	res, err := tx.Exec(`INSERT INTO handback_action_outbox (kind, payload, local) VALUES (?, ?, ?)`, kind, string(p), l)
	if err != nil {
		return 0, fmt.Errorf("owner action %s: queueing: %w", kind, err)
	}
	return res.LastInsertId()
}

// OwnerActionsToSend lists, oldest first, the open outbox rows whose act
// record is not saved yet or was saved before resaveBefore: an action the
// holder has not answered yet is sent again before the relay's retention
// drops its record (the holder's ledger makes the resend harmless).
func OwnerActionsToSend(ctx context.Context, d *sql.DB, resaveBefore time.Time) ([]OwnerAction, error) {
	return queryOwnerActions(ctx, d, ownerActionSelect+` WHERE done = 0 AND (saved = 0 OR saved_at < ?) ORDER BY n`,
		resaveBefore.UTC().Format(ownerActionTime))
}

// OwnerActionsOpen lists the outbox rows not done, oldest first.
func OwnerActionsOpen(ctx context.Context, d *sql.DB) ([]OwnerAction, error) {
	return queryOwnerActions(ctx, d, ownerActionSelect+` WHERE done = 0 ORDER BY n`)
}

// GetOwnerAction reads outbox row n; nil when there is none (never queued, or
// pruned a month after it was done).
func GetOwnerAction(ctx context.Context, d *sql.DB, n int64) (*OwnerAction, error) {
	as, err := queryOwnerActions(ctx, d, ownerActionSelect+` WHERE n = ?`, n)
	if err != nil || len(as) == 0 {
		return nil, err
	}
	return &as[0], nil
}

// ownerActionTime is the outbox's saved_at/done_at layout (sortable text).
const ownerActionTime = "2006-01-02T15:04:05.000Z"

const ownerActionSelect = `SELECT n, kind, payload, local, saved, done, result_id, refusal FROM handback_action_outbox`

func queryOwnerActions(ctx context.Context, d *sql.DB, query string, args ...any) ([]OwnerAction, error) {
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("owner actions: listing: %w", err)
	}
	defer rows.Close()
	var out []OwnerAction
	for rows.Next() {
		var a OwnerAction
		if err := rows.Scan(&a.N, &a.Kind, &a.Payload, &a.Local, &a.Saved, &a.Done, &a.ResultID, &a.Refusal); err != nil {
			return nil, fmt.Errorf("owner actions: listing: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MarkOwnerActionSaved records that act/<self>/<n> was put in the zone at.
func MarkOwnerActionSaved(ctx context.Context, d *sql.DB, n int64, at time.Time) error {
	if _, err := d.ExecContext(ctx, `UPDATE handback_action_outbox SET saved = 1, saved_at = ? WHERE n = ?`,
		at.UTC().Format(ownerActionTime), n); err != nil {
		return fmt.Errorf("owner action %d: marking it saved: %w", n, err)
	}
	return nil
}

// OwnerActionApplied is an owner_actions row.
type OwnerActionApplied struct {
	ResultID  int64
	Refusal   string
	AppliedBy string
}

// OwnerActionAppliedTx reads owner_actions' row of (sender, n); ok false
// when the action was not applied here nor its row shipped here yet.
func OwnerActionAppliedTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, sender string, n int64) (OwnerActionApplied, bool, error) {
	var a OwnerActionApplied
	err := q.QueryRowContext(ctx, `SELECT result_id, refusal, applied_by FROM owner_actions WHERE sender = ? AND n = ?`,
		sender, n).Scan(&a.ResultID, &a.Refusal, &a.AppliedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, fmt.Errorf("owner action %s/%d: reading the ledger: %w", sender, n, err)
	}
	return a, true, nil
}

// ApplyOwnerActionTx applies (sender, n) on the holder in tx and records
// it in owner_actions, the ledger row and the inserted row in one write.
// A payload it will not apply (an unknown kind, a bad value) is recorded
// refused, with nothing inserted; any other error leaves tx to roll back
// and the action to the next pass. Already in the ledger: nothing.
func ApplyOwnerActionTx(ctx context.Context, tx *sql.Tx, self, sender string, n int64, kind string, payload json.RawMessage, now time.Time) error {
	if _, ok, err := OwnerActionAppliedTx(ctx, tx, sender, n); err != nil || ok {
		return err
	}
	id, err := applyOwnerAction(tx, kind, payload, now)
	refusal := ""
	if errors.Is(err, ErrOwnerActionRefused) {
		refusal, id, err = err.Error(), 0, nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO owner_actions (sender, n, kind, result_id, refusal, applied_by, applied_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, sender, n, kind, id, refusal, self, now.UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		return fmt.Errorf("owner action %s/%d: recording it: %w", sender, n, err)
	}
	return nil
}

func applyOwnerAction(tx *sql.Tx, kind string, payload json.RawMessage, now time.Time) (int64, error) {
	refuse := func(why string) error { return fmt.Errorf("owner action %s: %s: %w", kind, why, ErrOwnerActionRefused) }
	switch kind {
	case OwnerActionIdeaCreate:
		var p IdeaCreatePayload
		if json.Unmarshal(payload, &p) != nil || !ideaKinds[p.Kind] {
			return 0, refuse("bad payload")
		}
		// CreateManualIdeaTx writes through tx only.
		return (&DB{}).CreateManualIdeaTx(tx, p.Kind, p.Title, p.Essence, now)
	case OwnerActionChatIdea:
		var p ChatIdeaPayload
		if json.Unmarshal(payload, &p) != nil || !ideaKinds[p.Kind] {
			return 0, refuse("bad payload")
		}
		return insertChatIdeaTx(tx, p.Kind, p.Body)
	}
	return 0, refuse("unknown kind")
}

// FinishOwnerActionTx runs n's sender-side part once the holder's answer
// is here and marks the outbox row done with it. A chat idea gets its chat
// mention, which only waits for the idea row: done false, nothing written,
// while the idea is not here yet (it usually ships in the ledger row's
// batch; a batch split between the two only delays it). now stamps done_at.
func FinishOwnerActionTx(ctx context.Context, tx *sql.Tx, a OwnerAction, ans OwnerActionApplied, now time.Time) (bool, error) {
	if a.Kind == OwnerActionChatIdea && ans.Refusal == "" && ans.ResultID > 0 {
		var here bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ideas WHERE id = ?)`, ans.ResultID).Scan(&here); err != nil {
			return false, fmt.Errorf("owner action %d: %w", a.N, err)
		}
		if !here {
			return false, nil
		}
		var p ChatIdeaPayload
		var l ChatIdeaLocal
		if err := json.Unmarshal([]byte(a.Payload), &p); err != nil {
			return false, fmt.Errorf("owner action %d: payload: %w", a.N, err)
		}
		if err := json.Unmarshal([]byte(a.Local), &l); err != nil {
			return false, fmt.Errorf("owner action %d: local part: %w", a.N, err)
		}
		if err := insertChatIdeaMentionTx(tx, ans.ResultID, p.Body, l.ConversationID, l.MessageID); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE handback_action_outbox SET done = 1, done_at = ?, result_id = ?, refusal = ? WHERE n = ? AND done = 0`,
		now.UTC().Format(ownerActionTime), ans.ResultID, ans.Refusal, a.N); err != nil {
		return false, fmt.Errorf("owner action %d: marking it done: %w", a.N, err)
	}
	return true, nil
}

// PruneOwnerActions deletes the outbox rows done (answered) before cutoff,
// however long they waited before.
func PruneOwnerActions(ctx context.Context, d *sql.DB, cutoff time.Time) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM handback_action_outbox WHERE done = 1 AND done_at < ?`,
		cutoff.UTC().Format(ownerActionTime)); err != nil {
		return fmt.Errorf("owner actions: pruning: %w", err)
	}
	return nil
}
