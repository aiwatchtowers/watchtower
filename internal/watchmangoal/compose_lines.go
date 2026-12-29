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
	MessageID   int64  `json:"message_id"`
	SessionID   int64  `json:"session_id"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	WaitingFor  string `json:"waiting_for,omitempty"`
	CreatedAt   string `json:"created_at"`
	DeliveredAt string `json:"delivered_at,omitempty"`
}

// latestLines are the newest maxChatLines lines queued for goal target,
// oldest first. WaitingFor is the hold the deliverer's note in conv names.
func latestLines(ctx context.Context, tx *sql.Tx, conv, target int64) ([]lineData, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, COALESCE(s.to_session_id, 0), s.state, s.reason, s.created_at, COALESCE(s.delivered_at, ''),
			COALESCE((SELECT m.client_key FROM chat_messages m WHERE m.conversation_id = ?1
				AND m.client_key LIKE ?2 || s.id || ':held:%'), '')
		FROM session_messages s WHERE s.goal_target_id = ?3 ORDER BY s.id DESC LIMIT ?4`,
		conv, db.WatchmanChatKeyPrefix+"line:", target, maxChatLines)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []lineData{}
	for rows.Next() {
		var l lineData
		var held string
		if err := rows.Scan(&l.MessageID, &l.SessionID, &l.State, &l.Reason, &l.CreatedAt, &l.DeliveredAt, &held); err != nil {
			return nil, err
		}
		if l.State == "queued" && held != "" {
			l.WaitingFor = held[strings.LastIndex(held, ":")+1:]
		}
		out = append(out, l)
	}
	slices.Reverse(out)
	return out, rows.Err()
}
