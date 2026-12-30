package watchmangoal

import (
	"context"
	"time"

	"watchtower/internal/db"
)

// failedLineShown is how long a line that did not go in stays on its task or its
// goal.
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

// linesSQL are the lines of goal ?1's own chat to the tasks' sessions, closed
// ones too, that wait, or failed since ?3 with no later one that arrived;
// oldest first. Another goal's lines do not count: a session that moved here
// brings none along, and a goal nested in the subtree shows its lines in its
// own progress. A row that failed before 00282 has no failed_at: the time it
// was queued stands for it.
const linesSQL = subtree + `SELECT t.target_id, m.id, m.to_session_id, m.state,
		CASE m.state WHEN 'failed' THEN m.reason ELSE m.hold_reason END, m.created_at
	FROM terminal_sessions t JOIN session_messages m ON m.to_session_id = t.id
	WHERE t.project_id = ?2 AND t.target_id IN (SELECT id FROM sub) AND t.` + db.NotDeletingSQL + ` AND m.goal_target_id = ?1
	  AND (m.state IN ('queued','delivering') OR (m.state = 'failed'
		AND CAST(strftime('%s', COALESCE(m.failed_at, m.created_at)) AS INTEGER) >= ?3
		AND NOT EXISTS (SELECT 1 FROM session_messages l WHERE l.to_session_id = m.to_session_id AND l.id > m.id
			AND l.goal_target_id = ?1 AND l.state = 'delivered' AND l.reason = '')))
	ORDER BY m.id`

// lines puts on each task, and on the progress for the target itself, the line
// to one of its sessions that waits longest, else the newest that failed.
func (s snapshot) lines(ctx context.Context, p *Progress) error {
	rows, err := s.tx.QueryContext(ctx, linesSQL, s.root, s.workbench, s.now.Add(-failedLineShown).Unix())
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
	p.RootLine = byTask[s.root]
	return rows.Err()
}
