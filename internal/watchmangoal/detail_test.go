package watchmangoal

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func history(t *testing.T, d *db.DB, target int64) (map[int64][]CriterionEvent, int64) {
	t.Helper()
	var h map[int64][]CriterionEvent
	var drafted int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		h, drafted, err = HistoryTx(context.Background(), tx, target)
		return err
	}))
	return h, drafted
}

// A goal handed over from the target's draft notes it on its criteria's
// first History row; a later edit's new criterion is the owner's own.
func TestHistory_DraftedFromTheTarget(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", target)
	deps, _ := fakeDeps(d)
	r := request(s)
	r.TargetID, r.DraftedFrom, r.Criteria = target, target, []string{"a", "b"}
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	_, err = Set(context.Background(), d, SetRequest{TargetID: target, Goal: "ship it", Criteria: []string{"a", "c"}, By: "owner_ui",
		Revision: res.Goal.Revision, DraftedFrom: target})
	require.NoError(t, err)
	g, err := Get(context.Background(), d, target)
	require.NoError(t, err)
	h, drafted := history(t, d, target)
	assert.Equal(t, target, drafted)
	require.Len(t, h[g.Criteria[0].ID], 1)
	assert.Equal(t, CriterionEvent{At: h[g.Criteria[0].ID][0].At, Verdict: "open", By: "owner_edit", DraftedFrom: target}, h[g.Criteria[0].ID][0])
	assert.Zero(t, h[g.Criteria[1].ID][0].DraftedFrom, "an edit of a goal is never a draft")
}

// A typed goal, a draft for another target (stale) and a draft for a
// session without a target note nothing.
func TestHistory_NotDrafted(t *testing.T) {
	d, wb := board(t)
	deps, _ := fakeDeps(d)
	typed := newTarget(t, d, wb, 0)
	r := request(newSession(t, d, wb, "claude", typed))
	r.TargetID = typed
	_, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	other := newTarget(t, d, wb, 0)
	stale := newTarget(t, d, wb, 0)
	r = request(newSession(t, d, wb, "claude", stale))
	r.TargetID, r.DraftedFrom = stale, other
	_, err = HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	r = request(newSession(t, d, wb, "claude", 0))
	r.DraftedFrom = other
	loose, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	require.True(t, loose.TargetCreated)
	for _, target := range []int64{typed, stale, loose.TargetID} {
		_, drafted := history(t, d, target)
		assert.Zero(t, drafted, "target %d", target)
	}
	r.DraftedFrom = -1
	require.Error(t, r.Validate())
}

// The judge's rows follow; a long History keeps its first row and the newest.
func TestHistory_JudgeRowsAndCap(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	g, err := setAt(d, SetRequest{TargetID: target, Goal: "ship it", Criteria: []string{"a"}, By: "owner_ui", DraftedFrom: target}, testNow)
	require.NoError(t, err)
	id := g.Criteria[0].ID
	at := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	for i := range historyMax + 5 {
		exec(t, d, `INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, why, evidence, by)
			VALUES (?, ?, ?, 'met', ?, '[{"kind":"target","ref":"9","label":"drafted"}]', 'judge')`,
			target, id, at.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), "why "+string(rune('a'+i)))
	}
	h, drafted := history(t, d, target)
	assert.Equal(t, target, drafted)
	require.Len(t, h[id], historyMax)
	assert.Equal(t, target, h[id][0].DraftedFrom)
	assert.Equal(t, "why "+string(rune('a'+historyMax+4)), h[id][historyMax-1].Why)
	assert.Equal(t, "why "+string(rune('a'+6)), h[id][1].Why)
	for _, e := range h[id][1:] {
		assert.Zero(t, e.DraftedFrom, "the judge's evidence is never a draft mark")
	}
}

// decisionLine plants a finished item of session s and its line in target's
// Watchman chat.
func decisionLine(t *testing.T, d *db.DB, wb, s, target int64, kind, outcome, feedback string) (item, message int64) {
	t.Helper()
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, feedback, question, choice, created_at, decided_at)
		VALUES (?, ?, ?, ?, 'session', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), 'done', ?, ?, 'Which cache?', 'Global', '2026-12-10T08:00:00Z', '2026-12-10T08:01:00Z')`,
		wb, s, target, kind, outcome, feedback)
	require.NoError(t, err)
	item, err = res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		conv, err := ConversationFor(tx, target)
		if err != nil {
			return err
		}
		return tx.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key) VALUES (?, 'assistant', 'line', 1, ?) RETURNING id`,
			conv, db.WatchmanItemChatKey(item)).Scan(&message)
	}))
	return item, message
}

