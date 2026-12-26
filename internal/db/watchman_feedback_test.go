package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cases of WatchtowerDesktop/Tests/Core/WatchmanFeedbackQueriesTests.swift
// (testOKWritesOnce, testCorrectStoresTextOnce, testOnlyTwinDecisionsTakeFeedback):
// the phone's writer and the Desktop's take the same items, store the same
// columns and refuse the same second write.

var (
	wmFeedbackFirst  = time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)
	wmFeedbackSecond = time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
)

func wmFeedbackItem(t *testing.T, d *DB, kind, outcome, state string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at)
		VALUES (1, 4, ?, 'session', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), ?, ?, 'Which cache?', 'Global', '2026-11-17T02:00:00Z')`,
		kind, state, outcome)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func wmFeedbackRow(t *testing.T, d *DB, id int64) (feedback, text string, at *string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT feedback, feedback_text, feedback_at FROM watchman_items WHERE id = ?`, id).Scan(&feedback, &text, &at))
	return feedback, text, at
}

func TestWatchmanItemFeedback_OKWritesOnce(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id := wmFeedbackItem(t, d, "ask", "answered", "done")
	ctx := context.Background()
	r, err := d.WatchmanItemFeedback(ctx, id, "ok", "ignored", "", wmFeedbackFirst)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFeedbackResult{Wrote: true, Feedback: "ok", Judgeable: true}, r)
	r, err = d.WatchmanItemFeedback(ctx, id, "ok", "", "", wmFeedbackSecond)
	require.NoError(t, err)
	assert.False(t, r.Wrote)
	r, err = d.WatchmanItemFeedback(ctx, id, "corrected", "Global", "", wmFeedbackSecond)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFeedbackResult{Feedback: "ok", Judgeable: true}, r, "the first judgement stands; the second learns what it is")
	fb, text, at := wmFeedbackRow(t, d, id)
	assert.Equal(t, "ok", fb)
	assert.Empty(t, text)
	require.NotNil(t, at)
	assert.Equal(t, "2026-11-17T08:00:00Z", *at)
}

func TestWatchmanItemFeedback_CorrectStoresTextOnce(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id := wmFeedbackItem(t, d, "ask", "answered", "done")
	ctx := context.Background()
	_, err := d.WatchmanItemFeedback(ctx, id, "corrected", "  \n ", "", wmFeedbackFirst)
	require.ErrorIs(t, err, ErrWatchmanFeedbackBlank)
	fb, _, _ := wmFeedbackRow(t, d, id)
	require.Empty(t, fb, "a blank correction writes nothing")
	r, err := d.WatchmanItemFeedback(ctx, id, "corrected", "  Global, one window for all.\n", "", wmFeedbackFirst)
	require.NoError(t, err)
	assert.True(t, r.Wrote)
	r, err = d.WatchmanItemFeedback(ctx, id, "corrected", "Other", "", wmFeedbackSecond)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFeedbackResult{Feedback: "corrected", Text: "Global, one window for all.", Judgeable: true}, r)
	r, err = d.WatchmanItemFeedback(ctx, id, "ok", "", "", wmFeedbackSecond)
	require.NoError(t, err)
	assert.False(t, r.Wrote)
	fb, text, at := wmFeedbackRow(t, d, id)
	assert.Equal(t, "corrected", fb)
	assert.Equal(t, "Global, one window for all.", text)
	assert.Equal(t, "2026-11-17T08:00:00Z", *at)
}

// The phone that judged is stored with the judgement, so the Mac's courier
// asks that phone's typing grant before it types the correction (#2732 H3); a
// later refused write leaves it.
func TestWatchmanItemFeedback_StoresTheSendingDevice(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id := wmFeedbackItem(t, d, "ask", "answered", "done")
	ctx := context.Background()
	_, err := d.WatchmanItemFeedback(ctx, id, "corrected", "Global", "phone-a", wmFeedbackFirst)
	require.NoError(t, err)
	_, err = d.WatchmanItemFeedback(ctx, id, "corrected", "Other", "phone-b", wmFeedbackSecond)
	require.NoError(t, err)
	var device string
	require.NoError(t, d.QueryRow(`SELECT feedback_device FROM watchman_items WHERE id = ?`, id).Scan(&device))
	assert.Equal(t, "phone-a", device)
}

func TestWatchmanItemFeedback_OnlyTwinDecisions(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	ctx := context.Background()
	for _, c := range []struct{ kind, outcome, state string }{
		{"ask", "parked", "done"}, {"ask", "handed", "done"}, {"ask", "owner_first", "done"}, {"ask", "superseded", "done"},
		{"check", "answered", "done"}, {"ask", "", "deciding"}, {"merge", "merged", "done"},
	} {
		id := wmFeedbackItem(t, d, c.kind, c.outcome, c.state)
		for _, verdict := range []string{"ok", "corrected"} {
			r, err := d.WatchmanItemFeedback(ctx, id, verdict, "x", "", wmFeedbackFirst)
			require.NoError(t, err)
			assert.Equal(t, WatchmanFeedbackResult{}, r, "%+v %s", c, verdict)
		}
		fb, _, _ := wmFeedbackRow(t, d, id)
		assert.Empty(t, fb, "%+v", c)
	}
	approved := wmFeedbackItem(t, d, "review_code", "approved", "done")
	r, err := d.WatchmanItemFeedback(ctx, approved, "ok", "", "", wmFeedbackFirst)
	require.NoError(t, err)
	assert.True(t, r.Wrote)
}

func TestWatchmanItemFeedback_GoneAndUnknownVerdict(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	r, err := d.WatchmanItemFeedback(context.Background(), 404, "ok", "", "", wmFeedbackFirst)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFeedbackResult{Gone: true}, r)
	_, err = d.WatchmanItemFeedback(context.Background(), 404, "maybe", "", "", wmFeedbackFirst)
	require.Error(t, err)
}

// The phone's writer takes the very items the Desktop's OK and Correct… take:
// the predicate of WatchmanFeedbackQueries.swift, word for word.
func TestWatchmanItemFeedback_SamePredicateAsTheDesktop(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "WatchtowerDesktop", "Sources", "WatchtowerCore", "Database", "Queries", "WatchmanFeedbackQueries.swift"))
	require.NoError(t, err)
	flat := strings.Join(strings.Fields(string(src)), " ")
	// The Swift builds it through one indirection: the undecided line takes judgeableSQL, and judgeableSQL is the predicate.
	assert.Contains(t, flat, `undecidedTwinDecision = "id = ? AND feedback = '' AND \(judgeableSQL)"`)
	assert.Contains(t, flat, `judgeableSQL = """ `+WatchmanTwinDecisionSQL+` """`)
}

// 00229's down drops both columns it adds, and its up brings them back.
func TestMigration00229_UpDown(t *testing.T) {
	d := openTestDB(t)
	const cols = `SELECT COUNT(*) FROM pragma_table_info('watchman_items') WHERE name IN ('feedback_device', 'correction_problem')`
	assert.Equal(t, 2, countRows(t, d, cols))
	require.NoError(t, gooseDownTo(d.DB, "migrations", 228))
	assert.Zero(t, countRows(t, d, cols))
	require.NoError(t, gooseUpTo(d.DB, "migrations", 229))
	assert.Equal(t, 2, countRows(t, d, cols))
}
