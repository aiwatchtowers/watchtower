package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
	"watchtower/internal/tools"
)

func linkArgs(criterion, revision int, targets ...int64) map[string]any {
	return map[string]any{"criterion": criterion, "revision": revision, "target_ids": append([]int64{}, targets...), "reason": "it delivers it"}
}

// links are the stored targets of a criterion, by id.
func links(t *testing.T, d *db.DB, criterion int64) []int64 {
	t.Helper()
	rows, err := d.Query(`SELECT target_id FROM watchman_criterion_tasks WHERE criterion_id = ? ORDER BY target_id`, criterion)
	require.NoError(t, err)
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

func link(t *testing.T, d *db.DB, criterion int64, targets ...int64) {
	t.Helper()
	for _, id := range targets {
		exec(t, d, `INSERT INTO watchman_criterion_tasks (criterion_id, target_id) VALUES (?, ?)`, criterion, id)
	}
}

func TestCriterionTasks_ReplaceAndScope(t *testing.T) {
	e := newActingChatEnv(t)
	g := mustSet(t, e.d, e.target, 1, "tests pass", "docs written")
	phase := newTarget(t, e.d, e.wb, e.target)
	a, b, c := newTarget(t, e.d, e.wb, phase), newTarget(t, e.d, e.wb, phase), newTarget(t, e.d, e.wb, e.target)
	outside, dismissed := newTarget(t, e.d, e.wb, 0), newTarget(t, e.d, e.wb, e.target)
	exec(t, e.d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, dismissed)
	judge(t, e.d, g.Criteria[0].ID, "met")
	before := get(t, e.d, e.target)
	first, second := g.Criteria[0].ID, g.Criteria[1].ID

	got := e.acted(t, criterionTasksName, linkArgs(1, 2, a, b, a))
	assert.EqualValues(t, 1, got["criterion"])
	assert.Equal(t, []any{float64(a), float64(b)}, got["target_ids"], "named twice, linked once")
	assert.Equal(t, []any{}, got["previous"])
	e.acted(t, criterionTasksName, linkArgs(2, 2, a))
	assert.Equal(t, []int64{a, b}, links(t, e.d, first))

	got = e.acted(t, criterionTasksName, linkArgs(1, 2, c))
	assert.Equal(t, []any{float64(a), float64(b)}, got["previous"])
	assert.Equal(t, []int64{c}, links(t, e.d, first), "replaced, not added to")
	assert.Equal(t, []int64{a}, links(t, e.d, second), "the other criterion keeps its own")
	assert.Equal(t, before, get(t, e.d, e.target), "no text, verdict or revision changes")

	rows := count(t, e.d, `SELECT COUNT(*) FROM agent_actions`)
	many := make([]int64, 31)
	for i := range many {
		many[i] = int64(i + 1)
	}
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"outside the subtree": {linkArgs(1, 2, a, outside), "is not a task of this goal"},
		"the goal itself":     {linkArgs(1, 2, e.target), "is not a task of this goal"},
		"no leaf":             {linkArgs(1, 2, phase), "is not a task of this goal"},
		"dismissed":           {linkArgs(1, 2, dismissed), "is not a task of this goal"},
		"unknown":             {linkArgs(1, 2, 9999), "is not a task of this goal"},
		"an old revision":     {linkArgs(1, 1, a), "the goal changed; read it again"},
		"too many":            {linkArgs(1, 2, many...), "at most 30"},
		"no such criterion":   {linkArgs(3, 2, a), "the goal has 2 criteria"},
		"criterion 0":         {linkArgs(0, 2, a), "counted from 1"},
	} {
		_, err := e.try(t, criterionTasksName, tc.args)
		require.ErrorContains(t, err, tc.want, name)
	}
	assert.Equal(t, rows, count(t, e.d, `SELECT COUNT(*) FROM agent_actions`), "a refusal leaves no row")
	assert.Equal(t, []int64{c}, links(t, e.d, first))

	for name, args := range map[string]map[string]any{
		"null":     {"criterion": 1, "revision": 2, "target_ids": nil, "reason": "x"},
		"left out": {"criterion": 1, "revision": 2, "reason": "x"},
	} {
		_, err := e.try(t, criterionTasksName, args)
		require.ErrorContains(t, err, "target_ids", name)
		assert.Equal(t, []int64{c}, links(t, e.d, first), name)
	}

	e.acted(t, criterionTasksName, linkArgs(1, 2))
	assert.Empty(t, links(t, e.d, first), "an empty list clears")
}

