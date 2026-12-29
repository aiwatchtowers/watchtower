package watchmangoal

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"watchtower/internal/db"
)

// maxChatLines is how many of the newest queued lines a turn reads.
const maxChatLines = 10

// lineData is one line the chat queued for a session and where it is now. It
// never carries the line's text: a local model may have written it from raw
// text kept on this Mac (latestProposals).
type lineData struct {
	MessageID int64  `json:"message_id"`
	SessionID int64  `json:"session_id"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	// Hold is what holds a waiting line now.
	Hold string `json:"hold,omitempty"`
	// HeldBy is every hold the chat was told of, oldest first; the last one
	// need not be the one now, as each kind is told once.
	HeldBy      []string `json:"held_by,omitempty"`
	CreatedAt   string   `json:"created_at"`
	DeliveredAt string   `json:"delivered_at,omitempty"`
	// LeftPromptAt is when a typed line left the session's input: sent by the
	// owner, cleared, or gone with the run.
	LeftPromptAt string `json:"left_input_at,omitempty"`
}

// latestLines are the newest maxChatLines lines queued for goal target,
// oldest first; lines older than conv are an earlier goal's. HeldBy is
// read from the keys of the deliverer's notes in conv.
func latestLines(ctx context.Context, tx *sql.Tx, conv, target int64) ([]lineData, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, COALESCE(s.to_session_id, 0), s.state, s.reason, s.hold_reason, s.created_at, COALESCE(s.delivered_at, ''),
			COALESCE(s.prompt_cleared_at, ''),
			COALESCE((SELECT group_concat(m.client_key, ' ' ORDER BY m.id) FROM chat_messages m WHERE m.conversation_id = c.id
				AND m.client_key >= ?2 || s.id || ':held:' AND m.client_key < ?2 || s.id || ':held;'), '')
		FROM session_messages s JOIN chat_conversations c ON c.id = ?1
		WHERE s.goal_target_id = ?3 AND CAST(strftime('%s', s.created_at) AS INTEGER) + 1 > c.created_at
		ORDER BY s.id DESC LIMIT ?4`,
		conv, db.WatchmanLineChatKeyPrefix, target, maxChatLines)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []lineData{}
	for rows.Next() {
		var l lineData
		var held string
		if err := rows.Scan(&l.MessageID, &l.SessionID, &l.State, &l.Reason, &l.Hold, &l.CreatedAt, &l.DeliveredAt, &l.LeftPromptAt, &held); err != nil {
			return nil, err
		}
		for _, key := range strings.Fields(held) {
			l.HeldBy = append(l.HeldBy, key[strings.LastIndex(key, ":")+1:])
		}
		out = append(out, l)
	}
	slices.Reverse(out)
	return out, rows.Err()
}
