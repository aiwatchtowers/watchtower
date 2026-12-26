package watchmangoal

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"watchtower/internal/db"
)

// LoadJournals reads "Journal for this session" of each of sessions: today's
// finished Watchman items the session raised itself, newest first, at most
// maxTimeline each. The progress timeline is shared by the sessions under one
// goal; a journal never holds another session's items, and a busier sibling
// cannot push a session's own out of its cap. A merge is the timeline's, not
// the journal's. A session without such items is absent from the map.
func LoadJournals(ctx context.Context, d *db.DB, sessions []int64, now time.Time) (map[int64][]TimelineEvent, error) {
	out := map[int64][]TimelineEvent{}
	if len(sessions) == 0 {
		return out, nil
	}
	ids, err := json.Marshal(sessions)
	if err != nil {
		return nil, err
	}
	start, end := today(now)
	rows, err := d.QueryContext(ctx, `SELECT session_id, id, happened, ev_kind, ev_question, choice, outcome FROM (
		SELECT session_id, id, COALESCE(decided_at, created_at) AS happened,
			CASE WHEN kind = 'guard' THEN 'guard' ELSE 'watchman' END AS ev_kind, COALESCE(NULLIF(question, ''), kind) AS ev_question,
			`+db.WatchmanShownChoiceSQL+` AS choice, outcome,
			ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY COALESCE(decided_at, created_at) DESC, id DESC) AS n
		FROM watchman_items
		WHERE session_id IN (SELECT value FROM json_each(?1)) AND state = 'done' AND (kind = 'guard' OR outcome <> 'merged')
			AND substr(COALESCE(decided_at, created_at), 1, 19) >= ?2 AND substr(COALESCE(decided_at, created_at), 1, 19) < ?3)
		WHERE n <= ?4 ORDER BY session_id, happened DESC, id DESC`,
		string(ids), start.UTC().Format(dayStamp), end.UTC().Format(dayStamp), maxTimeline)
	if err != nil {
		return nil, fmt.Errorf("reading the journals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var session, id int64
		var at, question, choice, outcome string
		var ev TimelineEvent
		if err := rows.Scan(&session, &id, &at, &ev.Kind, &question, &choice, &outcome); err != nil {
			return nil, fmt.Errorf("reading the journals: %w", err)
		}
		if ev.At, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("reading the journals: item %d: %w", id, err)
		}
		itemEvent(&ev, id, question, choice, outcome)
		out[session] = append(out[session], ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the journals: %w", err)
	}
	return out, nil
}
