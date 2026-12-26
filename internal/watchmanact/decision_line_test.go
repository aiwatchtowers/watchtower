package watchmanact

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

func setGoalOn(t *testing.T, d *db.DB, target int64, criteria ...string) {
	t.Helper()
	_, err := watchmangoal.Set(context.Background(), d, watchmangoal.SetRequest{TargetID: target, Goal: "Ship it", Criteria: criteria, By: "owner_ui"})
	require.NoError(t, err)
}

type note struct{ conv, text, role, key, turn string }

func notes(t *testing.T, d *db.DB) []note {
	t.Helper()
	rows, err := d.Query(`SELECT c.context_type || ':' || c.context_id, m.text, m.role, m.client_key, m.turn_id
		FROM chat_messages m JOIN chat_conversations c ON c.id = m.conversation_id ORDER BY m.id`)
	require.NoError(t, err)
	defer rows.Close()
	var out []note
	for rows.Next() {
		var n note
		require.NoError(t, rows.Scan(&n.conv, &n.text, &n.role, &n.key, &n.turn))
		out = append(out, n)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestDecisionLine_Inserted(t *testing.T) {
	e := newTwinEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	_, item := e.question("Which database?")
	require.Equal(t, 1, e.run())
	it := e.item(item)
	require.Equal(t, "done", it.State)
	require.Equal(t, OutcomeAnswered, it.Outcome)
	got := notes(t, e.db)
	require.Len(t, got, 1)
	assert.Equal(t, "watchman_goal:1", got[0].conv)
	assert.Equal(t, "assistant", got[0].role)
	assert.Equal(t, db.WatchmanItemChatKey(item), got[0].key, "the mark the OK and the filters read")
	assert.Empty(t, got[0].turn, "no turn's row")
	assert.Contains(t, got[0].text, "Which database?")
	assert.Contains(t, got[0].text, strings.TrimSpace(it.Choice))

	require.NoError(t, InsertDecisionLine(context.Background(), e.db, item))
	assert.Len(t, notes(t, e.db), 1, "one line per item")
}

// An ask filed without target_id still gets its line when its session is
// bound to a target with a goal.
func TestDecisionLine_FromTheSessionsTarget(t *testing.T) {
	e := newTwinEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	_, err := e.db.Exec(`CREATE TRIGGER no_chat BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'later'); END`)
	e.must(err)
	_, item := e.question("Which database?")
	require.Equal(t, 1, e.run())
	_, err = e.db.Exec(`DROP TRIGGER no_chat`)
	e.must(err)
	_, err = e.db.Exec(`UPDATE watchman_items SET target_id = NULL WHERE id = ?`, item)
	e.must(err)
	require.Zero(t, e.item(item).TargetID)
	require.Empty(t, notes(t, e.db))

	require.NoError(t, InsertDecisionLine(context.Background(), e.db, item))
	got := notes(t, e.db)
	require.Len(t, got, 1)
	assert.Equal(t, db.WatchmanItemChatKey(item), got[0].key)
	assert.Contains(t, got[0].text, "Which database?")
}

// #2732 fix round 3: a session being deleted routes no note — its target is
// not read through it (PROJ-17).
func TestDecisionLine_NotThroughASessionBeingDeleted(t *testing.T) {
	e := newTwinEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	_, err := e.db.Exec(`CREATE TRIGGER no_chat BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'later'); END`)
	e.must(err)
	_, item := e.question("Which database?")
	require.Equal(t, 1, e.run())
	_, err = e.db.Exec(`DROP TRIGGER no_chat`)
	e.must(err)
	_, err = e.db.Exec(`UPDATE watchman_items SET target_id = NULL WHERE id = ?`, item)
	e.must(err)
	require.Empty(t, notes(t, e.db))
	res, err := e.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T09:00:00Z'
		WHERE id = (SELECT session_id FROM watchman_items WHERE id = ?)`, item)
	e.must(err)
	n, err := res.RowsAffected()
	e.must(err)
	require.Equal(t, int64(1), n, "the item's session is marked for deletion")

	require.NoError(t, InsertDecisionLine(context.Background(), e.db, item))
	assert.Empty(t, notes(t, e.db))
}

func TestDecisionLine_SkippedWithoutGoal(t *testing.T) {
	e := newTwinEnv(t)
	_, item := e.question("Which database?")
	require.Equal(t, 1, e.run())
	require.Equal(t, "done", e.item(item).State)
	assert.Empty(t, notes(t, e.db))
	var convs int
	e.must(e.db.QueryRow(`SELECT count(*) FROM chat_conversations`).Scan(&convs))
	assert.Zero(t, convs)
}

func TestDecisionLine_InsertFailureIgnored(t *testing.T) {
	e := newTwinEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	_, err := e.db.Exec(`CREATE TRIGGER no_chat BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'full'); END`)
	e.must(err)
	ask, item := e.question("Which database?")
	require.Equal(t, 1, e.run())
	assert.Equal(t, "done", e.item(item).State)
	assert.Equal(t, OutcomeAnswered, e.item(item).Outcome)
	status, _ := e.askAnswer(ask)
	assert.Equal(t, "answered", status)
}

// The daemon stops while the item is finished: the line is written anyway.
func TestDecisionLine_StoppingDaemonStillWrites(t *testing.T) {
	e := newTwinEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	_, item := e.question("Which database?")
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered', choice = 'SQLite' WHERE id = ?`, item)
	e.must(err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.twin.decided(ctx, item)
	assert.Len(t, notes(t, e.db), 1)
}

func TestDecisionLine_OnlyDecisions(t *testing.T) {
	for outcome, want := range map[string]bool{OutcomeMerged: true, OutcomeApproved: true, OutcomeHanded: true, "owner_first": false, "superseded": false, "overridden": false} {
		assert.Equal(t, want, decisionLine(db.WatchmanItem{Outcome: outcome, Question: "q"}) != "", outcome)
	}
	for _, owners := range []string{db.WatchmanMergedByOwner, db.WatchmanSettledByOwner, db.WatchmanMergedBySomeoneElse} {
		assert.Empty(t, decisionLine(db.WatchmanItem{Outcome: OutcomeMerged, Question: "q", Choice: "PR #7 into main", Rationale: owners}), owners)
	}
	assert.NotEmpty(t, decisionLine(db.WatchmanItem{Outcome: OutcomeMerged, Question: "q", Choice: "PR #7 into main", Rationale: "merge commit abc"}))
	assert.Empty(t, decisionLine(db.WatchmanItem{Outcome: OutcomeParked, Question: "q"}))
	assert.NotEmpty(t, decisionLine(db.WatchmanItem{Outcome: OutcomeParked, Question: "q", Choice: "c"}))
	for _, choice := range []string{"allow", "deny", "rewrite"} {
		assert.Empty(t, decisionLine(db.WatchmanItem{Kind: "guard", Outcome: OutcomeAnswered, Question: "release — Bash: make deploy", Choice: choice}), choice)
	}
	assert.Empty(t, decisionLine(db.WatchmanItem{Kind: "permission", Outcome: OutcomeAnswered, Question: "Bash: rm -rf /tmp/x", Choice: "rewrite"}), "a prompt sent back")
	assert.NotEmpty(t, decisionLine(db.WatchmanItem{Kind: "permission", Outcome: OutcomeAnswered, Question: "Bash: go test", Choice: "deny"}), "the model's own deny")
}

// --- triggers ---------------------------------------------------------------

// settled clears the due mark Set left, as a judge run does at that time.
func settled(t *testing.T, d *db.DB, at time.Time) {
	t.Helper()
	_, err := d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL, judged_at = ?`, at.UTC().Format(time.RFC3339))
	require.NoError(t, err)
}

func dueAt(t *testing.T, d *db.DB, target int64) *time.Time {
	t.Helper()
	g, err := watchmangoal.Get(context.Background(), d, target)
	require.NoError(t, err)
	return g.JudgeDueAt
}

func subTarget(t *testing.T, d *db.DB, wb, parent int64, status string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id, status)
		VALUES ('Task', 'custom', 'project', '2026-12-01', '2026-12-01', 'chat', ?, ?, ?)`, wb, parent, status)
	require.NoError(t, err)
	id, _ := res.LastInsertId()
	return id
}

