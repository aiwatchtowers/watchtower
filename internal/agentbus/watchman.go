package agentbus

import (
	"context"
	"encoding/json"
	"fmt"

	"watchtower/internal/db"
	"watchtower/internal/sessionmsg/msgtext"
)

// A goal's Watchman chat on the bus (spec 2026-12-29-watchman-manager §1.4).
// It is no session: it reads by its own cursors (watchman_channel_cursors)
// and its posts carry from_watchman instead of a session id.

// goalChannelsSQL is the CTE chans(name, wb, id): bench and target:<id> of
// goal ?1 and of every target under it on the goal's board; none for a goal
// on no workbench. UNION ends a parent cycle.
const goalChannelsSQL = `WITH RECURSIVE down(id, wb) AS (
		SELECT id, project_id FROM targets WHERE id = ?1 AND project_id IS NOT NULL
		UNION
		SELECT t.id, t.project_id FROM targets t JOIN down ON t.parent_id = down.id AND t.project_id = down.wb),
	chans(name, wb, id) AS (
		SELECT '` + BenchChannel + `', wb, 0 FROM down WHERE id = ?1
		UNION ALL
		SELECT '` + targetPrefix + `' || id, wb, id FROM down)
	`

// goalUnreadSQL is the posts of those channels on workbench ?2 after goal
// ?1's cursor of each (none = 0: everything retained), Watchman's own left
// out as a session's own are for it. ?3 is the one channel to read, empty = all.
// CROSS JOIN keeps the channels outside: one index range per channel.
const goalUnreadSQL = `FROM chans c CROSS JOIN channel_posts p
		LEFT JOIN terminal_sessions s ON s.id = p.from_session_id AND s.` + db.NotDeletingSQL + `
	WHERE c.wb = ?2 AND (?3 = '' OR c.name = ?3)
	  AND p.workbench_id = c.wb AND p.channel = c.name AND p.from_watchman = 0
	  AND p.id > COALESCE((SELECT k.last_id FROM watchman_channel_cursors k
	                       WHERE k.goal_target_id = ?1 AND k.channel = c.name), 0)`

// GoalChannels are the channels a goal's Watchman reads: bench, the goal's
// target and every target under it. None when the goal is gone or on no
// workbench.
func GoalChannels(ctx context.Context, q db.Querier, goalTargetID int64) ([]Channel, error) {
	rows, err := q.QueryContext(ctx, goalChannelsSQL+`SELECT name FROM chans ORDER BY id != 0, id != ?1, id`, goalTargetID)
	if err != nil {
		return nil, fmt.Errorf("listing the channels of goal %d: %w", goalTargetID, err)
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		if err := rows.Scan(&c.Name); err != nil {
			return nil, fmt.Errorf("listing the channels of goal %d: %w", goalTargetID, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the channels of goal %d: %w", goalTargetID, err)
	}
	return out, nil
}

// UnreadForGoal counts the posts ReadForGoal has left to return. It moves no
// cursor.
func UnreadForGoal(ctx context.Context, q db.Querier, workbenchID, goalTargetID int64) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, goalChannelsSQL+`SELECT COUNT(*) `+goalUnreadSQL, goalTargetID, workbenchID, "").Scan(&n); err != nil {
		return 0, fmt.Errorf("counting the unread posts of goal %d: %w", goalTargetID, err)
	}
	return n, nil
}

// ReadForGoal returns the oldest unread posts of the goal's channels (or of
// only, which must be one of them: any other gives none) and moves the goal's
// own cursor of each channel to the last post returned; a session's cursor
// never moves. The read and the move are one write transaction, so a failure
// leaves every post unread, two readers never get the same post, and a
// workbench merge's rewind falls before or after both. limit is 1..MaxLimit
// (DefaultLimit when 0); More says unread posts remain.
func ReadForGoal(ctx context.Context, d *db.DB, workbenchID, goalTargetID int64, only *Channel, limit int) (ReadResult, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	name := ""
	if only != nil {
		name = only.Name
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return ReadResult{}, fmt.Errorf("starting the read of goal %d: %w", goalTargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, goalChannelsSQL+`SELECT `+postColumns+` `+goalUnreadSQL+` ORDER BY p.id LIMIT ?4`,
		goalTargetID, workbenchID, name, limit+1)
	if err != nil {
		return ReadResult{}, fmt.Errorf("reading the channels of goal %d: %w", goalTargetID, err)
	}
	posts, err := scanPosts(rows)
	if err != nil {
		return ReadResult{}, fmt.Errorf("reading the channels of goal %d: %w", goalTargetID, err)
	}
	out := ReadResult{Posts: posts}
	if len(posts) > limit {
		out.Posts, out.More = posts[:limit], true
	}
	if len(out.Posts) == 0 {
		return out, nil
	}
	last := map[string]int64{} // the posts are oldest first
	for _, p := range out.Posts {
		last[p.Channel] = p.ID
	}
	moves, err := json.Marshal(last)
	if err != nil {
		return ReadResult{}, fmt.Errorf("encoding the cursors of goal %d: %w", goalTargetID, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_channel_cursors (goal_target_id, channel, last_id)
		SELECT ?1, key, value FROM json_each(?2) WHERE true
		ON CONFLICT(goal_target_id, channel) DO UPDATE SET last_id = excluded.last_id`, goalTargetID, string(moves)); err != nil {
		return ReadResult{}, fmt.Errorf("moving the cursors of goal %d: %w", goalTargetID, err)
	}
	if err := tx.Commit(); err != nil {
		return ReadResult{}, fmt.Errorf("moving the cursors of goal %d: %w", goalTargetID, err)
	}
	return out, nil
}

// PostFromWatchman stores text as a goal's Watchman's post on channel ch of
// the workbench and returns its id. The text is cleaned as Post cleans it.
// One INSERT: a turn that dies after it leaves the post, one that dies before
// it leaves nothing. The caller checks that ch is its goal's.
func PostFromWatchman(ctx context.Context, d *db.DB, workbenchID int64, ch Channel, text string) (int64, error) {
	body, err := msgtext.Clean(text)
	if err != nil {
		return 0, err //nolint:wrapcheck // a refusal the caller shows as is
	}
	res, err := d.ExecContext(ctx, `INSERT INTO channel_posts (workbench_id, channel, from_session_id, from_watchman, text, created_at)
		VALUES (?, ?, NULL, 1, ?, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))`, workbenchID, ch.Name, body)
	if err != nil {
		return 0, fmt.Errorf("storing Watchman's channel post: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("reading the channel post id: %w", err)
	}
	return id, nil
}
