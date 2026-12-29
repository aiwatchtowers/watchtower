package watchmangoal

import (
	"context"
	"time"

	"watchtower/internal/db"
)

// failedLineShown is how long a line that did not go in stays on its task.
const failedLineShown = 24 * time.Hour

// LineState is a line Watchman sent to an agent that did not arrive.
type LineState struct {
	MessageID int64 `json:"message_id"`
	SessionID int64 `json:"session_id"`
	// State is queued, delivering or failed.
	State string `json:"state"`
	// Reason is why it failed, or what holds it now: agent_busy,
	// needs_approval, prompt_has_text, …; "" = nothing known.
	Reason   string    `json:"reason,omitempty"`
	QueuedAt time.Time `json:"queued_at"`
}

// linesSQL are the lines of a goal chat to the tasks' sessions, closed ones
// too, that wait, or failed since ?3 with no later one that arrived; oldest
// first. A row keeps no time of its failure: the deliverer's note in the
// goal's chat has it (looked up by its unique key), else the time the line
// was queued stands for it.
const linesSQL = subtree + `SELECT t.target_id, m.id, m.to_session_id, m.state,
		CASE m.state WHEN 'failed' THEN m.reason ELSE m.hold_reason END, m.created_at
	FROM terminal_sessions t JOIN session_messages m ON m.to_session_id = t.id
	WHERE t.project_id = ?2 AND t.target_id IN (SELECT id FROM sub) AND t.` + db.NotDeletingSQL + ` AND m.goal_target_id IS NOT NULL
	  AND (m.state IN ('queued','delivering') OR (m.state = 'failed'
		AND COALESCE((SELECT MAX(n.created_at) FROM chat_conversations c JOIN chat_messages n ON n.conversation_id = c.id
				AND n.client_key = ?4 || m.id || ':failed'
			WHERE c.context_type = '` + db.WatchmanGoalContextType + `' AND c.context_id = CAST(m.goal_target_id AS TEXT)),
			CAST(strftime('%s', m.created_at) AS INTEGER)) >= ?3
		AND NOT EXISTS (SELECT 1 FROM session_messages l WHERE l.to_session_id = m.to_session_id AND l.id > m.id
			AND l.goal_target_id IS NOT NULL AND l.state = 'delivered' AND l.reason = '')))
	ORDER BY m.id`

// lines puts on each task the line to one of its sessions that waits longest,
// else the newest that failed.
func (s snapshot) lines(ctx context.Context, p *Progress) error {
	rows, err := s.tx.QueryContext(ctx, linesSQL, s.root, s.workbench, s.now.Add(-failedLineShown).Unix(), db.WatchmanLineChatKeyPrefix)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	byTask := map[int64]*LineState{}
	for rows.Next() {
		var task int64
		var l LineState
		var queued string
		if err := rows.Scan(&task, &l.MessageID, &l.SessionID, &l.State, &l.Reason, &queued); err != nil {
			return err
		}
		l.QueuedAt = parseStamp(queued)
		if was := byTask[task]; was == nil || was.State == db.SessionMessageFailed {
			byTask[task] = &l
		}
	}
	for i := range p.Items {
		p.Items[i].Line = byTask[p.Items[i].TargetID]
	}
	return rows.Err()
}
