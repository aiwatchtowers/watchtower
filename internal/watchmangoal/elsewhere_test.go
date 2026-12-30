package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
)

// bind links a session to targets beside the one it carries.
func bind(t *testing.T, d *db.DB, session int64, targets ...int64) {
	t.Helper()
	for _, id := range targets {
		exec(t, d, `INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
			VALUES (?, ?, '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')`, session, id)
	}
}

func named(t *testing.T, d *db.DB, goal int64) []ElsewhereTarget {
	t.Helper()
	got, err := Elsewhere(context.Background(), d, goal)
	require.NoError(t, err)
	return got
}

func holds(t *testing.T, d *db.DB, goal int64) int64 {
	t.Helper()
	id, unsettled, err := GroupUnsettled(context.Background(), d, goal)
	require.NoError(t, err)
	require.Equal(t, id != 0, unsettled)
	return id
}

func targetIDs(groups []ElsewhereTarget) (ids []int64) {
	for _, g := range groups {
		ids = append(ids, g.TargetID)
	}
	return ids
}

// moveRow plants the row of an earlier move of group under goal.
func moveRow(t *testing.T, d *db.DB, goal, group int64, status string) {
	t.Helper()
	exec(t, d, `INSERT INTO agent_actions (tool, args_json, context_type, context_id, status) VALUES ('update_target', ?, 'watchman_goal', ?, ?)`,
		fmt.Sprintf(`{"target_id":%d,"parent_id":%d,"group_parent_id":0}`, group, goal), fmt.Sprint(goal), status)
}

// elsewhereFx is an empty goal whose session is bound to two of a top-level
// group's three tasks.
func elsewhereFx(t *testing.T) (d *db.DB, wb, goal, session, group int64, tasks []int64) {
	t.Helper()
	d, wb = board(t)
	goal = newTarget(t, d, wb, 0)
	session = newSession(t, d, wb, "claude", goal)
	group = moves(t, d, wb, 0, "Export pipeline")
	for range 3 {
		tasks = append(tasks, newTarget(t, d, wb, group))
	}
	bind(t, d, session, tasks[0], tasks[1])
	return d, wb, goal, session, group, tasks
}