// The goal, the board, the hand-over or the turn can change between the
// call's check and its write: the write reads them again and changes nothing.
func TestCriterionTasks_CheckedAgainInTheWrite(t *testing.T) {
	run := func(e *chatEnv, args map[string]any) error {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		tool, ok := e.reg.Get(criterionTasksName)
		require.True(t, ok)
		_, err = tool.Execute(context.Background(), e.d, tools.Call{Args: raw, Binding: e.b})
		return err
	}
	for name, tc := range map[string]struct {
		change func(e *chatEnv, task int64)
		want   string
	}{
		"the owner edited the goal": {func(e *chatEnv, _ int64) { mustSet(t, e.d, e.target, 1, "tests pass", "more") }, "the goal changed; read it again"},
		"the task left the goal":    {func(e *chatEnv, task int64) { exec(t, e.d, `UPDATE targets SET parent_id = NULL WHERE id = ?`, task) }, "is not a task of this goal"},
		"the goal was deleted":      {func(e *chatEnv, _ int64) { require.NoError(t, e.d.DeleteTarget(int(e.target))) }, "deleted"},
		"the check-in ended": {func(e *chatEnv, _ int64) {
			e.b.Unattended, e.b.TurnRunning = true, func() error { return errors.New("the slot is over") }
		}, "this check-in has ended"},
		"taken back during a check-in": {func(e *chatEnv, _ int64) {
			e.b.Unattended, e.b.TurnRunning = true, func() error { return nil }
			exec(t, e.d, `DELETE FROM watchman_arming`)
		}, "is not handed to Watchman; report it"},
		"the write fails half-way": {func(e *chatEnv, _ int64) {
			exec(t, e.d, `CREATE TRIGGER no_links BEFORE INSERT ON watchman_criterion_tasks BEGIN SELECT RAISE(ABORT, 'no disk'); END`)
		}, "no disk"},
	} {
		e := newActingChatEnv(t)
		old, task := newTarget(t, e.d, e.wb, e.target), newTarget(t, e.d, e.wb, e.target)
		criterion := get(t, e.d, e.target).Criteria[0].ID
		link(t, e.d, criterion, old)
		tc.change(e, task)
		require.ErrorContains(t, run(e, linkArgs(1, 1, task)), tc.want, name)
		if name != "the goal was deleted" {
			assert.Equal(t, []int64{old}, links(t, e.d, criterion), name)
		}
	}
}

func TestSetTx_KeepsLinksOfUnchangedText(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	a, b := newTarget(t, d, wb, target), newTarget(t, d, wb, target)
	g := mustSet(t, d, target, 0, "tests pass", "docs written")
	kept, changed := g.Criteria[0].ID, g.Criteria[1].ID
	link(t, d, kept, a, b)
	link(t, d, changed, b)
	exec(t, d, `UPDATE watchman_criteria SET uncheckable = 1, rewrite_card_rev = 1`)
	require.True(t, get(t, d, target).Criteria[1].Uncheckable)

	g = mustSet(t, d, target, 1, "the README has a section", "tests pass")
	require.Equal(t, kept, g.Criteria[1].ID, "moved, the same text")
	assert.Equal(t, []int64{a, b}, links(t, d, kept))
	assert.True(t, g.Criteria[1].Uncheckable, "the text the judge read is the same")
	assert.Empty(t, links(t, d, g.Criteria[0].ID))
	assert.False(t, g.Criteria[0].Uncheckable, "an edit resets it as it resets the verdict")
	assert.Equal(t, 2, count(t, d, `SELECT COUNT(*) FROM watchman_criterion_tasks`), "the old text's links went with it")
}

