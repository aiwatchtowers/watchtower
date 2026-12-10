package watchmangoal

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

var testNow = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// board is a test database with one workbench.
func board(t *testing.T) (d *db.DB, wb int64) {
	t.Helper()
	d = db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	return d, wb
}

func newTarget(t *testing.T, d *db.DB, wb, parent int64) int64 {
	t.Helper()
	var ids []int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		ids, err = d.CreateWorkbenchTargetsTx(tx, wb, db.ActorOwner, []db.WorkbenchTargetInput{
			{Title: "board item", ParentID: sql.NullInt64{Int64: parent, Valid: parent != 0}}})
		return err
	}))
	return ids[0]
}

func count(t *testing.T, d *db.DB, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(query, args...).Scan(&n))
	return n
}

func exec(t *testing.T, d *db.DB, query string, args ...any) {
	t.Helper()
	_, err := d.Exec(query, args...)
	require.NoError(t, err)
}

func setAt(d *db.DB, r SetRequest, now time.Time) (g Goal, err error) {
	err = d.WithTx(func(tx *sql.Tx) (err error) {
		g, err = SetTx(tx, r, now)
		return err
	})
	return g, err
}

func mustSet(t *testing.T, d *db.DB, target int64, revision int, criteria ...string) Goal {
	t.Helper()
	g, err := setAt(d, SetRequest{TargetID: target, Goal: "ship it", Criteria: criteria, By: "owner_ui", Revision: revision}, testNow)
	require.NoError(t, err)
	return g
}

// judge plants a verdict as the judge writes it.
func judge(t *testing.T, d *db.DB, criterion int64, verdict string) {
	t.Helper()
	exec(t, d, `UPDATE watchman_criteria SET verdict = ?, why = 'seen', judged_at = '2026-12-10T08:00:00Z',
		evidence = '[{"kind":"commit","ref":"abc","label":"fix"}]' WHERE id = ?`, verdict, criterion)
}

func texts(g Goal) []string {
	var out []string
	for i, c := range g.Criteria {
		if c.Pos != i {
			out = append(out, "bad pos")
		}
		out = append(out, c.Text)
	}
	return out
}

func get(t *testing.T, d *db.DB, target int64) Goal {
	t.Helper()
	g, err := Get(context.Background(), d, target)
	require.NoError(t, err)
	return g
}