func wantDue(t *testing.T, d *db.DB, target int64) {
	t.Helper()
	due := dueAt(t, d, target)
	require.NotNil(t, due)
	assert.WithinDuration(t, time.Now().Add(2*time.Minute), *due, time.Minute)
}

func TestTrigger_SubTargetDoneMarksDue(t *testing.T) {
	e := newTwinEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	group := subTarget(t, e.db, e.wb, e.target, "todo")
	task := subTarget(t, e.db, e.wb, group, "todo")
	settled(t, e.db, time.Now())
	e.must(e.db.UpdateTargetStatus(int(task), "in_progress"))
	assert.Nil(t, dueAt(t, e.db, e.target), "a start is no trigger")
	e.must(e.db.UpdateTargetStatus(int(task), "done"))
	wantDue(t, e.db, e.target)

	// An earlier due time is kept.
	early := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	_, err := e.db.Exec(`UPDATE watchman_goals SET judge_due_at = ?`, early.Format(time.RFC3339))
	e.must(err)
	e.must(e.db.UpdateTargetStatus(int(subTarget(t, e.db, e.wb, e.target, "todo")), "done"))
	assert.Equal(t, early, dueAt(t, e.db, e.target).UTC())
}

func TestTrigger_ReviewRoundEndMarksDue(t *testing.T) {
	for _, to := range []string{"in_progress", "done"} {
		e := newTwinEnv(t)
		setGoalOn(t, e.db, e.target, "a")
		task := subTarget(t, e.db, e.wb, e.target, "in_progress")
		settled(t, e.db, time.Now())
		e.must(e.db.UpdateTargetStatus(int(task), "in_review"))
		assert.Nil(t, dueAt(t, e.db, e.target))
		e.must(e.db.UpdateTargetStatus(int(task), to))
		wantDue(t, e.db, e.target)
	}
}