func TestProgress_CriterionCountsItsLinkedTasks(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	a := moves(t, d, wb, root, "a", step{"done", "2026-12-10T07:00:00Z"})
	b := moves(t, d, wb, root, "b", step{"in_progress", "2026-12-10T07:10:00Z"})
	c := moves(t, d, wb, root, "c", step{"done", "2026-12-10T07:20:00Z"})
	g := mustSet(t, d, root, 0, "two of three", "all merged", "no link")
	link(t, d, g.Criteria[0].ID, a, b, c)
	link(t, d, g.Criteria[1].ID, a, c)
	assert.Equal(t, []CriterionProgress{
		{ID: g.Criteria[0].ID, Tasks: 3, Merged: 2, WaitsFor: []int64{b}},
		{ID: g.Criteria[1].ID, Tasks: 2, Merged: 2, WaitsFor: []int64{}},
		{ID: g.Criteria[2].ID, WaitsFor: []int64{}},
	}, progress(t, d, wb, s, testNow).Criteria)

	// Blocked in review is not merged, and a merged task opened again is
	// waited for again.
	exec(t, d, `UPDATE targets SET status = 'in_progress' WHERE id = ?`, a)
	exec(t, d, `UPDATE targets SET status = 'blocked' WHERE id = ?`, b)
	assert.Equal(t, []int64{a, b}, progress(t, d, wb, s, testNow).Criteria[0].WaitsFor)

	exec(t, d, `DELETE FROM watchman_goals`)
	assert.Equal(t, []CriterionProgress{}, progress(t, d, wb, s, testNow).Criteria)
}

func TestProgress_CheckedNowOnlyBeforeTheJudgeRan(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	a := moves(t, d, wb, root, "a", step{"done", "2026-12-10T07:00:00Z"})
	b := moves(t, d, wb, root, "b", step{"in_review", "2026-12-10T07:30:00Z"})
	c := mustSet(t, d, root, 0, "tests pass").Criteria[0].ID
	link(t, d, c, a, b)
	judged := func(at, due any) bool {
		exec(t, d, `UPDATE watchman_criteria SET judged_at = ?`, at)
		exec(t, d, `UPDATE watchman_goals SET judge_due_at = ?`, due)
		return progress(t, d, wb, s, testNow).Criteria[0].JudgedAfterMerge
	}
	assert.False(t, judged("2026-12-10T08:30:00Z", nil), "b is not merged")
	exec(t, d, `UPDATE targets SET status = 'done' WHERE id = ?`, b)
	exec(t, d, `UPDATE target_status_history SET changed_at = '2026-12-10T08:00:00Z' WHERE target_id = ? AND to_status = 'done'`, b)
	assert.False(t, judged(nil, nil), "never judged")
	assert.False(t, judged("2026-12-10T07:30:00Z", nil), "judged between the two merges")
	assert.True(t, judged("2026-12-10T08:00:00Z", nil))
	assert.True(t, judged("2026-12-10T08:30:00Z", nil))
	assert.False(t, judged("2026-12-10T08:30:00Z", "2026-12-10T09:05:00Z"), "a run is due")
	exec(t, d, `DELETE FROM watchman_criterion_tasks`)
	assert.False(t, judged("2026-12-10T08:30:00Z", nil), "no link, nothing merged for it")
}

func TestProgress_DismissedTaskLeavesTheCount(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	a := moves(t, d, wb, root, "a", step{"done", "2026-12-10T07:00:00Z"})
	b, moved, deleted, parent := newTarget(t, d, wb, root), newTarget(t, d, wb, root), newTarget(t, d, wb, root), newTarget(t, d, wb, root)
	c := mustSet(t, d, root, 0, "tests pass").Criteria[0].ID
	link(t, d, c, a, b, moved, deleted, parent)
	require.Equal(t, 5, progress(t, d, wb, s, testNow).Criteria[0].Tasks)

	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, b)
	exec(t, d, `UPDATE targets SET parent_id = NULL WHERE id = ?`, moved)
	require.NoError(t, d.DeleteTarget(int(deleted)))
	newTarget(t, d, wb, parent) // no leaf any more
	assert.Equal(t, CriterionProgress{ID: c, Tasks: 1, Merged: 1, WaitsFor: []int64{}}, progress(t, d, wb, s, testNow).Criteria[0])
	assert.Equal(t, []int64{a, b, moved, parent}, links(t, d, c), "only a deleted target takes its link along")

	exec(t, d, `UPDATE targets SET status = 'todo' WHERE id = ?`, b)
	assert.Equal(t, []int64{b}, progress(t, d, wb, s, testNow).Criteria[0].WaitsFor, "and it is back")
}