func TestGoalGet_AbsentIsNoRows(t *testing.T) {
	d, wb := board(t)
	_, err := Get(context.Background(), d, newTarget(t, d, wb, 0))
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestGoalSet_StaleRevisionRefused(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	r := SetRequest{TargetID: target, Goal: "one", Criteria: []string{"a"}, By: "owner_ui", Revision: 1}
	_, err := Set(context.Background(), d, r)
	require.ErrorIs(t, err, ErrStale, "a target without a goal expects revision 0")
	r.Revision = 0
	g, err := Set(context.Background(), d, r)
	require.NoError(t, err)
	assert.Equal(t, 1, g.Revision)
	assert.Equal(t, g, get(t, d, target), "Set returns what is stored")

	r.Goal, r.Criteria, r.By = "two", []string{"b"}, "owner_phone"
	_, err = Set(context.Background(), d, r)
	require.ErrorIs(t, err, ErrStale)
	assert.Equal(t, g, get(t, d, target), "the row is unchanged")
	r.Revision = 1
	g, err = Set(context.Background(), d, r)
	require.NoError(t, err)
	assert.Equal(t, 2, g.Revision)
	assert.Equal(t, "two", g.Goal)
	assert.Equal(t, "owner_phone", g.UpdatedBy)
}

func TestGoalSet_EmptyRefused(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	for name, r := range map[string]SetRequest{
		"empty goal":     {Goal: " ", Criteria: []string{"a"}},
		"no criteria":    {Goal: "g", Criteria: []string{}},
		"blank criteria": {Goal: "g", Criteria: []string{"  "}},
	} {
		r.TargetID, r.By = target, "owner_ui"
		_, err := Set(context.Background(), d, r)
		require.ErrorIs(t, err, ErrEmpty, name)
	}
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_goals`))
}

func TestGoalSet_TrimsAndDropsBlank(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	r := SetRequest{TargetID: target, Goal: "  " + strings.Repeat("ж", 500) + "\n", Criteria: []string{" a ", "", "b"}, By: "owner_ui"}
	g, err := Set(context.Background(), d, r)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("ж", 500), g.Goal)
	assert.Equal(t, []string{"a", "b"}, texts(g))

	r.Revision = 1
	for name, change := range map[string]func(*SetRequest){
		"501-rune goal":      func(r *SetRequest) { r.Goal = strings.Repeat("ж", 501) },
		"301-rune criterion": func(r *SetRequest) { r.Criteria = []string{strings.Repeat("ж", 301)} },
		"13 criteria":        func(r *SetRequest) { r.Criteria = strings.Split("a b c d e f g h i j k l m", " ") },
	} {
		bad := r
		change(&bad)
		_, err := Set(context.Background(), d, bad)
		require.Error(t, err, name)
	}
	assert.Equal(t, g, get(t, d, target))
}

func TestGoalSet_RefusesDuplicate(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	before := mustSet(t, d, target, 0, "x")
	r := SetRequest{TargetID: target, Goal: "g", Criteria: []string{"a", "a ", "b"}, By: "owner_ui", Revision: 1}
	_, err := Set(context.Background(), d, r)
	require.ErrorIs(t, err, ErrDuplicateCriterion)
	assert.Equal(t, "Criterion repeats: a", err.Error())
	assert.Equal(t, before, get(t, d, target))
	r.Criteria = []string{"a", "A"}
	_, err = Set(context.Background(), d, r)
	require.NoError(t, err)
}

func TestGoalSet_KeepsVerdictOfUnchangedCriterion(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	first := mustSet(t, d, target, 0, "b", "a")
	a := first.Criteria[1]
	judge(t, d, a.ID, "met")
	exec(t, d, `DELETE FROM watchman_criterion_events`)

	g := mustSet(t, d, target, 1, "a", "c")
	require.Equal(t, []string{"a", "c"}, texts(g))
	assert.Equal(t, a.ID, g.Criteria[0].ID, "the row is kept, moved")
	assert.Equal(t, "met", g.Criteria[0].Verdict)
	assert.Equal(t, []Evidence{{Kind: "commit", Ref: "abc", Label: "fix"}}, g.Criteria[0].Evidence)
	assert.NotNil(t, g.Criteria[0].JudgedAt)
	assert.Equal(t, "open", g.Criteria[1].Verdict)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_criterion_events`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_criterion_events
		WHERE target_id = ? AND criterion_id = ? AND verdict = 'open' AND by = 'owner_edit'`, target, g.Criteria[1].ID))
}

// A removed criterion's id is never given to a new one: its history would
// show under the new text.
func TestGoalSet_NeverReusesCriterionID(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	removed := mustSet(t, d, target, 0, "a", "b").Criteria[1].ID
	mustSet(t, d, target, 1, "a")
	g := mustSet(t, d, target, 2, "a", "c")
	assert.Greater(t, g.Criteria[1].ID, removed)
}

func TestGoalSet_ClearsReachedAt(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	mustSet(t, d, target, 0, "a")
	exec(t, d, `UPDATE watchman_goals SET reached_at = '2026-12-10T08:00:00Z'`)
	require.NotNil(t, get(t, d, target).ReachedAt)
	assert.Nil(t, mustSet(t, d, target, 1, "a").ReachedAt)
}

func TestWATCHMAN07_EditResetsVerdict(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	g := mustSet(t, d, target, 0, "a")
	assert.Equal(t, testNow.Add(2*time.Minute), *g.JudgeDueAt)
	judge(t, d, g.Criteria[0].ID, "met")
	exec(t, d, `UPDATE watchman_goals SET judge_due_at = NULL`)
	exec(t, d, `DELETE FROM watchman_criterion_events`)

	g = mustSet(t, d, target, 1, "a, edited")
	c := g.Criteria[0]
	assert.Equal(t, "open", c.Verdict)
	assert.Empty(t, c.Why)
	assert.Empty(t, c.Evidence)
	assert.Nil(t, c.JudgedAt)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_criterion_events WHERE criterion_id = ? AND by = 'owner_edit' AND verdict = 'open'`, c.ID))
	assert.Equal(t, testNow.Add(2*time.Minute), *g.JudgeDueAt)

	early := testNow.Add(time.Minute)
	exec(t, d, `UPDATE watchman_goals SET judge_due_at = ?`, early.Format(time.RFC3339))
	assert.Equal(t, early, *mustSet(t, d, target, 2, "a again").JudgeDueAt, "an earlier due stays")
}

func TestMarkJudgeDue_NeverLater(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	mark := func(now time.Time) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return MarkJudgeDue(tx, target, now) }))
	}
	mark(testNow) // no goal row: a no-op
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_goals`))
	mustSet(t, d, target, 0, "a")
	mark(testNow.Add(time.Minute))
	assert.Equal(t, testNow.Add(2*time.Minute), *get(t, d, target).JudgeDueAt, "an earlier due stays")
	mark(testNow.Add(-time.Minute))
	assert.Equal(t, testNow.Add(time.Minute), *get(t, d, target).JudgeDueAt, "a later one moves to now + 2 min")
}

func TestConversationFor_OnePerTarget(t *testing.T) {
	d, wb := board(t)
	conv := func(target int64) (id int64) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			id, err = ConversationFor(tx, target)
			return err
		}))
		return id
	}
	one, two := newTarget(t, d, wb, 0), newTarget(t, d, wb, 0)
	id := conv(one)
	assert.Equal(t, id, conv(one))
	assert.NotEqual(t, id, conv(two))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_conversations WHERE context_type = 'watchman_goal' AND context_id = ?`, one))
}