func TestProgress_ElsewhereNamesTheBoundTarget(t *testing.T) {
	d, wb, goal, s, group, tasks := elsewhereFx(t)
	exec(t, d, `UPDATE targets SET status = 'done' WHERE id = ?`, tasks[2])
	assert.Equal(t, []ElsewhereTarget{{TargetID: group, Title: "Export pipeline", OpenLeaves: 2, Clean: true}},
		progress(t, d, wb, s, testNow).Elsewhere)

	// A sub-session's tasks count as the root's; not those of one being closed.
	other := newTarget(t, d, wb, 0)
	helper := newSubSession(t, d, wb, s, 0)
	bind(t, d, helper, other)
	assert.Equal(t, []int64{group, other}, targetIDs(named(t, d, goal)))
	exec(t, d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T08:00:00Z' WHERE id = ?`, helper)
	assert.Equal(t, []int64{group}, targetIDs(named(t, d, goal)))

	// A comment on a target is no work on it.
	bind(t, d, s, other)
	exec(t, d, `UPDATE terminal_session_targets SET status_at = NULL WHERE target_id = ?`, other)
	assert.Equal(t, []int64{group}, targetIDs(named(t, d, goal)))

	// Nothing open is left: nothing to name.
	exec(t, d, `UPDATE targets SET status = 'done' WHERE parent_id = ?`, group)
	assert.Empty(t, named(t, d, goal))
	assert.Equal(t, []ElsewhereTarget{}, progress(t, d, wb, newSession(t, d, wb, "claude", 0), testNow).Elsewhere, "a session with no target")
}

func TestProgress_ElsewhereIsEmptyInsideTheSubtree(t *testing.T) {
	d, wb := board(t)
	above := newTarget(t, d, wb, 0)
	goal := newTarget(t, d, wb, above)
	sibling := newTarget(t, d, wb, above)
	task := newTarget(t, d, wb, newTarget(t, d, wb, goal))
	s := newSession(t, d, wb, "claude", goal)
	bind(t, d, s, goal, task)
	newSubSession(t, d, wb, s, task)
	assert.Equal(t, []ElsewhereTarget{}, progress(t, d, wb, s, testNow).Elsewhere)
	assert.Zero(t, holds(t, d, goal))

	// The parent of the goal is no group: it holds the goal.
	bind(t, d, s, above, sibling)
	assert.Empty(t, named(t, d, goal))
}

func TestProgress_ElsewhereIsTheNearestGroup(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	top := newTarget(t, d, wb, 0)
	middle := newTarget(t, d, wb, top)
	newTarget(t, d, wb, top)
	deep := newTarget(t, d, wb, middle)

	bind(t, d, s, deep)
	assert.Equal(t, []ElsewhereTarget{{TargetID: middle, Title: "board item", OpenLeaves: 1}}, named(t, d, goal),
		"the parent, never the grandparent")

	bind(t, d, s, top)
	assert.Equal(t, []ElsewhereTarget{{TargetID: top, Title: "board item", OpenLeaves: 2, Clean: true}}, named(t, d, goal),
		"a bound group is itself, and holds the group inside it")

	loose := newTarget(t, d, wb, 0)
	bind(t, d, s, loose)
	assert.Equal(t, []int64{top, loose}, targetIDs(named(t, d, goal)), "most open tasks first")

	// A dismissed sub-target makes no group of its parent.
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, newTarget(t, d, wb, loose))
	exec(t, d, `UPDATE targets SET status = 'todo' WHERE id = ?`, loose) // the rollup dismissed it too
	assert.Equal(t, 1, named(t, d, goal)[1].OpenLeaves)
	for range 3 {
		bind(t, d, s, newTarget(t, d, wb, 0))
	}
	assert.Len(t, named(t, d, goal), 3)
}

func TestProgress_ElsewhereNotCleanWithAForeignSessionOrGoal(t *testing.T) {
	for name, foreign := range map[string]func(t *testing.T, d *db.DB, wb, group, task int64){
		"a session's target": func(t *testing.T, d *db.DB, wb, _, task int64) { newSession(t, d, wb, "codex", task) },
		"a session's link": func(t *testing.T, d *db.DB, wb, _, task int64) {
			bind(t, d, newSession(t, d, wb, "codex", 0), task)
		},
		"a session on the group":  func(t *testing.T, d *db.DB, wb, group, _ int64) { newSession(t, d, wb, "codex", group) },
		"another goal":            func(t *testing.T, d *db.DB, _, _, task int64) { mustSet(t, d, task, 0, "first") },
		"another handed-over one": func(t *testing.T, d *db.DB, _, group, _ int64) { armTarget(t, d, group) },
		"a target above it": func(t *testing.T, d *db.DB, wb, group, _ int64) {
			exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, newTarget(t, d, wb, 0), group)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb, goal, _, group, tasks := elsewhereFx(t)
			require.Equal(t, group, holds(t, d, goal))
			foreign(t, d, wb, group, tasks[2])
			got := named(t, d, goal)
			require.Equal(t, []int64{group}, targetIDs(got), "still named")
			assert.False(t, got[0].Clean)
			assert.Zero(t, holds(t, d, goal), "Watchman cannot move it by itself")
		})
	}
	t.Run("a shell is nobody's work", func(t *testing.T) {
		d, wb, goal, _, _, tasks := elsewhereFx(t)
		newSession(t, d, wb, "shell", tasks[2])
		assert.True(t, named(t, d, goal)[0].Clean)
	})
}

