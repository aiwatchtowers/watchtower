package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// Tasks under another target than the goal's (spec
// 2026-12-29-watchman-manager-design §5.1, D26): what a goal's sessions work
// on outside its subtree, as groups Watchman can put under the goal.
//
// targets.parent_id has three writers: the owner (app, CLI), a session's agent
// and Watchman's adoption of a group; each is one row update. A move is judged
// on these rows inside its own transaction and against the targets that were
// above the group when the move was asked, so whoever moved or deleted the group
// or one of them in between wins: the move is refused, not made over it.

// MaxWatchmanGroups is how many groups a goal names, the largest first; only
// those can be moved.
const MaxWatchmanGroups = 3

// GroupMove is what became of Watchman's last move of a group.
type GroupMove int

const (
	GroupMoveNone GroupMove = iota
	// GroupMoveWaiting: a move is a card the owner has not decided, or runs.
	GroupMoveWaiting
	// GroupMoveSettled: the owner declined the move, or it was made and the
	// group was taken out of the goal again. It is not asked twice.
	GroupMoveSettled
	// GroupMoveFailed: the move was tried and did not happen.
	GroupMoveFailed
	// GroupMoveStale: the owner said yes, and the move was refused because the
	// board had changed (WatchmanMoveStaleMsg). It is asked again.
	GroupMoveStale
)

// WatchmanMoveStaleMsg refuses a move the owner approved that would close a
// target his card did not name. The error text of the row is the only record of
// it, so readGroupMoves compares the whole text.
const WatchmanMoveStaleMsg = "the board changed since this card was filed: the move would now close a target the card does not name. The group stays where it is until a new card names it"

// WatchmanGroup is a target with tasks that sessions of a goal's tree are
// bound to while it is not under the goal.
type WatchmanGroup struct {
	ID         int64
	Title      string
	OpenLeaves int
	// Clean: top-level, no other session and no other goal inside, the goal has
	// no task of its own, and its sessions are bound to the group itself or to
	// two of its leaves or more. One binding is an agent's word alone.
	Clean bool
	// OwnTasks is how many tasks the goal has under it.
	OwnTasks int
	// Unlisted: a goal does not name it, and it is never Clean. It is inside
	// another group, which has its tasks, or it is no group by itself any more
	// (WatchmanGroups' asked). A card for it filed before may still wait.
	Unlisted bool
	// Move is set by WatchmanGroupMoves alone.
	Move GroupMove
}

// Unsettled reports whether new tasks under the goal wait for this group: its
// move is on a card, or Watchman may still make it. A group that is not Clean
// only needs a card, so without one it holds the start turn alone (the turn
// that must file it); the owner's answer, or a failed move, ends the wait. A
// yes that the board outran (GroupMoveStale) is no answer yet.
func (g WatchmanGroup) Unsettled(startTurn bool) bool {
	switch g.Move {
	case GroupMoveWaiting, GroupMoveStale:
		return true
	case GroupMoveSettled:
		return false
	case GroupMoveFailed:
		return g.Clean
	default:
		return g.Clean || startTurn
	}
}

