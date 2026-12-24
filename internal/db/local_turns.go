package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"watchtower/internal/providers/caps"
)

// A chat on the local model may read raw text of a source the owner keeps on
// this Mac (ai.local_only), and its answers may quote it. So the turns the
// local model answered do not reach a cloud model while a source is ticked:
// this file is that rule, for the chat's own replay and for every other reader
// that puts chat text into a cloud model's prompt.

// LeaveOutLocalTurns reports whether a source is ticked now. The readers that
// feed a cloud model (ListRecentChatTurns, ListOwnerChatTurnsSince,
// ListOwnerChatTurns, chat titles) ask it at every read, since the daemon
// outlives a change of the setting. Package cmd sets it once, at start; nil =
// nothing is ticked.
var LeaveOutLocalTurns func() bool

// LeavesOutLocalTurns is LeaveOutLocalTurns' answer.
func LeavesOutLocalTurns() bool { return LeaveOutLocalTurns != nil && LeaveOutLocalTurns() }

// LocalChatReply reports whether a message is an answer of the local model. An
// answer of a local server's model that ran elsewhere looks the same and
// counts too.
func LocalChatReply(role, provider string) bool {
	c, _ := caps.For(provider)
	return role == "assistant" && c.LocalServer
}

// localProviders is the providers LocalChatReply counts, as an SQL list.
var localProviders = `('` + strings.Join(caps.LocalServerIDs(), `','`) + `')`

// NotLocalChatReply is LocalChatReply's opposite as SQL, over chat_messages m.
var NotLocalChatReply = `NOT (m.role = 'assistant' AND COALESCE(m.provider, '') IN ` + localProviders + `)`

// WithoutLocalTurns is rows of one chat, oldest first, without the answers of
// the local model and the owner message each of them answers.
func WithoutLocalTurns[T any](rows []T, of func(T) (role, provider string)) []T {
	local := inLocalTurn(rows, of)
	kept := make([]T, 0, len(rows))
	for i, r := range rows {
		if !local[i] {
			kept = append(kept, r)
		}
	}
	return kept
}

// inLocalTurn marks the rows WithoutLocalTurns leaves out.
func inLocalTurn[T any](rows []T, of func(T) (role, provider string)) []bool {
	local := make([]bool, len(rows))
	question := -1 // the owner message no answer has followed yet
	for i, r := range rows {
		role, provider := of(r)
		switch {
		case LocalChatReply(role, provider):
			local[i] = true
			if question >= 0 {
				local[question] = true
			}
			question = -1
		case role == "user":
			question = i
		case role == "assistant":
			question = -1
		}
	}
	return local
}

// notLocalTurn keeps messages m outside the ids of its argument, a JSON list
// (localTurnIDs).
const notLocalTurn = `m.id NOT IN (SELECT value FROM json_each(?))`

// localTurnIDs is the ids, as a JSON list, of the messages on the active
// branches that belong to a turn the local model answered; an empty list while
// nothing is ticked. A reader of the owner's words alone needs it: the answer
// that decides about a question is not among its rows. The caller reads its own
// rows in the same transaction, so no turn lands between the two reads.
func localTurnIDs(ctx context.Context, tx *sql.Tx) (string, error) {
	if !LeavesOutLocalTurns() {
		return "[]", nil
	}
	rows, err := tx.QueryContext(ctx, activeBranchCTE+`SELECT m.id, m.conversation_id, m.role, COALESCE(m.provider, '')
		FROM chat_messages m
		JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE c.id IN (SELECT conversation_id FROM chat_messages WHERE role = 'assistant' AND provider IN `+localProviders+`)
		  AND `+onActiveBranch+`
		ORDER BY m.conversation_id, m.id`)
	if err != nil {
		return "", fmt.Errorf("finding the turns of the local model: %w", err)
	}
	defer rows.Close()
	type message struct {
		id, conv       int64
		role, provider string
	}
	ids := []int64{}
	var chat []message // the rows of one conversation
	flush := func() {
		for i, local := range inLocalTurn(chat, func(m message) (string, string) { return m.role, m.provider }) {
			if local {
				ids = append(ids, chat[i].id)
			}
		}
		chat = chat[:0]
	}
	for rows.Next() {
		var m message
		if err := rows.Scan(&m.id, &m.conv, &m.role, &m.provider); err != nil {
			return "", fmt.Errorf("scanning a turn of the local model: %w", err)
		}
		if len(chat) > 0 && chat[0].conv != m.conv {
			flush()
		}
		chat = append(chat, m)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("finding the turns of the local model: %w", err)
	}
	flush()
	list, err := json.Marshal(ids)
	if err != nil {
		return "", fmt.Errorf("finding the turns of the local model: %w", err)
	}
	return string(list), nil
}

// beginCloudChatRead opens the read of a reader that feeds a cloud model: its
// transaction, for the caller to roll back, and the notLocalTurn argument.
func (db *DB) beginCloudChatRead() (*sql.Tx, string, error) {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, "", fmt.Errorf("opening a chat read: %w", err)
	}
	local, err := localTurnIDs(ctx, tx)
	if err != nil {
		_ = tx.Rollback()
		return nil, "", err
	}
	return tx, local, nil
}

// LocalChatReplies is the ids of conv's messages the local model wrote, on any
// branch. An artifact belongs to the message it names; an owner's version of it
// names the message it was made from.
func LocalChatReplies(ctx context.Context, q ChatQuerier, conv int64) (map[int64]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, role, COALESCE(provider, '') FROM chat_messages WHERE conversation_id = ?`, conv)
	if err != nil {
		return nil, fmt.Errorf("finding the answers of the local model: %w", err)
	}
	defer rows.Close()
	local := map[int64]bool{}
	for rows.Next() {
		var id int64
		var role, provider string
		if err := rows.Scan(&id, &role, &provider); err != nil {
			return nil, fmt.Errorf("scanning an answer of the local model: %w", err)
		}
		if LocalChatReply(role, provider) {
			local[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("finding the answers of the local model: %w", err)
	}
	return local, nil
}
