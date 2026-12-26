package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// An artifact's versions are numbered over the whole conversation, whatever
// branch made them. Its current version is the highest one whose message is
// on the visible branch (conversationBranchCTE); an owner's version carries
// the message of the version it was made from. The Desktop reads the same
// rule; both sides run testdata/current_artifacts_cases.json.

// ChatQuerier reads on a *DB or inside a caller's *sql.Tx.
type ChatQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ChatArtifactHead is an artifact version without its content.
type ChatArtifactHead struct {
	ID, MessageID    int64
	Key, Kind, Title string
	Version          int
	Edited           bool
	EditPassages     *int // nil = not made by artifact_edit
	CreatedAt        float64
}

// ChatArtifact is an artifact version with its content.
type ChatArtifact struct {
	ChatArtifactHead
	Content, MetaJSON string
	EditRequest       *string // sha256 of the last edit's arguments, nil = not made by artifact_edit
}

func (h *ChatArtifactHead) fields() []any {
	return []any{&h.ID, &h.MessageID, &h.Key, &h.Kind, &h.Title, &h.Version, &h.Edited, &h.EditPassages, &h.CreatedAt}
}

const chatArtifactHeadColumns = `a.id, a.message_id, a.artifact_key, a.kind, a.title, a.version, a.edited, a.edit_passages, a.created_at`

// visibleArtifacts is the versions a of one conversation on its visible
// branch. After conversationBranchCTE; its argument is the conversation.
const visibleArtifacts = `FROM chat_artifacts a
	JOIN chat_conversations c ON c.id = a.conversation_id
	JOIN chat_messages m ON m.id = a.message_id
	WHERE a.conversation_id = ? AND ` + onActiveBranch

