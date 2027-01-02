package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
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
	exec(t, d, `UPDATE watchman_criteria SET uncheckable = 1`)
	exec(t, d, `UPDATE watchman_goals SET judge_due_at = NULL`)
	exec(t, d, `DELETE FROM watchman_criterion_events`)

	g = mustSet(t, d, target, 1, "a, edited")
	c := g.Criteria[0]
	assert.Equal(t, "open", c.Verdict)
	assert.Empty(t, c.Why)
	assert.Empty(t, c.Evidence)
	assert.Nil(t, c.JudgedAt)
	assert.False(t, c.Uncheckable)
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

// clearAt runs ClearTx in its own transaction.
func clearAt(d *db.DB, target int64, revision int) error {
	return d.WithTx(func(tx *sql.Tx) error {
		_, err := ClearTx(context.Background(), tx, target, revision)
		return err
	})
}

// chatWithDraft opens target's Watchman chat with one message and a queued
// draft, and returns the conversation and the draft's key.
func chatWithDraft(t *testing.T, d *db.DB, target int64) (conv int64, draft string) {
	t.Helper()
	conv = goalChat(t, d, target)
	say(t, d, conv, "t1", "user", "first goal", 1)
	draft = fmt.Sprintf("watchman_goal.%d.%d", target, conv)
	exec(t, d, `INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'next', 1)`, draft)
	return conv, draft
}

// TestGoalClear_DropsTheGoalsChat: one conversation per goal (mode spec
// §4) — taking a goal away ends its chat and drafts, as deleting the target
// does (trigger targets_watchman_chat_ad); a later goal starts a new chat.
func TestGoalClear_DropsTheGoalsChat(t *testing.T) {
	d, wb := board(t)
	target, other := newTarget(t, d, wb, 0), newTarget(t, d, wb, 0)
	g := mustSet(t, d, target, 0, "a")
	conv, draft := chatWithDraft(t, d, target)
	keptConv, keptDraft := chatWithDraft(t, d, other)
	// The Inbox setup's kept words are no chat's.
	exec(t, d, `INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES ('inbox_setup.draft', 'kept', 1)`)

	require.NoError(t, clearAt(d, target, g.Revision))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, conv))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, draft))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, keptConv), "another target's chat stays")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, keptDraft))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = 'inbox_setup.draft' AND text = 'kept'`))

	mustSet(t, d, target, 0, "b")
	next := goalChat(t, d, target)
	assert.NotEqual(t, conv, next, "a new goal starts its own chat")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, next))
}

// TestGoalClear_KeepsAChatOlderThanTheGoal: a Watchman chat opened before
// the goal (watchman_chat_start, a session armed with no goal) is not the
// goal's: taking the goal away keeps it, its messages and its draft.
func TestGoalClear_KeepsAChatOlderThanTheGoal(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	conv, draft := chatWithDraft(t, d, target)
	exec(t, d, `UPDATE chat_conversations SET created_at = ? WHERE id = ?`, float64(testNow.Add(-time.Hour).Unix()), conv)
	g := mustSet(t, d, target, 0, "a")

	require.NoError(t, clearAt(d, target, g.Revision))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, draft))
}

// TestGoalClear_FailureKeepsTheChat: a stale clear, or one that fails after
// the chat delete, leaves the chat as it was.
func TestGoalClear_FailureKeepsTheChat(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	g := mustSet(t, d, target, 0, "a")
	conv, draft := chatWithDraft(t, d, target)

	require.ErrorIs(t, clearAt(d, target, g.Revision+1), ErrStale)
	exec(t, d, `CREATE TRIGGER fail_cleared BEFORE INSERT ON watchman_cleared_goals BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	require.ErrorContains(t, clearAt(d, target, g.Revision), "disk full")

	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, draft))
	assert.Equal(t, g, get(t, d, target), "the goal stays too")
}