func TestTrigger_AgentIdleNoOpenTaskMarksDue(t *testing.T) {
	e := newStallEnv(t)
	setGoalOn(t, e.db, e.target, "a")
	task := subTarget(t, e.db, e.wb, e.target, "in_progress")
	settled(t, e.db, stallT0.Add(-time.Hour))
	e.stop(stallT0)
	e.check(stallT0.Add(10 * time.Second))
	assert.Nil(t, dueAt(t, e.db, e.target), "a task is open")
	_, err := e.db.Exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, task)
	e.must(err)
	at := stallT0.Add(20 * time.Second)
	e.check(at)
	due := dueAt(t, e.db, e.target)
	require.NotNil(t, due)
	assert.Equal(t, at.Add(2*time.Minute).UTC(), due.UTC())

	// Judged after the stop: the same idle does not ask again, the next does.
	settled(t, e.db, at.Add(3*time.Minute))
	e.check(at.Add(4 * time.Minute))
	assert.Nil(t, dueAt(t, e.db, e.target))
	e.state("working", at.Add(5*time.Minute))
	e.check(at.Add(5 * time.Minute))
	assert.Nil(t, dueAt(t, e.db, e.target), "at work")
	e.stop(at.Add(6 * time.Minute))
	e.check(at.Add(6 * time.Minute))
	assert.NotNil(t, dueAt(t, e.db, e.target))
}

// --- the review context -----------------------------------------------------

func TestTwinReviewContext_CarriesNotMetWhy(t *testing.T) {
	situation := func(withGoal bool) (code, doc string) {
		e := newReviewEnv(t)
		e.decideFn = func(_ context.Context, it watchman.Item) (watchman.Decision, error) {
			if it.Category == watchman.CategoryReviewDoc {
				doc = it.Situation
			} else {
				code = it.Situation
			}
			return reviewDecision(ReviewChanges), nil
		}
		if withGoal {
			setGoalOn(t, e.db, e.target, "exports are covered", "fast", "pretty")
			_, err := e.db.Exec(`UPDATE watchman_criteria SET verdict = 'not_met', why = 'tests missing' WHERE pos = 0`)
			e.must(err)
			_, err = e.db.Exec(`UPDATE watchman_criteria SET verdict = 'met', why = 'quick enough' WHERE pos = 1`)
			e.must(err)
		}
		e.queueReview()
		askID, _ := e.reviewAsk(planDoc)
		e.specReview(askID, "done", "", specResult(t)) // a plan is filed with its review
		e.run()
		require.NotEmpty(t, code)
		require.NotEmpty(t, doc)
		return code, doc
	}
	const want = "The goal's criteria that were not met when last judged:\n- exports are covered: tests missing"
	code, doc := situation(true)
	plainCode, plainDoc := situation(false)
	assert.Contains(t, code, want)
	assert.Contains(t, doc, want)
	assert.NotContains(t, code+doc, "quick enough")
	assert.Equal(t, plainCode, strings.Replace(code, want+"\n\n", "", 1))
	assert.Equal(t, plainDoc, strings.Replace(doc, want+"\n\n", "", 1))
	assert.NotContains(t, plainCode+plainDoc, "criteria")
}
