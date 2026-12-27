package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ChatTurn is one message of a Desktop assistant conversation, projected for
// the Go side (the next-step prompt builder). Role is verbatim from
// chat_messages.role — 'user', 'assistant' or 'system'; system turns carry the
// "Action applied: ..." lines the Desktop writes after an approved action and
// are the highest-signal record of what was actually done.
type ChatTurn struct {
	ID        int64  // chat_messages.id
	Role      string // user | assistant | system
	Text      string // verbatim message text
	CreatedAt int64  // created_at truncated to whole unix seconds
}

// ListRecentChatTurns returns up to limit most recent messages across every
// conversation of one (context_type, context_id) pair — e.g. ("target", "42") —
// ordered oldest-first (newest LAST), so the caller can render them as a
// chronological excerpt. A context may own several conversations (the assistant
// tabs), and they are read together.
//
// The chat tables are goose-owned since migration 00076, so they always exist
// after Open; ChatTablesPresent stays as a cheap guard for a handle opened on a
// pre-00076 file. A non-positive limit is a clean empty read.
func (db *DB) ListRecentChatTurns(contextType, contextID string, limit int) ([]ChatTurn, error) {
	if contextType == "" || contextID == "" || limit <= 0 {
		return nil, nil
	}
	present, err := db.ChatTablesPresent()
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}

	tx, local, err := db.beginCloudChatRead()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // read only
	// Newest first so LIMIT keeps the RECENT tail, then reversed below. Only
	// the active branch counts (spec §2.2): an edited or regenerated message's
	// abandoned sibling never reaches the next-step prompt.
	rows, err := tx.Query(activeBranchCTE+`SELECT m.id, m.role, m.text, CAST(m.created_at AS INTEGER)
		FROM chat_messages m
		JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE c.context_type = ? AND c.context_id = ? AND `+ChatNotLiveSlack+` AND `+onActiveBranch+` AND `+notLocalTurn+`
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT ?`, contextType, contextID, local, limit)
	if err != nil {
		return nil, fmt.Errorf("listing recent chat turns for %s/%s: %w", contextType, contextID, err)
	}
	defer rows.Close()

	var newestFirst []ChatTurn
	for rows.Next() {
		var t ChatTurn
		if err := rows.Scan(&t.ID, &t.Role, &t.Text, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning chat turn: %w", err)
		}
		newestFirst = append(newestFirst, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]ChatTurn, 0, len(newestFirst))
	for i := len(newestFirst) - 1; i >= 0; i-- {
		out = append(out, newestFirst[i])
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// ChatOwnerTurn is one owner message of an AI chat, for the instruction miner.
type ChatOwnerTurn struct {
	ConversationID int64
	Text           string
	At             time.Time
}

// ListOwnerChatTurnsSince returns the owner's turns (role='user') on the
// active branch of every conversation with created_at (REAL unix seconds) at
// or after since, oldest first. A row Watchman wrote (NotWatchmanNoteSQL: a
// check-in's trigger stands for the schedule, #3048) is no owner's words and
// is left out. The Swift-owned chat tables may be absent on a
// CLI-only install: that reads (nil, nil).
func (db *DB) ListOwnerChatTurnsSince(since time.Time) ([]ChatOwnerTurn, error) {
	present, err := db.ChatTablesPresent()
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	tx, local, err := db.beginCloudChatRead()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // read only
	rows, err := tx.Query(activeBranchCTE+`SELECT m.conversation_id, m.text, m.created_at
		FROM chat_messages m
		JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE m.role = 'user' AND m.created_at >= ? AND `+ChatNotLiveSlack+` AND `+NotWatchmanNoteSQL+` AND `+onActiveBranch+` AND `+notLocalTurn+`
		ORDER BY m.created_at, m.id`, float64(since.Unix()), local)
	if err != nil {
		return nil, fmt.Errorf("listing owner chat turns since: %w", err)
	}
	defer rows.Close()
	var out []ChatOwnerTurn
	for rows.Next() {
		var t ChatOwnerTurn
		var at float64
		if err := rows.Scan(&t.ConversationID, &t.Text, &at); err != nil {
			return nil, fmt.Errorf("scanning owner chat turn: %w", err)
		}
		t.At = time.Unix(int64(at), 0).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

// ChatNotLiveSlack is the SQL predicate, over messages m and conversations c,
// that keeps a message unless it belongs to or follows the first turn that used
// the Live Slack connector (chat_conversations.live_slack_since = that turn's
// chat_messages.id, NULL = never; LIVE-01). Every reader that feeds a store that
// makes chat text lasting applies it.
const ChatNotLiveSlack = `(c.live_slack_since IS NULL OR m.id < c.live_slack_since)`

// ChatMessageFileNamesSQL is the names of message m's files, joined by ", "
// in the order they were attached ("" for none): an embedded chat's replay
// shows an owner message of files only by them (#3014 B5). Only an owner row
// with blank text reads them (every other row is "" without the subquery);
// the lookup goes through idx_chat_attachments_conversation, the files of
// m's own conversation.
const ChatMessageFileNamesSQL = `CASE WHEN m.role = 'user' AND TRIM(m.text, ' '||char(9, 10, 13)) = ''
		THEN COALESCE((SELECT group_concat(a.name, ', ' ORDER BY a.id) FROM chat_attachments a
		WHERE a.conversation_id = m.conversation_id AND a.message_id = m.id), '') ELSE '' END`

// activeBranchCTE yields active_path(id, parent_id): every message on its
// conversation's active branch (root → active_leaf_message_id). Paired with
// onActiveBranch. The p.id < a.id guard makes a malformed parent cycle
// terminate instead of recursing forever (a parent always predates its child).
const activeBranchCTE = activeBranchLeaf + activeBranchWalk

// conversationBranchCTE is activeBranchCTE for one conversation, its
// argument: a read of one chat does not walk every other.
const conversationBranchCTE = activeBranchLeaf + ` AND c.id = ?` + activeBranchWalk

const (
	activeBranchLeaf = `WITH RECURSIVE active_path(id, parent_id) AS (
	SELECT m.id, m.parent_id FROM chat_messages m
	JOIN chat_conversations c ON c.id = m.conversation_id AND c.active_leaf_message_id = m.id`
	activeBranchWalk = `
	UNION ALL
	SELECT p.id, p.parent_id FROM chat_messages p
	JOIN active_path a ON p.id = a.parent_id AND p.id < a.id
)
`
)

// onActiveBranch filters messages m of conversation c to the active branch. A
// conversation without an active leaf — every Discuss chat and every legacy
// row — keeps all its messages (linear), as does one whose leaf row is gone.
const onActiveBranch = `(c.active_leaf_message_id IS NULL
	OR NOT EXISTS (SELECT 1 FROM chat_messages leaf
		WHERE leaf.id = c.active_leaf_message_id AND leaf.conversation_id = c.id)
	OR m.id IN (SELECT id FROM active_path))`

// ChatMessage is one chat_messages row, as the chat engine reads it.
type ChatMessage struct {
	ID, ConversationID         int64
	ParentID                   sql.NullInt64
	Role, Text, TurnID, Status string
	Provider, Model, ErrorCode string
	CreatedAt                  float64
}

const chatMessageColumns = `m.id, m.conversation_id, m.parent_id, m.role, m.text, m.turn_id, m.status,
	COALESCE(m.provider, ''), COALESCE(m.model, ''), COALESCE(m.error_code, ''), m.created_at`

func scanChatMessages(rows *sql.Rows) ([]ChatMessage, error) {
	defer rows.Close()
	var out []ChatMessage
	for rows.Next() {
		var m ChatMessage
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.ParentID, &m.Role, &m.Text, &m.TurnID, &m.Status,
			&m.Provider, &m.Model, &m.ErrorCode, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning chat message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// watchmanChatPath is a Watchman chat's effective path (ChatPathTx), its
// bounds and its rows read in one read-only transaction, so a link that
// chains the unlinked tail between the two reads cannot drop the tail.
func (db *DB) watchmanChatPath(conv int64) ([]ChatMessage, error) {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the path of conversation %d: %w", conv, err)
	}
	defer func() { _ = tx.Rollback() }()
	p, err := ChatPathTx(ctx, tx, conv, 0)
	if err != nil {
		return nil, err
	}
	on, args := p.OnPathSQL()
	// #nosec G202 -- chatMessageColumns and on are constant SQL; every value is an argument.
	rows, err := tx.QueryContext(ctx, `SELECT `+chatMessageColumns+` FROM chat_messages m
		WHERE m.conversation_id = ? AND `+on+` ORDER BY m.id`, append([]any{conv}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("reading the path of conversation %d: %w", conv, err)
	}
	return scanChatMessages(rows)
}

// ActiveChatPath returns the conversation's visible thread, root first: the
// parent chain of active_leaf_message_id. When the leaf is NULL (a legacy or
// Discuss conversation) or points at a deleted row, it falls back to every
// message in id order. A Watchman chat (ChatBranches) reads its effective
// path (ChatPathTx), the rows its replays read. An unknown conversation is
// (nil, nil).
func (db *DB) ActiveChatPath(conversationID int64) ([]ChatMessage, error) {
	var leaf sql.NullInt64
	var contextType sql.NullString
	err := db.QueryRow(`SELECT active_leaf_message_id, context_type FROM chat_conversations WHERE id = ?`,
		conversationID).Scan(&leaf, &contextType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading active leaf of conversation %d: %w", conversationID, err)
	}
	if ChatBranches(contextType.String) {
		return db.watchmanChatPath(conversationID)
	}
	if leaf.Valid {
		out, err := db.ChatPathFrom(conversationID, leaf.Int64)
		if err != nil || len(out) > 0 {
			return out, err
		}
	}
	rows, err := db.Query(`SELECT `+chatMessageColumns+` FROM chat_messages m
		WHERE m.conversation_id = ? ORDER BY m.id`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("reading messages of conversation %d: %w", conversationID, err)
	}
	return scanChatMessages(rows)
}

// ChatConversation is the part of a chat_conversations row the Go side reads.
type ChatConversation struct {
	ID                                                                     int64
	Title, TitleSource, SessionID, ContextType, ContextID, Provider, Model string
	RoutingMode, ActualProvider, ActualModel, RoutingReason                string
	ProjectID                                                              sql.NullInt64
}

// GetChatConversation reads one conversation; (nil, nil) when absent.
func (db *DB) GetChatConversation(id int64) (*ChatConversation, error) {
	var c ChatConversation
	err := db.QueryRow(`SELECT id, title, title_source, COALESCE(session_id, ''), COALESCE(context_type, ''),
			COALESCE(context_id, ''), COALESCE(provider, ''), COALESCE(model, ''), project_id, routing_mode, actual_provider, actual_model, routing_reason
		FROM chat_conversations WHERE id = ?`, id).Scan(&c.ID, &c.Title, &c.TitleSource, &c.SessionID,
		&c.ContextType, &c.ContextID, &c.Provider, &c.Model, &c.ProjectID, &c.RoutingMode, &c.ActualProvider, &c.ActualModel, &c.RoutingReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading chat conversation %d: %w", id, err)
	}
	return &c, nil
}

// SetChatTitle writes a conversation title and its source. It never
// overwrites an owner-set title: when the stored title_source is 'user' it
// writes nothing and returns false. The Go side only ever writes 'ai'
// (`watchtower chat title`); Swift owns 'prefix' and 'user'.
func (db *DB) SetChatTitle(id int64, title, source string) (bool, error) {
	switch source {
	case "prefix", "ai", "user":
	default:
		return false, fmt.Errorf("invalid chat title source %q", source)
	}
	res, err := db.Exec(`UPDATE chat_conversations SET title = ?, title_source = ?
		WHERE id = ? AND title_source != 'user'`, title, source, id)
	if err != nil {
		return false, fmt.Errorf("setting title of conversation %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting title of conversation %d: %w", id, err)
	}
	return n > 0, nil
}

// ChatProjectSource is one pinned source of a chat project.
type ChatProjectSource struct{ Kind, Ref, Label string }

// ChatProjectFile is one stored chat file: a chat project's file, or one
// sent with a message (ChatMessageAttachments).
type ChatProjectFile struct {
	ID               int64
	Name, Mime, Path string
	Size             int64
}

// ChatProjectContext is what a chat session needs from a project: its
// instructions, pinned sources and files, split into text-like files (inlined
// into the prompt) and binaries (images/PDFs, attached to the first turn).
type ChatProjectContext struct {
	Name, Instructions string
	Sources            []ChatProjectSource
	TextFiles          []ChatProjectFile
	BinaryFiles        []ChatProjectFile
}

// isBinaryChatMime reports whether a project file travels as a content block
// (image or PDF) rather than as inlined text.
func isBinaryChatMime(mime string) bool {
	return strings.HasPrefix(mime, "image/") || mime == "application/pdf"
}

// GetChatProjectContext reads a project with its sources and files; (nil, nil)
// when the project does not exist.
func (db *DB) GetChatProjectContext(projectID int64) (*ChatProjectContext, error) {
	var pc ChatProjectContext
	err := db.QueryRow(`SELECT name, instructions FROM chat_projects WHERE id = ?`, projectID).
		Scan(&pc.Name, &pc.Instructions)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading chat project %d: %w", projectID, err)
	}
	if pc.Sources, err = db.ChatProjectSources(projectID); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT id, name, mime, path, size FROM chat_attachments
		WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("reading files of chat project %d: %w", projectID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var f ChatProjectFile
		if err := rows.Scan(&f.ID, &f.Name, &f.Mime, &f.Path, &f.Size); err != nil {
			return nil, fmt.Errorf("scanning chat project file: %w", err)
		}
		if isBinaryChatMime(f.Mime) {
			pc.BinaryFiles = append(pc.BinaryFiles, f)
		} else {
			pc.TextFiles = append(pc.TextFiles, f)
		}
	}
	return &pc, rows.Err()
}

// ChatProjectSources lists a chat project's pinned sources in pin order (none
// for a project that does not exist).
func (db *DB) ChatProjectSources(projectID int64) ([]ChatProjectSource, error) {
	rows, err := db.Query(`SELECT kind, ref, label FROM chat_project_sources WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("reading sources of chat project %d: %w", projectID, err)
	}
	defer rows.Close()
	var out []ChatProjectSource
	for rows.Next() {
		var s ChatProjectSource
		if err := rows.Scan(&s.Kind, &s.Ref, &s.Label); err != nil {
			return nil, fmt.Errorf("scanning chat project source: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ChatMessageAttachments returns the files sent with each of messageIDs, in
// the order they were added (the replay re-reads earlier turns' text files:
// a stateless provider sees none of them otherwise). The rows carry the same
// fields as a project's files.
func (db *DB) ChatMessageAttachments(messageIDs []int64) (map[int64][]ChatProjectFile, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	ph := make([]string, len(messageIDs))
	args := make([]any, len(messageIDs))
	for i, id := range messageIDs {
		ph[i] = "?"
		args[i] = id
	}
	rows, err := db.Query(`SELECT message_id, id, name, mime, path, size FROM chat_attachments
		WHERE message_id IN (`+strings.Join(ph, ",")+`) ORDER BY message_id, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading chat message attachments: %w", err)
	}
	defer rows.Close()
	out := map[int64][]ChatProjectFile{}
	for rows.Next() {
		var msgID int64
		var f ChatProjectFile
		if err := rows.Scan(&msgID, &f.ID, &f.Name, &f.Mime, &f.Path, &f.Size); err != nil {
			return nil, fmt.Errorf("scanning chat message attachment: %w", err)
		}
		out[msgID] = append(out[msgID], f)
	}
	return out, rows.Err()
}

// ChatStepSummaries returns, per assistant message, one line per tool step in
// seq order — "name: summary", or "name (failed): summary" — for the replay
// transcript (tool steps are replayed as one-line summaries, never in full).
func (db *DB) ChatStepSummaries(messageIDs []int64) (map[int64][]string, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	ph := make([]string, len(messageIDs))
	args := make([]any, len(messageIDs))
	for i, id := range messageIDs {
		ph[i] = "?"
		args[i] = id
	}
	rows, err := db.Query(`SELECT message_id, name, ok, summary FROM chat_turn_steps
		WHERE message_id IN (`+strings.Join(ph, ",")+`) ORDER BY message_id, seq`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading chat turn steps: %w", err)
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var (
			msgID         int64
			name, summary string
			ok            sql.NullInt64
		)
		if err := rows.Scan(&msgID, &name, &ok, &summary); err != nil {
			return nil, fmt.Errorf("scanning chat turn step: %w", err)
		}
		label := name
		if ok.Valid && ok.Int64 == 0 {
			label += " (failed)"
		}
		if summary != "" {
			label += ": " + summary
		}
		out[msgID] = append(out[msgID], label)
	}
	return out, rows.Err()
}

// LiveSlackOwnerLineOK reports whether line may be stored from message
// messageID of conversation conversationID. A conversation that never used the
// Live Slack connector passes any line. In a marked one (LIVE-01) the line must
// appear verbatim (whitespace runs collapsed, as ParseRemember does) in the stored text of the owner's own message (role 'user'),
// so nothing a Live answer said can reach the remembered instructions.
func (db *DB) LiveSlackOwnerLineOK(conversationID, messageID int64, line string) (bool, error) {
	var since sql.NullInt64
	err := db.QueryRow(`SELECT live_slack_since FROM chat_conversations WHERE id = ?`, conversationID).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading live slack mark of conversation %d: %w", conversationID, err)
	}
	if !since.Valid {
		return true, nil
	}
	var text string
	err = db.QueryRow(`SELECT text FROM chat_messages WHERE id = ? AND conversation_id = ? AND role = 'user'`,
		messageID, conversationID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading owner message %d: %w", messageID, err)
	}
	// ParseRemember collapses whitespace runs, so the stored text is compared the same way.
	return strings.Contains(strings.Join(strings.Fields(text), " "), line), nil
}