// watchmanGroupsSQL lists the groups of goal ?1 (natural_grp), and those targets
// of the JSON list ?2 that are none but still have a bound target inside.
// A bound target with children is its own group, a bound leaf's is its parent, a
// loose leaf's itself; never higher. A group over the goal is none, and one
// inside another natural group is nested. A link a comment alone made (no
// status_at) binds nothing. down.live is false under a dismissed target.
// The unary + keeps SQLite on the parent_id index.
var watchmanGroupsSQL = goalSessionTreeCTE + `,
	home(project) AS (SELECT project_id FROM targets WHERE id = ?1),
	up(id) AS (
		SELECT ?1
		UNION
		SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
	),
	own(id) AS (
		SELECT ?1
		UNION
		SELECT t.id FROM targets t JOIN own ON t.parent_id = own.id WHERE t.status <> 'dismissed'
	),
	bound(id) AS (
		SELECT ts.target_id FROM tree JOIN terminal_sessions ts ON ts.id = tree.id
		WHERE ts.target_id IS NOT NULL AND ts.` + NotDeletingSQL + `
		UNION
		SELECT l.target_id FROM tree JOIN terminal_sessions ts ON ts.id = tree.id
			JOIN terminal_session_targets l ON l.session_id = ts.id AND l.status_at IS NOT NULL WHERE ts.` + NotDeletingSQL + `
	),
	natural_grp(id) AS (
		SELECT DISTINCT COALESCE(CASE WHEN NOT ` + openFamilySQL + ` THEN t.parent_id END, t.id)
		FROM bound JOIN targets t ON t.id = bound.id
		WHERE t.project_id = (SELECT project FROM home) AND t.id NOT IN (SELECT id FROM subtree)
	),
	grp(id) AS (
		SELECT id FROM natural_grp
		UNION
		SELECT t.id FROM json_each(?2) asked JOIN targets t ON t.id = asked.value
		WHERE t.project_id = (SELECT project FROM home) AND t.id NOT IN (SELECT id FROM subtree)
	),
	down(gid, id, live) AS (
		SELECT grp.id, t.id, t.status <> 'dismissed' FROM grp JOIN targets t ON t.id = grp.id
		WHERE t.id NOT IN (SELECT id FROM up)
		UNION
		SELECT down.gid, t.id, down.live AND t.status <> 'dismissed' FROM down JOIN targets t ON t.parent_id = down.id
		WHERE +t.project_id = (SELECT project FROM home)
	)
	SELECT g.id, g.text,
		SUM(down.live AND t.status <> 'done' AND NOT ` + openFamilySQL + `) AS open_leaves,
		g.parent_id IS NULL
			AND NOT MAX(EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.target_id = t.id AND ` + foreignSessionSQL + `)
				OR EXISTS (SELECT 1 FROM terminal_session_targets l JOIN terminal_sessions ts ON ts.id = l.session_id
					WHERE l.target_id = t.id AND l.status_at IS NOT NULL AND ` + foreignSessionSQL + `))
			AND NOT MAX(EXISTS (SELECT 1 FROM watchman_goals w WHERE w.target_id = t.id)
				OR EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id = t.id))
			AND (g.id IN (SELECT id FROM bound) OR SUM(down.live AND t.id IN (SELECT id FROM bound) AND NOT ` + openFamilySQL + `) >= 2),
		(SELECT COUNT(*) FROM own JOIN targets t ON t.id = own.id WHERE t.id <> ?1 AND NOT ` + openFamilySQL + `),
		g.id NOT IN (SELECT id FROM natural_grp)
			OR EXISTS (SELECT 1 FROM down o WHERE o.id = g.id AND o.gid <> g.id AND o.live AND o.gid IN (SELECT id FROM natural_grp))
	FROM down JOIN targets t ON t.id = down.id JOIN targets g ON g.id = down.gid
	GROUP BY g.id
	HAVING open_leaves > 0
		AND (g.id IN (SELECT id FROM natural_grp) OR SUM(down.live AND t.id IN (SELECT id FROM bound)) > 0)
	ORDER BY open_leaves DESC, g.id`

const (
	// openFamilySQL is whether target t is a parent: a dismissed child does not
	// make it one, as in the progress's own count.
	openFamilySQL = `EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status <> 'dismissed')`
	// foreignSessionSQL is an agent session outside the goal's tree. A finished
	// one counts: its owner may come back to it.
	foreignSessionSQL = `ts.kind <> 'shell' AND ts.` + NotDeletingSQL + ` AND ts.id NOT IN (SELECT id FROM tree)`
)

// WatchmanGroups lists every group of goal's, most open leaves first, the
// unlisted ones too; NamedWatchmanGroups are those a goal names. asked are
// targets a move was asked for: one of them that is no group any more, as its
// bound task got tasks of its own, is listed as Unlisted while a bound target is
// still inside. It is one read whatever the board holds, and leaves Move alone
// (WatchmanGroupMoves).
func WatchmanGroups(ctx context.Context, q Querier, goal int64, asked ...int64) ([]WatchmanGroup, error) {
	groups, err := readWatchmanGroups(ctx, q, goal, asked)
	if err != nil {
		return nil, fmt.Errorf("reading the tasks of goal %d under other targets: %w", goal, err)
	}
	return groups, nil
}

// NamedWatchmanGroups are the first MaxWatchmanGroups of WatchmanGroups' list
// that are not Unlisted: what a goal shows, and what may be asked to move.
func NamedWatchmanGroups(groups []WatchmanGroup) []WatchmanGroup {
	named := make([]WatchmanGroup, 0, MaxWatchmanGroups)
	for _, g := range groups {
		if !g.Unlisted && len(named) < MaxWatchmanGroups {
			named = append(named, g)
		}
	}
	return named
}

// WatchmanGroupMoves is WatchmanGroups with Move set, and with the targets whose
// move waits or has to be asked again as asked. The move history has no index,
// so only what decides on Move reads it.
func WatchmanGroupMoves(ctx context.Context, q Querier, goal int64) ([]WatchmanGroup, error) {
	moves, err := readGroupMoves(ctx, q, goal)
	if err != nil {
		return nil, fmt.Errorf("reading the moves of goal %d's groups: %w", goal, err)
	}
	var asked []int64
	for id, move := range moves {
		if move == GroupMoveWaiting || move == GroupMoveStale {
			asked = append(asked, id)
		}
	}
	groups, err := WatchmanGroups(ctx, q, goal, asked...)
	if err != nil {
		return nil, err
	}
	for i := range groups {
		groups[i].Move = moves[groups[i].ID]
	}
	return groups, nil
}

