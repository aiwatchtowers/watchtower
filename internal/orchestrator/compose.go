package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// ErrNotOrchestratorChat is a conversation that is not a workbench's console
// chat, or whose workbench is gone.
var ErrNotOrchestratorChat = errors.New("this conversation is not a project console chat")

// ContextID is the workbench id of console chat conv, as its context_id
// holds it; ErrNotOrchestratorChat for any other conversation.
func ContextID(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, conv int64) (string, error) {
	var contextType, contextID sql.NullString
	err := q.QueryRowContext(ctx, `SELECT context_type, context_id FROM chat_conversations WHERE id = ?`, conv).
		Scan(&contextType, &contextID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && contextType.String != db.OrchestratorContextType) {
		return "", ErrNotOrchestratorChat
	}
	if err != nil {
		return "", fmt.Errorf("reading the console chat: %w", err)
	}
	return contextID.String, nil
}

// Compose builds one console chat turn: the system prompt and the prompt —
// the fresh state brief, fenced, then the replay of the earlier messages (the
// running turn's own rows left out) and the owner's text, which is never
// fenced. Every turn reads the brief anew (spec §6.1, D8). retry says the
// turn is a Retry, which leaves the message it sends again out of the replay.
func Compose(ctx context.Context, d *db.DB, conv int64, turnID, text string, retry, withTools bool, live Live) (system, prompt string, err error) {
	raw, err := ContextID(ctx, d, conv)
	if err != nil {
		return "", "", err
	}
	wb, perr := strconv.ParseInt(raw, 10, 64)
	if perr != nil || wb <= 0 {
		return "", "", ErrNotOrchestratorChat
	}
	if _, err := d.GetWorkbench(wb); err != nil {
		if errors.Is(err, db.ErrWorkbenchNotFound) {
			return "", "", ErrNotOrchestratorChat
		}
		return "", "", fmt.Errorf("reading workbench %d: %w", wb, err)
	}
	rows, err := history(ctx, d, conv, turnID)
	if err != nil {
		return "", "", fmt.Errorf("reading the console chat: %w", err)
	}
	brief, err := Brief(ctx, d, live, wb)
	if err != nil {
		return "", "", fmt.Errorf("reading the project's state: %w", err)
	}
	prompt = "The project now:\n" + Fence("state brief", brief) + "\n\n" + chat.BuildEmbeddedReplayRunes(rows, text, retry, false) + text
	return SystemPrompt(withTools), prompt, nil
}

// history reads conv's messages but the running turn's, oldest first, in one
// read-only transaction. An owner row is read only when a turn key names it
// (a composed turn wrote it): any other owner row is never replayed as the
// owner's words.
func history(ctx context.Context, d *db.DB, conv int64, turnID string) ([]chat.EmbeddedReplayRow, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	//nolint:gosec // G202: ChatMessageFileNamesSQL is a constant clause; the values are bound
	q, err := tx.QueryContext(ctx, `SELECT m.role, m.status, m.text, `+db.ChatMessageFileNamesSQL+` FROM chat_messages m
		WHERE m.conversation_id = ? AND m.turn_id != ? AND (m.role != 'user' OR m.id IN
			(SELECT owner_message_id FROM orchestrator_turns WHERE conversation_id = ?))
		ORDER BY m.created_at ASC, m.id ASC`, conv, turnID, conv)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	var rows []chat.EmbeddedReplayRow
	for q.Next() {
		var r chat.EmbeddedReplayRow
		if err := q.Scan(&r.Role, &r.Status, &r.Text, &r.Files); err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	return rows, q.Err()
}