// TestGoalClear_ReturnsTheDeletedChats: ClearTx names the chats it deleted
// (the goal's), so its caller removes their file folders after the commit
// (#3014 F1); an older chat it keeps is not named.
func TestGoalClear_ReturnsTheDeletedChats(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	older, _ := chatWithDraft(t, d, target)
	exec(t, d, `UPDATE chat_conversations SET created_at = ? WHERE id = ?`, float64(testNow.Add(-time.Hour).Unix()), older)
	g := mustSet(t, d, target, 0, "a")
	var conv int64
	require.NoError(t, d.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('goal', 'watchman_goal', CAST(? AS TEXT), ?, ?) RETURNING id`, target, float64(testNow.Unix()), float64(testNow.Unix())).Scan(&conv))

	var convs []int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		convs, err = ClearTx(context.Background(), tx, target, g.Revision)
		return err
	}))
	assert.Equal(t, []int64{conv}, convs)

	g = mustSet(t, d, target, 0, "b")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		convs, err = ClearTx(context.Background(), tx, target, g.Revision)
		return err
	}))
	assert.Empty(t, convs, "a goal with no chat of its own names none")
}

// TestGoalShownTarget pins the rule of shownGoalTarget in
// WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/WatchmanGoalQueries.swift:
// under an armed target (the target itself or an ancestor), or when that
// goal is reached, the nearest target with a goal from the target up;
// otherwise the target itself.
func TestGoalShownTarget(t *testing.T) {
	d, wb := board(t)
	top := newTarget(t, d, wb, 0)
	mid := newTarget(t, d, wb, top)
	leaf := newTarget(t, d, wb, mid)
	shown := func(target int64) int64 {
		t.Helper()
		got, err := ShownGoalTarget(context.Background(), d, 0, target)
		require.NoError(t, err)
		return got
	}
	armTarget := func(id int64) {
		exec(t, d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-10T09:00:00Z', 'cli')`, id)
	}

	mustSet(t, d, top, 0, "a")
	assert.Equal(t, leaf, shown(leaf), "no armed target: the own target")
	exec(t, d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', 1, '2026-12-10T09:00:00Z', 'cli')`)
	assert.Equal(t, leaf, shown(leaf), "a session's own arming covers no target")

	armTarget(top)
	assert.Equal(t, top, shown(leaf), "an armed ancestor: its goal")
	assert.Equal(t, top, shown(top))
	mustSet(t, d, mid, 0, "b")
	assert.Equal(t, mid, shown(leaf), "the nearest goal from the target up")
	mustSet(t, d, leaf, 0, "c")
	assert.Equal(t, leaf, shown(leaf), "the own goal first")

	other := newTarget(t, d, wb, 0)
	armTarget(other)
	assert.Equal(t, other, shown(other), "armed, no goal on the way up: the own target")
	assert.Zero(t, shown(0))

	// Reaching the goal deletes its arming; the reached goal stays shown
	// (its Finish / New goal… card), on its target and under it.
	exec(t, d, `DELETE FROM watchman_arming WHERE scope = 'target' AND ref_id = ?`, top)
	exec(t, d, `DELETE FROM watchman_goals WHERE target_id IN (?, ?)`, leaf, mid)
	assert.Equal(t, leaf, shown(leaf), "neither armed nor reached: the own target")
	exec(t, d, `UPDATE watchman_goals SET reached_at = '2026-12-10T10:00:00Z' WHERE target_id = ?`, top)
	assert.Equal(t, top, shown(leaf), "a reached nearest goal: its goal")
	mustSet(t, d, mid, 0, "b")
	assert.Equal(t, leaf, shown(leaf), "only the nearest goal's reach counts")
	exec(t, d, `DELETE FROM watchman_goals WHERE target_id = ?`, mid)
	armTarget(top)

	exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, leaf, top) // a cycle ends the walk
	exec(t, d, `DELETE FROM watchman_goals WHERE target_id IN (?, ?)`, leaf, mid)
	assert.Equal(t, top, shown(leaf))
}

// A handed-over session that moved to a task under its goal still shows that
// goal and opens its chat; another session on the same task shows the task.
// testOwnRowKeepsTheGoalAfterAMove in WatchmanGoalPanelTests.swift takes the
// same steps.
func TestGoalShownTarget_OwnRowAfterAMove(t *testing.T) {
	ctx := context.Background()
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	mid := newTarget(t, d, wb, goal)
	task := newTarget(t, d, wb, mid)
	mustSet(t, d, goal, 0, "a")
	mine, other := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", task)
	arm(t, d, mine, "desktop")
	exec(t, d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, task, mine)
	shown := func(session int64) int64 {
		t.Helper()
		got, err := ShownGoalTarget(ctx, d, session, task)
		require.NoError(t, err)
		return got
	}

	assert.Equal(t, goal, shown(mine), "its own row: the goal above")
	assert.Equal(t, task, shown(other), "not handed over: the own target")
	_, err := OpenChat(ctx, d, mine, goal)
	assert.NoError(t, err)
	_, err = OpenChat(ctx, d, other, goal)
	assert.ErrorIs(t, err, ErrStale)

	mustSet(t, d, mid, 0, "b")
	assert.Equal(t, mid, shown(mine), "the nearest goal")
	exec(t, d, `DELETE FROM watchman_goals WHERE target_id = ?`, mid)

	exec(t, d, `DELETE FROM watchman_arming`)
	assert.Equal(t, task, shown(mine), "taken back: the own target")
	exec(t, d, `UPDATE watchman_goals SET reached_at = '2026-12-10T10:00:00Z' WHERE target_id = ?`, goal)
	assert.Equal(t, goal, shown(mine), "reached: as before")
	assert.Equal(t, goal, shown(other), "reached: as before")
}

// A sub-session on a task under the goal, covered by its parent's own row
// alone (the goal's target is not armed), shows the goal above.
// testSubSessionShowsTheGoalAboveItsTask in WatchmanGoalPanelTests.swift takes
// the same steps.
func TestGoalShownTarget_ThroughTheParent(t *testing.T) {
	ctx := context.Background()
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	task := newTarget(t, d, wb, goal)
	mustSet(t, d, goal, 0, "a")
	parent := newSession(t, d, wb, "claude", goal)
	arm(t, d, parent, "desktop")
	sub, other := newSubSession(t, d, wb, parent, task), newSession(t, d, wb, "claude", task)
	shown := func(session int64) int64 {
		t.Helper()
		got, err := ShownGoalTarget(ctx, d, session, task)
		require.NoError(t, err)
		return got
	}

	assert.Equal(t, goal, shown(sub), "with its parent: the goal above")
	assert.Equal(t, task, shown(other), "not handed over: the own target")
	exec(t, d, `DELETE FROM watchman_arming`)
	assert.Equal(t, task, shown(sub), "the parent taken back: the own target")
}