func TestProgress_HeldByRewriteNeedsAllTheRest(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	a := moves(t, d, wb, root, "a", step{"done", "2026-12-10T07:00:00Z"})
	g := mustSet(t, d, root, 0, "tests pass", "users are happy")
	held := func() bool { return progress(t, d, wb, s, testNow).HeldByRewrite }
	judge(t, d, g.Criteria[0].ID, "met")
	assert.False(t, held(), "open, and still checkable")
	exec(t, d, `UPDATE watchman_goals SET judge_due_at = NULL, plan_finished = 1 WHERE target_id = ?`, root) // as the judge's run ends
	exec(t, d, `UPDATE watchman_criteria SET uncheckable = 1 WHERE id = ?`, g.Criteria[1].ID)
	assert.True(t, held())
	assert.True(t, progress(t, d, wb, s, testNow).Criteria[1].Uncheckable)
	judge(t, d, g.Criteria[0].ID, "not_met")
	assert.False(t, held(), "another criterion is not met")
	judge(t, d, g.Criteria[0].ID, "met")
	exec(t, d, `UPDATE targets SET status = 'in_progress' WHERE id = ?`, a)
	assert.False(t, held(), "a task is not merged")
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, a)
	assert.False(t, held(), "no task at all: nothing is merged")

	exec(t, d, `UPDATE targets SET status = 'done' WHERE id = ?`, a)
	require.True(t, held())
	exec(t, d, `UPDATE watchman_goals SET judge_due_at = '2026-12-10T08:00:00Z' WHERE target_id = ?`, root)
	assert.False(t, held(), "a run of the judge is due")
	exec(t, d, `UPDATE watchman_goals SET judge_due_at = NULL, plan_finished = 0 WHERE target_id = ?`, root)
	assert.False(t, held(), "the judge found the plan open")
}

// As many statements for 12 criteria of 30 tasks as for one of one.
func TestProgress_CriteriaFlatQueryCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	defer d.Close()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	tasks := []int64{newTarget(t, d, wb, root)}
	link(t, d, mustSet(t, d, root, 0, "c0").Criteria[0].ID, tasks[0])

	var n atomic.Int64
	pool := sql.OpenDB(countingConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, &n})
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	_, err = pool.Exec(`PRAGMA query_only = ON`)
	require.NoError(t, err)
	load := func() (Progress, int64) {
		n.Store(0)
		p, err := LoadProgress(context.Background(), &db.DB{DB: pool}, wb, s, testNow, nil)
		require.NoError(t, err)
		return p, n.Load()
	}
	p, one := load()
	require.Len(t, p.Criteria, 1)

	for range 29 {
		tasks = append(tasks, newTarget(t, d, wb, root))
	}
	texts := []string{"c0"}
	for i := range 11 {
		texts = append(texts, "c"+itoa(int64(i+1)))
	}
	for _, c := range mustSet(t, d, root, 1, texts...).Criteria {
		exec(t, d, `DELETE FROM watchman_criterion_tasks WHERE criterion_id = ?`, c.ID)
		link(t, d, c.ID, tasks...)
	}
	p, many := load()
	require.Len(t, p.Criteria, 12)
	assert.Equal(t, 30, p.Criteria[11].Tasks)
	assert.Equal(t, tasks, p.Criteria[11].WaitsFor, "in the board's order")
	assert.Equal(t, one, many)
}