// CurrentChatArtifacts is the current version of each artifact of conv,
// newest first; a key with no version on the visible branch is left out.
func CurrentChatArtifacts(ctx context.Context, q ChatQuerier, conv int64) ([]ChatArtifactHead, error) {
	rows, err := q.QueryContext(ctx, conversationBranchCTE+`SELECT `+chatArtifactHeadColumns+` FROM chat_artifacts a
		WHERE a.id IN (SELECT id FROM (
			SELECT a.id, ROW_NUMBER() OVER (PARTITION BY a.artifact_key ORDER BY a.version DESC) AS place `+visibleArtifacts+`
		) WHERE place = 1)
		ORDER BY a.created_at DESC, a.id`, conv, conv)
	if err != nil {
		return nil, fmt.Errorf("reading current chat artifacts: %w", err)
	}
	defer rows.Close()
	out := []ChatArtifactHead{}
	for rows.Next() {
		var h ChatArtifactHead
		if err := rows.Scan(h.fields()...); err != nil {
			return nil, fmt.Errorf("scanning chat artifact: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading current chat artifacts: %w", err)
	}
	return out, nil
}

// CurrentChatArtifact is the current version of key in conv, nil when the
// visible branch has none.
func CurrentChatArtifact(ctx context.Context, q ChatQuerier, conv int64, key string) (*ChatArtifact, error) {
	var a ChatArtifact
	err := q.QueryRowContext(ctx, conversationBranchCTE+`SELECT `+chatArtifactHeadColumns+`, a.content, a.meta_json, a.edit_request `+
		visibleArtifacts+` AND a.artifact_key = ? ORDER BY a.version DESC LIMIT 1`, conv, conv, key).
		Scan(append(a.fields(), &a.Content, &a.MetaJSON, &a.EditRequest)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the current chat artifact: %w", err)
	}
	return &a, nil
}

// CanReplaceChatArtifact reports whether the answer answerID may overwrite
// version a instead of adding one: a is the highest version of its key in
// the whole conversation, that answer made it, the owner did not edit it,
// and neither a comment nor the knowledge base names it. It judges the stored
// row a.ID, so a write that relies on it runs both in one transaction.
func CanReplaceChatArtifact(ctx context.Context, q ChatQuerier, a *ChatArtifact, answerID int64) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_artifacts a
		WHERE a.id = ? AND a.message_id = ? AND a.edited = 0
		AND NOT EXISTS (SELECT 1 FROM chat_artifacts b
			WHERE b.conversation_id = a.conversation_id AND b.artifact_key = a.artifact_key AND b.version > a.version)
		AND NOT EXISTS (SELECT 1 FROM chat_artifact_comments n
			WHERE n.conversation_id = a.conversation_id AND n.artifact_key = a.artifact_key AND n.artifact_version = a.version)
		AND NOT EXISTS (SELECT 1 FROM chat_knowledge_artifacts k
			WHERE k.conversation_id = a.conversation_id AND k.artifact_key = a.artifact_key AND k.version = a.version))`,
		a.ID, answerID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("checking whether chat artifact %d can be replaced: %w", a.ID, err)
	}
	return ok, nil
}

// MessageOnVisibleBranch reports whether message messageID of conv is on its
// visible branch; false for another conversation's message or a gone one.
func MessageOnVisibleBranch(ctx context.Context, q ChatQuerier, conv, messageID int64) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, conversationBranchCTE+`SELECT EXISTS (SELECT 1 FROM chat_messages m
		JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE c.id = ? AND m.id = ? AND `+onActiveBranch+`)`, conv, conv, messageID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("checking the branch of chat message %d: %w", messageID, err)
	}
	return ok, nil
}

// ChatAnswer is what artifact_edit must know of the answer it edits for; no
// message text.
type ChatAnswer struct {
	ContextType string // "" = a main chat
	LiveSlack   bool   // the chat used the Live Slack connector (LIVE-01)
	MessageID   int64  // the turn's answer, 0 = none
	Running     bool   // the turn holds the conversation's lease
}

// ReadChatAnswer reads the answer of turn in conv, nil when the conversation
// is gone. The lease says whether it runs, not the message's status: a
// stopped answer is partial too.
func ReadChatAnswer(ctx context.Context, q ChatQuerier, conv int64, turn string) (*ChatAnswer, error) {
	var a ChatAnswer
	err := q.QueryRowContext(ctx, `SELECT COALESCE(c.context_type, ''), c.live_slack_since IS NOT NULL,
			COALESCE((SELECT MAX(m.id) FROM chat_messages m
				WHERE m.conversation_id = c.id AND m.role = 'assistant' AND m.turn_id = ?1 AND ?1 != ''), 0),
			EXISTS (SELECT 1 FROM chat_turn_leases l WHERE l.conversation_id = c.id AND l.turn_id = ?1 AND ?1 != '')
		FROM chat_conversations c WHERE c.id = ?2`, turn, conv).
		Scan(&a.ContextType, &a.LiveSlack, &a.MessageID, &a.Running)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the answer of chat %d: %w", conv, err)
	}
	return &a, nil
}

// StrandedArtifactEditAge is how long an unfinished artifact_edit row keeps
// its arguments: no edit runs that long, so its process is gone.
const StrandedArtifactEditAge = 10 * time.Minute

// ScrubStrandedArtifactEdits empties the reason and reduces the arguments of artifact_edit rows left
// approved or executing for StrandedArtifactEditAge to what the trigger
// agent_actions_artifact_edit_settled keeps of a settled row, and returns how
// many. No status changes: an executing row is still reclaimed only by
// `actions apply <id> --force` (AGENT-05). It races only with an edit that
// comes back after that long: the edit runs on the arguments it already
// read, and its end reduces the row to the same three fields. Only a chat's
// rows (conversation_id set): the hand-back journal never ships those, so
// this runs on a host without the writer lease.
func (db *DB) ScrubStrandedArtifactEdits(now time.Time) (int64, error) {
	// CASE, not AND: SQLite may read the JSON functions of an AND first, and
	// they fail the statement on text that is not JSON.
	rows, err := db.Query(`UPDATE agent_actions SET reason = '', args_json = json_object(
			'key', json_extract(args_json, '$.key'),
			'base_version', json_extract(args_json, '$.base_version'),
			'edit_count', max(COALESCE(json_array_length(args_json, '$.edits'), json_extract(args_json, '$.edit_count'), 0), 1))
		WHERE tool = 'artifact_edit' AND conversation_id != 0 AND status IN ('approved','executing')
		AND CASE WHEN decided_at != '' THEN decided_at ELSE created_at END <= ?
		AND CASE WHEN json_valid(args_json) THEN COALESCE(json_type(args_json, '$.edits'),
			json_type(args_json, '$.title'), json_type(args_json, '$.attributes')) IS NOT NULL ELSE 0 END
		RETURNING id`,
		now.Add(-StrandedArtifactEditAge).UTC().Format("2006-01-02T15:04:05Z"))
	if err != nil {
		return 0, fmt.Errorf("clearing stranded artifact edits: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, fmt.Errorf("clearing stranded artifact edits: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("clearing stranded artifact edits: %w", err)
	}
	// Once the statement is done, as every writer of agent_actions does: a
	// reader of the approval refreshes what it shows of the arguments.
	for _, id := range ids {
		db.approvalChanged(ActionRef(id))
	}
	return int64(len(ids)), nil
}
