package db

import (
	"context"
	"encoding/json"
	"fmt"
)

// One goal shows one Watchman view (spec
// 2026-12-31-watchman-sub-sessions-view-design.md, parts 1 and 2): which
// session of the goal shows it, and which sessions wait for the owner.
// testdata/watchman_umbrella_cases.json holds the cases of both rules; the
// Mac app's twins read it too.

// UmbrellaCandidate is a live session Watchman covers. GoalTarget is the
// target whose goal it shows (watchmangoal.ShownGoalTarget), 0 = no goal;
// TargetID its own target and ParentID its parent session, 0 = none; OwnRow
// says it has an arming row of its own.
type UmbrellaCandidate struct {
	SessionID, GoalTarget, TargetID, ParentID int64
	OwnRow                                    bool
}

// before is the order that picks a goal's umbrella. It never walks parents,
// so a loop of them does not matter.
func (c UmbrellaCandidate) before(o UmbrellaCandidate) bool {
	if c.OwnRow != o.OwnRow {
		return c.OwnRow
	}
	if on, other := c.TargetID == c.GoalTarget, o.TargetID == o.GoalTarget; on != other {
		return on
	}
	if top, other := c.ParentID == 0, o.ParentID == 0; top != other {
		return top
	}
	return c.SessionID < o.SessionID
}

// WatchmanUmbrellas maps each session of list (one workbench's) to its
// umbrella, the session that shows the Watchman view of the goal both show. An
// umbrella and a session with no goal are not in the map. The order of list
// does not matter.
func WatchmanUmbrellas(list []UmbrellaCandidate) map[int64]int64 {
	first := map[int64]UmbrellaCandidate{}
	for _, c := range list {
		if c.GoalTarget == 0 {
			continue
		}
		if f, ok := first[c.GoalTarget]; !ok || c.before(f) {
			first[c.GoalTarget] = c
		}
	}
	out := map[int64]int64{}
	for _, c := range list {
		if c.GoalTarget == 0 {
			continue
		}
		if umbrella := first[c.GoalTarget].SessionID; umbrella != c.SessionID {
			out[c.SessionID] = umbrella
		}
	}
	return out
}

// watchmanOwnerActedSQL is true for a watchman_items row (unaliased) whose ask,
// permission prompt or code review was closed by someone other than the twin:
// nothing of it is left for the owner. A park or a hand-back closes a question
// with the twin's own note and denies a prompt as 'watchman'; those still wait.
// A review_code item never names the round it left open: its ref is the
// session's last sent round before it, or the session when there was none, so
// the owner acted once a newer round is sent (the key watchmanact's
// parkStillOwnTx checks). A merge names the round that approved its branch,
// which says nothing of a parked merge.
var watchmanOwnerActedSQL = `((watchman_items.ref_kind = 'ask' AND EXISTS (SELECT 1 FROM owner_asks a
		WHERE a.id = watchman_items.ref_id AND a.status != 'open' AND NOT ` + wmTwinAnswered("a") + `))
	OR (watchman_items.ref_kind = 'permission' AND EXISTS (SELECT 1 FROM permission_requests r
		WHERE r.id = watchman_items.ref_id AND r.status != '` + PermissionPending + `' AND COALESCE(r.decided_by, '') != 'watchman'))
	OR (watchman_items.kind = 'review_code' AND EXISTS (SELECT 1 FROM review_rounds o
		WHERE o.project_id = watchman_items.workbench_id AND o.session_id = watchman_items.session_id AND o.status != 'open'
		  AND o.id > CASE WHEN watchman_items.ref_kind = 'round' THEN watchman_items.ref_id ELSE 0 END)))`

// watchmanItemWaitsForOwnerSQL is the rule for one item: true for a
// watchman_items row (unaliased) Watchman left to the owner who has not dealt
// with it yet. That is the journal's WatchmanWaitingClause, until the owner
// closes what the item is about, or a merge that is his and has not landed.
var watchmanItemWaitsForOwnerSQL = `((` + WatchmanWaitingClause + ` AND NOT ` + watchmanOwnerActedSQL + `)
	OR (` + WatchmanWaitsForOwnerMergeSQL + `))`

// watchmanNoItemAtWorkSQL is true when Watchman has no item queued or being
// decided about the row id of refKind.
func watchmanNoItemAtWorkSQL(refKind, id string) string {
	return `NOT EXISTS (SELECT 1 FROM watchman_items w WHERE w.ref_kind = '` + refKind + `' AND w.ref_id = ` + id + ` AND w.state IN ('queued', 'deciding'))`
}

// watchmanSessionsWaitingSQL is the query of WatchmanSessionsWaiting; ?1 is a
// JSON list of session ids. The index is named because the planner would
// else read every finished item of the database by idx_watchman_items_queue.
var watchmanSessionsWaitingSQL = `
		SELECT session_id FROM watchman_items INDEXED BY idx_watchman_items_session
		WHERE session_id IN (SELECT value FROM json_each(?1)) AND ` + watchmanItemWaitsForOwnerSQL + `
		UNION
		SELECT a.session_id FROM owner_asks a
		WHERE a.session_id IN (SELECT value FROM json_each(?1)) AND a.status = 'open'
		  AND NOT ` + AskInSpecLoopSQL("a") + ` AND ` + watchmanNoItemAtWorkSQL("ask", "a.id") + `
		UNION
		SELECT p.terminal_session_id FROM permission_requests p
		WHERE p.terminal_session_id IN (SELECT value FROM json_each(?1)) AND p.status = '` + PermissionPending + `'
		  AND ` + watchmanNoItemAtWorkSQL("permission", "p.id")

// WatchmanSessionsWaiting is which of sessions wait for the owner: one with an
// item that waits for him (watchmanItemWaitsForOwnerSQL), or with an open ask
// he can see or a pending permission prompt Watchman is not about to answer.
// Only the sessions that wait are in the map.
func WatchmanSessionsWaiting(ctx context.Context, q Querier, sessions []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(sessions) == 0 {
		return out, nil
	}
	ids, err := json.Marshal(sessions)
	if err != nil {
		return nil, fmt.Errorf("encoding the sessions that may wait for the owner: %w", err)
	}
	rows, err := q.QueryContext(ctx, watchmanSessionsWaitingSQL, string(ids))
	if err != nil {
		return nil, fmt.Errorf("listing the sessions that wait for the owner: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading a session that waits for the owner: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the sessions that wait for the owner: %w", err)
	}
	return out, nil
}