func readWatchmanGroups(ctx context.Context, q Querier, goal int64, asked []int64) ([]WatchmanGroup, error) {
	list, err := json.Marshal(append([]int64{}, asked...))
	if err != nil {
		return nil, err //nolint:wrapcheck // WatchmanGroups names the goal
	}
	rows, err := q.QueryContext(ctx, watchmanGroupsSQL, goal, string(list))
	if err != nil {
		return nil, err //nolint:wrapcheck // WatchmanGroups names the goal
	}
	defer rows.Close()
	var out []WatchmanGroup
	for rows.Next() {
		var g WatchmanGroup
		if err := rows.Scan(&g.ID, &g.Title, &g.OpenLeaves, &g.Clean, &g.OwnTasks, &g.Unlisted); err != nil {
			return nil, err //nolint:wrapcheck // WatchmanGroups names the goal
		}
		g.Clean = g.Clean && g.OwnTasks == 0 && !g.Unlisted
		out = append(out, g)
	}
	return out, rows.Err() //nolint:wrapcheck // WatchmanGroups names the goal
}

// groupMoveSQL picks the calls of a goal's chat that move a group under the
// goal: context_id ?2, goal ?3. group_parent_id is what the registry adds to such
// a call alone; an edit that only names the goal as the parent has none.
const groupMoveSQL = `tool = 'update_target' AND context_type = ?1 AND context_id = ?2 AND json_valid(args_json)
	AND json_extract(args_json, '$.parent_id') = ?3 AND json_extract(args_json, '$.group_parent_id') IS NOT NULL`

// readGroupMoves is what became of each target's moves under the goal, by
// target: the rows are the only record. One that still waits outweighs every
// other, and the owner's no outlives a later try that failed; else the newest
// yes that the board outran counts.
func readGroupMoves(ctx context.Context, q Querier, goal int64) (map[int64]GroupMove, error) {
	rows, err := q.QueryContext(ctx, `SELECT json_extract(args_json, '$.target_id'), status, error = ?4 FROM agent_actions
		WHERE `+groupMoveSQL+` ORDER BY id`,
		WatchmanGoalContextType, strconv.FormatInt(goal, 10), goal, WatchmanMoveStaleMsg)
	if err != nil {
		return nil, err //nolint:wrapcheck // WatchmanGroupMoves names the goal
	}
	defer rows.Close()
	moves := map[int64]GroupMove{}
	for rows.Next() {
		var id int64
		var status string
		var stale bool
		if err := rows.Scan(&id, &status, &stale); err != nil {
			return nil, err //nolint:wrapcheck // WatchmanGroupMoves names the goal
		}
		moves[id] = nextGroupMove(moves[id], status, stale)
	}
	return moves, rows.Err() //nolint:wrapcheck // WatchmanGroupMoves names the goal
}

// nextGroupMove is a group's Move after one row more.
func nextGroupMove(move GroupMove, status string, stale bool) GroupMove {
	switch {
	case move == GroupMoveWaiting:
		return move
	case status == "rejected" || status == "applied":
		return GroupMoveSettled
	case status == "failed" && stale:
		return GroupMoveStale
	case status == "failed" && move == GroupMoveSettled:
		return move
	case status == "failed":
		return GroupMoveFailed
	default: // pending, approved, executing
		return GroupMoveWaiting
	}
}

// WatchmanGroupHolds is the first group that new tasks of the goal wait for, nil
// for none: any group whose card waits or has to be filed again, and a named one
// that is Unsettled.
func WatchmanGroupHolds(ctx context.Context, q Querier, goal int64, startTurn bool) (*WatchmanGroup, error) {
	groups, err := WatchmanGroupMoves(ctx, q, goal)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g.Move == GroupMoveWaiting || g.Move == GroupMoveStale {
			return &g, nil
		}
	}
	for _, g := range NamedWatchmanGroups(groups) {
		if g.Unsettled(startTurn) {
			return &g, nil
		}
	}
	return nil, nil
}

// PendingWatchmanGroupMoves are the cards that ask the owner to put group under
// goal and have no answer yet.
func PendingWatchmanGroupMoves(ctx context.Context, q Querier, goal, group int64) (ids []int64, err error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM agent_actions
		WHERE status = 'pending' AND `+groupMoveSQL+` AND json_extract(args_json, '$.target_id') = ?4
		ORDER BY id`, WatchmanGoalContextType, strconv.FormatInt(goal, 10), goal, group)
	if err != nil {
		return nil, fmt.Errorf("reading the open moves of goal %d's group %d: %w", goal, group, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the open moves of goal %d's group %d: %w", goal, group, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the open moves of goal %d's group %d: %w", goal, group, err)
	}
	return ids, nil
}
