package inboxtune

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
)

// ErrNotATuneChat says the conversation is gone, or it is not an Inbox Tune
// chat (context_type other than ContextType).
var ErrNotATuneChat = errors.New("this conversation is not an Inbox Tune chat")

// Compose builds one Tune turn's system prompt and prompt from the database
// (`ai query --persist --compose inbox_tuning`): the system prompt for the
// tool mode (`ai query --owner-instructions` appends the owner's chat
// instructions to it, as for every embedded chat); the prompt is the
// outcomes block, the turn block (the conversation's folder), the embedded
// replay of the earlier rows, then text — the turn's text, the new message
// on a send and the retried one on a Retry. ownerRow says whether this turn
// writes an owner row: the outcomes floor is the newest owner row before
// the turn's own, which on a Retry (no owner row) is the owner row before
// the retried one. The rows of turnID are left out wherever they are.
// A failed outcomes read is reported to logf (nil = none) and the turn
// goes on without the block. ErrNotATuneChat for any other conversation. It reads the conversation's
// own rows only, for its next answer (LIVE-01's ActiveChatPath reason).
func Compose(ctx context.Context, d *db.DB, conv int64, turnID, text string, ownerRow, withTools bool, logf func(string, ...any)) (system, prompt string, err error) {
	folder, rows, owners, err := tuneHistory(ctx, d, conv, turnID)
	if err != nil {
		return "", "", err
	}
	system = SystemPrompt(withTools)

	// The turn's own owner row is the newest one before it: owners[n-1] on
	// a send (its row is left out, written or not yet), owners[n-2] on a
	// Retry, whose turn's owner row is the newest.
	floorAt := len(owners) - 1
	if !ownerRow {
		floorAt--
	}
	var head []string
	if floorAt >= 0 {
		// A failed read sends the turn without the block, as the Mac's
		// outcomesBlock did; the conversation reads above stay required.
		outcomes, err := OutcomesBlock(ctx, d, conv, owners[floorAt])
		if err != nil && logf != nil {
			// Ids and the error class only (FILES-01).
			logf("ai query: conversation %d: the Tune outcomes were not read (%s); the turn goes without them",
				conv, diagnostics.ErrorClass(err.Error()))
		}
		if outcomes != "" {
			head = append(head, outcomes)
		}
	}
	head = append(head, TurnBlock(folder, withTools))
	// A Tune chat's history is isolated (tools.boundConversation refuses
	// the chat-history reads there): the omitted line stays bare (chat.md:468).
	replay := chat.BuildEmbeddedReplay(chat.WithoutLocalRows(conv, rows), text, false, false)
	return system, strings.Join(head, "\n\n") + "\n\n" + replay + text, nil
}

// tuneHistory reads, in one read-only transaction, the Tune conversation's
// folder (context_id), its rows in order without turnID's, and the
// created_at of each of those owner rows.
func tuneHistory(ctx context.Context, d *db.DB, conv int64, turnID string) (folder string, rows []chat.EmbeddedReplayRow, owners []float64, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", nil, nil, fmt.Errorf("reading the Tune chat: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	row := tx.QueryRowContext(ctx, `SELECT context_type, context_id FROM chat_conversations WHERE id = ?`, conv)
	if folder, err = tuneFolder(row); err != nil {
		return "", nil, nil, err
	}
	q, err := tx.QueryContext(ctx, `SELECT role, status, text, created_at, COALESCE(provider, '') FROM chat_messages
		WHERE conversation_id = ? AND turn_id != ? ORDER BY created_at ASC, id ASC`, conv, turnID)
	if err != nil {
		return "", nil, nil, fmt.Errorf("reading the Tune chat's messages: %w", err)
	}
	defer q.Close()
	for q.Next() {
		var r chat.EmbeddedReplayRow
		var createdAt float64
		if err := q.Scan(&r.Role, &r.Status, &r.Text, &createdAt, &r.Provider); err != nil {
			return "", nil, nil, fmt.Errorf("reading the Tune chat's messages: %w", err)
		}
		rows = append(rows, r)
		if r.Role == "user" {
			owners = append(owners, createdAt)
		}
	}
	if err := q.Err(); err != nil {
		return "", nil, nil, fmt.Errorf("reading the Tune chat's messages: %w", err)
	}
	return folder, rows, owners, nil
}

// Folder is a Tune conversation's folder (its context_id), or
// ErrNotATuneChat. It reads the conversation's context only.
func Folder(ctx context.Context, d *db.DB, conv int64) (string, error) {
	return tuneFolder(d.QueryRowContext(ctx, `SELECT context_type, context_id FROM chat_conversations WHERE id = ?`, conv))
}

func tuneFolder(row *sql.Row) (string, error) {
	var contextType, contextID sql.NullString
	err := row.Scan(&contextType, &contextID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && contextType.String != ContextType) {
		return "", ErrNotATuneChat
	}
	if err != nil {
		return "", fmt.Errorf("reading the Tune chat: %w", err)
	}
	return contextID.String, nil
}