// The board shows a high-priority task first, also inside a sub-target that
// stands before its sibling: so does the list of what a criterion waits for.
func TestProgress_WaitsForInBoardOrder(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	low := newTarget(t, d, wb, root)
	group := newTarget(t, d, wb, root)
	nested := newTarget(t, d, wb, group)
	high := newTarget(t, d, wb, root)
	exec(t, d, `UPDATE targets SET priority = 'high' WHERE id IN (?, ?)`, group, high)
	exec(t, d, `UPDATE targets SET priority = 'low' WHERE id = ?`, low)
	link(t, d, mustSet(t, d, root, 0, "tests pass").Criteria[0].ID, low, nested, high)

	p, err := LoadProgress(context.Background(), d, wb, s, testNow, nil)
	require.NoError(t, err)
	require.Len(t, p.Criteria, 1)
	assert.Equal(t, []int64{nested, high, low}, p.Criteria[0].WaitsFor)
}

// Watchman reads which criterion has no task, which tasks each has, and which
// one needs a new wording.
func TestWatchmanCompose_CriteriaKnowTheirTasks(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	a, gone := newTarget(t, d, wb, target), newTarget(t, d, wb, target)
	g := mustSet(t, d, target, 0, "tests pass", "users are happy")
	link(t, d, g.Criteria[0].ID, a, gone)
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, gone)
	exec(t, d, `UPDATE watchman_criteria SET uncheckable = 1, rewrite_card_rev = 1 WHERE id = ?`, g.Criteria[1].ID)
	conv := goalChat(t, d, target)
	system, prompt, data := composed(t, d, conv, "t1", "Hi", true)
	assert.Equal(t, []criterionData{
		{Position: 1, Text: "tests pass", Verdict: "open", Tasks: []int64{a}},
		{Position: 2, Text: "users are happy", Verdict: "open", Tasks: []int64{}, Uncheckable: true, RewriteProposed: true},
	}, data.Criteria)
	assert.Contains(t, prompt, `"tasks":[]`, "a criterion with no task says so")
	assert.Contains(t, system, criterionTasksName)
	assert.Contains(t, system, "uncheckable")

	mustSet(t, d, target, 1, "tests pass", "users are happy", "docs written")
	_, _, data = composed(t, d, conv, "t2", "Hi", true)
	assert.False(t, data.Criteria[1].RewriteProposed, "a new revision may get a new card")
}

// A card the owner's own turn filed is not marked on the criterion; the data
// knows it by its row, while it can still change the text or was declined.
func TestWatchmanCompose_OwnersRewriteCardIsProposed(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	g := mustSet(t, d, target, 0, "tests pass", "users are happy")
	exec(t, d, `UPDATE watchman_criteria SET uncheckable = 1 WHERE id = ?`, g.Criteria[1].ID)
	conv := goalChat(t, d, target)
	card := func(revision int, status string, criteria ...string) {
		raw, err := json.Marshal(goalSetInput{TargetID: target, Goal: "ship it", Criteria: criteria, Revision: revision})
		require.NoError(t, err)
		exec(t, d, `DELETE FROM agent_actions`)
		exec(t, d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, status) VALUES (?, ?, ?, ?, ?)`,
			goalSetName, string(raw), ChatSurface, conv, status)
	}
	proposed := func() bool {
		_, _, data := composed(t, d, conv, "t1", "Hi", true)
		return data.Criteria[1].RewriteProposed
	}
	assert.False(t, proposed())
	for status, want := range map[string]bool{"pending": true, "approved": true, "executing": true, "rejected": true, "failed": false} {
		card(1, status, "tests pass", "the survey is sent")
		assert.Equal(t, want, proposed(), status)
	}
	card(1, "pending", "tests pass", "users are happy", "docs written")
	assert.False(t, proposed(), "the card keeps the text")
	card(0, "pending", "tests pass", "the survey is sent")
	assert.False(t, proposed(), "a card of another revision")
}

func TestStartTurnRules_NameTheTasksOfEachCriterion(t *testing.T) {
	assert.Contains(t, StartTurnRules, "For each criterion name the tasks that deliver it")
	assert.Contains(t, StartTurnRules, criterionTasksName)
	assert.Contains(t, StartTurnRules, "names one deliverable and can be shown by a commit, a test, a file, a review or a task")
	assert.NotContains(t, StartTurnRules, "one that no task delivers gets a task first")
	assert.Contains(t, StartTurnRules, "create a task only for work that is still missing")
	assert.Contains(t, StartTurnRules, "with nothing left to do keeps an empty list")
}