func TestProgress_ElsewhereNotCleanOnOneBoundLeafOrANonEmptyGoal(t *testing.T) {
	d, wb, goal, s, group, tasks := elsewhereFx(t)
	exec(t, d, `DELETE FROM terminal_session_targets WHERE target_id = ?`, tasks[1])
	assert.False(t, named(t, d, goal)[0].Clean, "one binding is an agent's word")
	bind(t, d, s, group)
	assert.True(t, named(t, d, goal)[0].Clean, "the group itself is enough")

	exec(t, d, `DELETE FROM terminal_session_targets WHERE target_id = ?`, group)
	bind(t, d, s, tasks[1])
	assert.True(t, named(t, d, goal)[0].Clean, "two of its tasks")
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id IN (?, ?)`, tasks[0], tasks[1])
	assert.False(t, named(t, d, goal)[0].Clean, "work on dismissed tasks binds no group")
	bind(t, d, s, group)

	own := newTarget(t, d, wb, goal)
	assert.False(t, named(t, d, goal)[0].Clean, "the goal has a task")
	exec(t, d, `UPDATE targets SET status = 'done' WHERE id = ?`, own)
	assert.False(t, named(t, d, goal)[0].Clean, "a finished task is a task")
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, own)
	assert.True(t, named(t, d, goal)[0].Clean)
}

// The rows of a group's move decide who waits: its card, then the owner's no.
func TestElsewhere_UnsettledFollowsTheMovesRow(t *testing.T) {
	for _, c := range []struct {
		rows         []string
		clean, other bool // held with a clean group; with one that needs a card
	}{
		{nil, true, false},
		{[]string{"pending"}, true, true},
		{[]string{"executing"}, true, true},
		{[]string{"rejected"}, false, false},
		{[]string{"applied"}, false, false}, // taken out of the goal again
		{[]string{"failed"}, true, false},
		{[]string{"rejected", "failed"}, false, false},
		{[]string{"failed", "pending"}, true, true},
		{[]string{"pending", "failed"}, true, true}, // the owner's own try failed, the card still asks
	} {
		t.Run(fmt.Sprint(c.rows), func(t *testing.T) {
			d, wb, goal, _, group, tasks := elsewhereFx(t)
			for _, status := range c.rows {
				moveRow(t, d, goal, group, status)
			}
			moveRow(t, d, tasks[0], group, "pending") // another goal's
			exec(t, d, `INSERT INTO agent_actions (tool, args_json, context_type, context_id) VALUES ('update_target', 'broken', 'watchman_goal', ?)`,
				fmt.Sprint(goal))
			assert.Equal(t, c.clean, holds(t, d, goal) == group)
			newSession(t, d, wb, "codex", tasks[2])
			assert.Equal(t, c.other, holds(t, d, goal) == group)
			assert.Equal(t, []int64{group}, targetIDs(named(t, d, goal)), "named whatever the owner answered")
		})
	}
}

// The move's card holds the new tasks also when its group is not among the
// named any more; a group with no card holds them only when it is named.
func TestElsewhere_ACardHoldsOutsideTheNamed(t *testing.T) {
	d, wb, goal, s, group, _ := elsewhereFx(t)
	newTarget(t, d, wb, goal) // no group is clean
	outer := newTarget(t, d, wb, 0)
	exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, outer, group)
	moveRow(t, d, goal, group, "pending")
	bind(t, d, s, outer)
	require.Equal(t, []int64{outer}, targetIDs(named(t, d, goal)))
	assert.Equal(t, group, holds(t, d, goal), "inside another group")

	exec(t, d, `DELETE FROM terminal_session_targets WHERE target_id = ?`, outer)
	for range 3 {
		large := newTarget(t, d, wb, 0)
		for range 5 {
			newTarget(t, d, wb, large)
		}
		bind(t, d, s, large)
	}
	require.NotContains(t, targetIDs(named(t, d, goal)), group)
	assert.Equal(t, group, holds(t, d, goal), "the fourth")
	exec(t, d, `UPDATE agent_actions SET status = 'rejected'`)
	assert.Zero(t, holds(t, d, goal))
}

// A card for a group that is not the bound task's any more holds the new tasks
// while the work is inside it, and changes nothing in what the goal names.
func TestElsewhere_ACardHoldsItsGroupAfterASplit(t *testing.T) {
	d, wb, goal, s, group, tasks := elsewhereFx(t)
	exec(t, d, `DELETE FROM terminal_session_targets`)
	bind(t, d, s, tasks[0])
	moveRow(t, d, goal, group, "pending")
	part := newTarget(t, d, wb, tasks[0])
	bind(t, d, s, part)
	require.Equal(t, []int64{tasks[0]}, targetIDs(named(t, d, goal)))
	assert.Equal(t, group, holds(t, d, goal))
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, tasks[0])
	assert.Zero(t, holds(t, d, goal), "no work is left inside")
	exec(t, d, `UPDATE targets SET status = 'todo' WHERE id = ?`, tasks[0])
	exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, goal, group)
	assert.Zero(t, holds(t, d, goal), "it is under the goal")
}

// An edit that names the goal as the parent, with no group_parent_id, is no
// move of a group.
func TestElsewhere_AnOrdinaryEditHoldsNothing(t *testing.T) {
	d, wb, goal, _, group, tasks := elsewhereFx(t)
	newSession(t, d, wb, "codex", tasks[2]) // not clean
	exec(t, d, `INSERT INTO agent_actions (tool, args_json, context_type, context_id) VALUES ('update_target', ?, 'watchman_goal', ?)`,
		fmt.Sprintf(`{"target_id":%d,"parent_id":%d,"text":"Renamed"}`, group, goal), fmt.Sprint(goal))
	assert.Zero(t, holds(t, d, goal))
}

func TestElsewhere_StatementCountDoesNotGrow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "elsewhere.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	defer d.Close()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	var n atomic.Int64
	pool := sql.OpenDB(countingConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, &n})
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	add := func(k int) {
		for range k {
			bind(t, d, s, newTarget(t, d, wb, newTarget(t, d, wb, 0)))
		}
	}
	read := func() int64 {
		n.Store(0)
		got, err := Elsewhere(context.Background(), pool, goal)
		require.NoError(t, err)
		require.Len(t, got, 3)
		return n.Load()
	}
	add(3)
	assert.EqualValues(t, 1, read(), "the names need no move history")
	add(297)
	assert.EqualValues(t, 1, read())
}

// Every turn's data block names the groups; the digest takes their ids alone:
// a task done over there wakes no model.
func TestElsewhere_InTheTurnsDataAndTheDigest(t *testing.T) {
	d, _, goal, _, group, tasks := elsewhereFx(t)
	data := func() string {
		tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		got, err := loadData(context.Background(), tx, goal, testNow)
		require.NoError(t, err)
		raw, err := json.Marshal(got)
		require.NoError(t, err)
		var block struct {
			TasksElsewhere json.RawMessage `json:"tasks_elsewhere"`
		}
		require.NoError(t, json.Unmarshal(raw, &block))
		return string(block.TasksElsewhere)
	}
	digest := func() string {
		body, _, err := CheckinDigestData(context.Background(), d, goal, testNow, nil,
			func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil })
		require.NoError(t, err)
		return string(body)
	}
	assert.JSONEq(t, fmt.Sprintf(`[{"target_id": %d, "title": "Export pipeline", "open_leaves": 3, "clean": true}]`, group), data())
	before := digest()
	assert.Contains(t, before, fmt.Sprintf(`"elsewhere":[%d]`, group))
	exec(t, d, `UPDATE targets SET status = 'done' WHERE id = ?`, tasks[2])
	assert.Contains(t, data(), `"open_leaves":2`)
	assert.Equal(t, before, digest())
	exec(t, d, `DELETE FROM terminal_session_targets`)
	assert.Equal(t, `[]`, data())
	assert.NotEqual(t, before, digest())
}