func decisions(t *testing.T, d *db.DB, target int64, limit int) []Decision {
	t.Helper()
	var out []Decision
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		out, err = DecisionsTx(context.Background(), tx, target, limit)
		return err
	}))
	return out
}

func TestDecisions_LinesWithTheirFeedback(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", target)
	answered, line := decisionLine(t, d, wb, s, target, "ask", "answered", "")
	corrected, _ := decisionLine(t, d, wb, s, target, "review_code", "changes", "corrected")
	exec(t, d, `UPDATE watchman_items SET feedback_text = 'Keep it local' WHERE id = ?`, corrected)
	merged, _ := decisionLine(t, d, wb, s, target, "merge", "merged", "")
	gone, _ := decisionLine(t, d, wb, s, target, "ask", "answered", "")
	exec(t, d, `DELETE FROM watchman_items WHERE id = ?`, gone)
	other := newTarget(t, d, wb, 0)
	decisionLine(t, d, wb, s, other, "ask", "answered", "")
	exec(t, d, `INSERT INTO chat_messages (conversation_id, role, text, created_at) SELECT id, 'assistant', 'a reply', 2 FROM chat_conversations WHERE context_id = ?`,
		target)

	got := decisions(t, d, target, 50)
	require.Len(t, got, 3, "the line of a gone item, another goal's and a chat reply are not decisions")
	assert.Equal(t, merged, got[0].ItemID)
	assert.False(t, got[0].Judgeable, "a merge takes no feedback")
	assert.Equal(t, Decision{ItemID: corrected, MessageID: got[1].MessageID, SessionID: s, Kind: "review_code", Outcome: "changes",
		Question: "Which cache?", Choice: "Global", DecidedAt: time.Date(2026, 12, 10, 8, 1, 0, 0, time.UTC), Feedback: "corrected",
		Text: "Keep it local", Judgeable: true}, got[1])
	assert.Equal(t, Decision{ItemID: answered, MessageID: line, SessionID: s, Kind: "ask", Outcome: "answered", Question: "Which cache?",
		Choice: "Global", DecidedAt: time.Date(2026, 12, 10, 8, 1, 0, 0, time.UTC), Judgeable: true}, got[2])
	assert.Len(t, decisions(t, d, target, 1), 1)
	assert.Empty(t, decisions(t, d, newTarget(t, d, wb, 0), 50))
}

// A sheet the draft filled where the owner typed one more criterion: only the
// criteria the draft wrote carry the draft mark (DraftedCriteria); a request
// without the list (an older client) marks every new criterion as before.
func TestHistory_DraftedOnlyTheDraftsCriteria(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	g, err := setAt(d, SetRequest{TargetID: target, Goal: "ship it", Criteria: []string{"a", "typed"}, By: "owner_ui",
		DraftedFrom: target, DraftedCriteria: []string{" a ", "gone"}}, testNow)
	require.NoError(t, err)
	h, drafted := history(t, d, target)
	assert.Equal(t, target, drafted)
	assert.Equal(t, target, h[g.Criteria[0].ID][0].DraftedFrom)
	assert.Zero(t, h[g.Criteria[1].ID][0].DraftedFrom, "a criterion the owner typed is not the draft's")

	old := newTarget(t, d, wb, 0)
	g, err = setAt(d, SetRequest{TargetID: old, Goal: "ship it", Criteria: []string{"a", "b"}, By: "owner_ui", DraftedFrom: old}, testNow)
	require.NoError(t, err)
	h, _ = history(t, d, old)
	for _, c := range g.Criteria {
		assert.Equal(t, old, h[c.ID][0].DraftedFrom, "criterion %q", c.Text)
	}

	none := newTarget(t, d, wb, 0)
	_, err = setAt(d, SetRequest{TargetID: none, Goal: "ship it", Criteria: []string{"typed"}, By: "owner_ui",
		DraftedFrom: none, DraftedCriteria: []string{}}, testNow)
	require.NoError(t, err)
	_, drafted = history(t, d, none)
	assert.Zero(t, drafted, "an empty list marks nothing")
}
