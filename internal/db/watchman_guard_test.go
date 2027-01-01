package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var wmGuardNow = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

func wmGuardCall(session int64, key string) GuardCall {
	return GuardCall{WorkbenchID: 1, SessionID: session, TargetID: 3, Key: key, Text: "make deploy", Branch: "feature/x",
		Question: "unreadable — Bash: make deploy", Limit: "unreadable"}
}

// wmGuardAnswer leases check id and answers it.
func wmGuardAnswer(t *testing.T, d *DB, id int64, allow bool, o WatchmanOutcome, now time.Time) {
	t.Helper()
	it, err := d.leaseAnyWatchmanItem(now, time.Minute, func(it WatchmanItem) bool { return it.ID == id })
	require.NoError(t, err)
	require.NotNil(t, it)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		ok, err := d.AnswerGuardCheckTx(tx, id, *it.LeaseUntil, allow, o, now)
		require.True(t, ok)
		return err
	}))
}

// wmGuardCheck queues a check of the call and answers it.
func wmGuardCheck(t *testing.T, d *DB, session int64, key string, allow bool, reason string, now time.Time) int64 {
	t.Helper()
	id, inserted, err := d.QueueGuardCheck(wmGuardCall(session, key), now)
	require.NoError(t, err)
	require.True(t, inserted)
	wmGuardAnswer(t, d, id, allow, WatchmanOutcome{Rationale: reason}, now)
	return id
}

func wmGuardItem(t *testing.T, d *DB, id int64) *WatchmanItem {
	t.Helper()
	it, err := scanWatchmanItem(d.QueryRow(`SELECT `+watchmanItemCols+` FROM watchman_items WHERE id = ?`, id))
	require.NoError(t, err)
	return it
}

func wmTakePass(t *testing.T, d *DB, session int64, by string, now time.Time, keys ...string) GuardState {
	t.Helper()
	s, err := d.TakeGuardPass(session, keys, by, now)
	require.NoError(t, err)
	return s
}

func TestTakeGuardPass_OnceAndExact(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id := wmGuardCheck(t, d, 5, "k1", true, "", wmGuardNow)
	in := wmGuardNow.Add(29 * time.Minute)
	none := GuardState{}
	assert.Equal(t, none, wmTakePass(t, d, 5, "watchman", in, "k2"), "another call")
	assert.Equal(t, none, wmTakePass(t, d, 6, "watchman", in, "k1"), "another session")
	assert.Equal(t, none, wmTakePass(t, d, 5, "owner", in, "k1"), "Watchman's pass is not the owner's")
	assert.Equal(t, none, wmTakePass(t, d, 5, "watchman", in), "no key")
	assert.Equal(t, none, wmTakePass(t, d, 5, "watchman", in, ""), "an empty key is no call")
	assert.Equal(t, none, wmTakePass(t, d, 5, "watchman", wmGuardNow.Add(31*time.Minute), "k1"), "minute 31")
	require.Nil(t, wmGuardItem(t, d, id).PassUsedAt)
	assert.Equal(t, GuardState{Passed: true}, wmTakePass(t, d, 5, "watchman", in, "k0", "k1"), "any of the keys")
	require.True(t, wmGuardItem(t, d, id).PassUsedAt.Equal(in))
	assert.Equal(t, none, wmTakePass(t, d, 5, "watchman", in, "k1"), "a second use")

	_, err := d.TakeGuardPass(0, []string{"k1"}, "watchman", in)
	require.Error(t, err)
	_, err = d.TakeGuardPass(5, []string{"k1"}, "phone", in)
	require.Error(t, err)
}

// The owner's pass is his alone, and his stop's text goes with its use.
func TestTakeGuardPass_OwnersPass(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "k1", GuardText: "git push origin main"}, wmGuardNow))
	_, err := d.Exec(`UPDATE watchman_items SET pass_by = 'owner', pass_until = ?, owner_done_at = ?`,
		wmTime(wmGuardNow.Add(30*time.Minute)), wmTime(wmGuardNow))
	require.NoError(t, err)
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, "watchman", wmGuardNow, "k1"), "a check never takes the owner's pass")
	assert.Equal(t, GuardState{Passed: true}, wmTakePass(t, d, 5, "owner", wmGuardNow, "k1"))
	assert.Empty(t, wmGuardItem(t, d, 1).GuardText)
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, "owner", wmGuardNow, "k1"))
}

func TestTakeGuardPass_TwoAtOnceOneWins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard.db")
	var handles [2]*DB
	for i := range handles {
		d, err := Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		handles[i] = d
	}
	wmTestWorkbench(t, handles[0], 1)
	for n := range 10 {
		key := fmt.Sprintf("k%d", n)
		wmGuardCheck(t, handles[0], 5, key, true, "", wmGuardNow.Add(time.Duration(n)*time.Hour))
		at := wmGuardNow.Add(time.Duration(n)*time.Hour + time.Minute)
		var states [2]GuardState
		var errs [2]error
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, d := range handles {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				states[i], errs[i] = d.TakeGuardPass(5, []string{key}, "watchman", at)
			}()
		}
		close(start)
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		require.NotEqual(t, states[0].Passed, states[1].Passed, "exactly one takes the pass: %+v", states)
	}
}

func TestTakeGuardPass_OlderUnusedPassStillCounts(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	allowed := wmGuardCheck(t, d, 5, "k1", true, "", wmGuardNow)
	wmGuardCheck(t, d, 5, "k1", false, "It deletes data.", wmGuardNow.Add(time.Minute))
	at := wmGuardNow.Add(2 * time.Minute)
	assert.Equal(t, GuardState{Passed: true}, wmTakePass(t, d, 5, "watchman", at, "k1"))
	assert.NotNil(t, wmGuardItem(t, d, allowed).PassUsedAt)
	assert.Equal(t, GuardState{Refused: "It deletes data."}, wmTakePass(t, d, 5, "watchman", at, "k1"), "then the newest item")
}

func TestTakeGuardPass_OpenAndRefused(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
	require.NoError(t, err)
	assert.Equal(t, GuardState{Open: id}, wmTakePass(t, d, 5, "watchman", wmGuardNow.Add(2*time.Hour), "k1"))
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, "owner", wmGuardNow, "k1"), "a check is no state of the owner's stop")
	at := wmGuardNow.Add(2 * time.Hour)
	wmGuardAnswer(t, d, id, false, WatchmanOutcome{Rationale: "Use the staging script."}, at)
	assert.Equal(t, GuardState{Refused: "Use the staging script."}, wmTakePass(t, d, 5, "watchman", at.Add(29*time.Minute), "k1"))
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, "watchman", at.Add(31*time.Minute), "k1"), "an old refusal is checked again")

	// A refusal without a stored reason is still a refusal.
	bare := wmGuardCheck(t, d, 5, "k2", false, "", wmGuardNow)
	assert.NotEmpty(t, wmTakePass(t, d, 5, "watchman", wmGuardNow, "k2").Refused)
	_, err = d.Exec(`UPDATE watchman_items SET error = 'model unavailable' WHERE id = ?`, bare)
	require.NoError(t, err)
	assert.Equal(t, "Watchman could not check this. Do it another way.", wmTakePass(t, d, 5, "watchman", wmGuardNow, "k2").Refused)

	// A rewrite and an owner's stop are no answer to a check.
	require.NoError(t, d.RecordGuardRewrite(wmGuardCall(5, "k3"), wmGuardNow))
	require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "k4"}, wmGuardNow))
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, "watchman", wmGuardNow, "k3"))
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, "watchman", wmGuardNow, "k4"))
}

// The hook asks on every stopped call: finding no pass takes no write lock.
func TestTakeGuardPass_NothingFoundTakesNoWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard.db")
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wmTestWorkbench(t, d, 1)
	wmGuardCheck(t, d, 5, "k1", false, "No.", wmGuardNow)
	hook, err := OpenExistingRW(path, time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = hook.Close() })
	writer, err := d.Begin()
	require.NoError(t, err)
	defer func() { _ = writer.Rollback() }()
	_, err = writer.Exec(`UPDATE projects SET name = 'held' WHERE id = 1`)
	require.NoError(t, err)
	s, err := hook.TakeGuardPass(5, []string{"k1"}, "watchman", wmGuardNow)
	require.NoError(t, err)
	assert.Equal(t, GuardState{Refused: "No."}, s)
}

func TestQueueGuardCheck_Limits(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	count := func() int { return countRows(t, d, `SELECT COUNT(*) FROM watchman_items`) }
	// An owner's stop and a rewrite are no checks.
	for range 30 {
		require.NoError(t, d.RecordGuardRewrite(wmGuardCall(5, "r"), wmGuardNow))
		require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "o"}, wmGuardNow))
	}
	base := count()
	first := int64(0)
	for i := range 5 {
		id, inserted, err := d.QueueGuardCheck(wmGuardCall(5, fmt.Sprintf("k%d", i)), wmGuardNow)
		require.NoError(t, err)
		require.True(t, inserted)
		if i == 0 {
			first = id
		}
	}
	id, inserted, err := d.QueueGuardCheck(wmGuardCall(5, "k0"), wmGuardNow)
	require.NoError(t, err, "the open call is no new check")
	assert.False(t, inserted)
	assert.Equal(t, first, id)
	_, _, err = d.QueueGuardCheck(wmGuardCall(5, "k5"), wmGuardNow)
	require.ErrorIs(t, err, ErrTooManyChecks)
	assert.Equal(t, base+5, count(), "nothing stored")
	_, inserted, err = d.QueueGuardCheck(wmGuardCall(6, "k5"), wmGuardNow)
	require.NoError(t, err)
	assert.True(t, inserted, "another session has its own limit")

	it := wmGuardItem(t, d, first)
	assert.Equal(t, []any{"guard", "guard", "queued", "", int64(5), int64(3)}, []any{it.Kind, it.RefKind, it.State, it.Outcome, it.SessionID, it.TargetID})
	assert.Equal(t, []string{"k0", "make deploy", "feature/x", "unreadable", "unreadable — Bash: make deploy"},
		[]string{it.GuardKey, it.GuardText, it.GuardBranch, it.ParkReason, it.Question})

	// 30 in an hour, all answered; an hour after the first ones there is room.
	at := wmGuardNow.Add(24 * time.Hour)
	for i := range 30 {
		wmGuardCheck(t, d, 7, fmt.Sprintf("h%d", i), i%2 == 0, "", at.Add(time.Duration(i)*time.Minute))
	}
	before := count()
	_, _, err = d.QueueGuardCheck(wmGuardCall(7, "h30"), at.Add(59*time.Minute))
	require.ErrorIs(t, err, ErrTooManyChecks)
	assert.Equal(t, before, count())
	_, inserted, err = d.QueueGuardCheck(wmGuardCall(7, "h30"), at.Add(61*time.Minute))
	require.NoError(t, err)
	assert.True(t, inserted)
}

// Without a session the open check has no unique row, and without a key it
// is no call: both are refused.
func TestGuardItems_NeedASessionAndAKey(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	_, _, err := d.QueueGuardCheck(wmGuardCall(0, "k"), wmGuardNow)
	require.Error(t, err)
	_, _, err = d.QueueGuardCheck(wmGuardCall(5, ""), wmGuardNow)
	require.Error(t, err)
	require.Error(t, d.RecordGuardRewrite(wmGuardCall(0, "k"), wmGuardNow))
	require.Error(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, GuardKey: "k"}, wmGuardNow))
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_items`))
}

func TestAnswerGuardCheck_EmptiesTheText(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	allowed := wmGuardItem(t, d, wmGuardCheck(t, d, 5, "k1", true, "It only builds.", wmGuardNow))
	assert.Empty(t, allowed.GuardText)
	assert.Equal(t, []string{"done", "answered", "allow", "watchman", "It only builds.", "unreadable"},
		[]string{allowed.State, allowed.Outcome, allowed.Choice, allowed.PassBy, allowed.Rationale, allowed.ParkReason})
	require.NotNil(t, allowed.PassUntil)
	assert.True(t, allowed.PassUntil.Equal(wmGuardNow.Add(30*time.Minute)), "the pass counts from the answer")
	refused := wmGuardItem(t, d, wmGuardCheck(t, d, 5, "k2", false, "No.", wmGuardNow))
	assert.Empty(t, refused.GuardText)
	assert.Equal(t, []string{"done", "answered", "deny", ""}, []string{refused.State, refused.Outcome, refused.Choice, refused.PassBy})
	assert.Nil(t, refused.PassUntil)

	require.NoError(t, d.RecordGuardRewrite(wmGuardCall(5, "k3"), wmGuardNow))
	rewrite, err := d.WatchmanItemByRef("guard", 3, "guard")
	require.NoError(t, err)
	assert.Equal(t, []string{"done", "answered", "rewrite", "", "k3"},
		[]string{rewrite.State, rewrite.Outcome, rewrite.Choice, rewrite.GuardText, rewrite.GuardKey})

	read := wmGuardNow.Add(time.Minute)
	pr := &GuardPR{Repo: "acme/app", Number: 48, Method: "squash", Title: "Billing", Head: "abc", Moved: true, ReadAt: &read, Tries: 2, Error: "e"}
	require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "k4", GuardText: "gh pr merge 48",
		GuardBranch: "feature/x", MergePR: pr, PushRefs: `{"remote":"origin"}`}, wmGuardNow))
	stop, err := d.WatchmanItemByRef("guard", 4, "guard")
	require.NoError(t, err)
	assert.Equal(t, []string{"parked", "k4", "gh pr merge 48", "feature/x", `{"remote":"origin"}`},
		[]string{stop.Outcome, stop.GuardKey, stop.GuardText, stop.GuardBranch, stop.PushRefs}, "the owner's stop keeps the text")
	assert.Equal(t, pr, stop.MergePR)
}

func TestAnswerGuardCheck_NeedsItsLeaseAndAGuardItem(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
	require.NoError(t, err)
	answer := func(id int64, lease time.Time, allow bool, o WatchmanOutcome) (ok bool, err error) {
		err = d.WithTx(func(tx *sql.Tx) error {
			ok, err = d.AnswerGuardCheckTx(tx, id, lease, allow, o, wmGuardNow)
			return err
		})
		return ok, err
	}
	ok, err := answer(id, wmGuardNow, true, WatchmanOutcome{})
	require.NoError(t, err)
	assert.False(t, ok, "not leased")
	assert.Equal(t, "make deploy", wmGuardItem(t, d, id).GuardText)
	ok, err = answer(404, wmGuardNow, true, WatchmanOutcome{})
	require.NoError(t, err)
	assert.False(t, ok, "gone")

	it, err := d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, wmAll)
	require.NoError(t, err)
	_, err = answer(id, *it.LeaseUntil, true, WatchmanOutcome{Error: "model unavailable"})
	require.Error(t, err, "a check that failed is never an allow")
	assert.Equal(t, "deciding", wmGuardItem(t, d, id).State)

	ask := wmQueueAsk(t, d, 9)
	_, err = answer(ask, wmGuardNow, true, WatchmanOutcome{})
	require.Error(t, err)
}

// Only a parked guard item waits for the owner; an answered one is no
// decision of the twin's for him to judge or count.
func TestGuardAnswersNeverWaitForTheOwner(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	allowed := wmGuardCheck(t, d, 5, "k1", true, "", wmGuardNow)
	refused := wmGuardCheck(t, d, 5, "k2", false, "No.", wmGuardNow)
	require.NoError(t, d.RecordGuardRewrite(wmGuardCall(5, "k3"), wmGuardNow))
	failed := wmGuardCheck(t, d, 5, "k4", false, "", wmGuardNow)
	_, err := d.Exec(`UPDATE watchman_items SET error = 'model unavailable' WHERE id = ?`, failed)
	require.NoError(t, err)
	for _, clause := range []string{WatchmanWaitingClause, WatchmanTwinDecisionSQL, WatchmanDecidedClause} {
		assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_items WHERE `+clause), clause)
	}
	s := wmJournalSummary(t, d, time.UTC)
	assert.Equal(t, []int{0, 0, 0}, []int{s.Waiting, s.Decided, s.Unsure}, "the Inbox entry")
	for _, id := range []int64{allowed, refused, failed} {
		for _, verdict := range []string{"ok", "corrected"} {
			r, err := d.WatchmanItemFeedback(t.Context(), id, verdict, "x", "", wmGuardNow)
			require.NoError(t, err)
			assert.Equal(t, WatchmanFeedbackResult{}, r)
		}
	}
	// Not even a feedback written past the predicate is learned.
	_, err = d.Exec(`UPDATE watchman_items SET feedback = 'ok', feedback_at = ?`, wmTime(wmGuardNow))
	require.NoError(t, err)
	rows, err := d.WatchmanJournalFeedback(1, nil, false, 50)
	require.NoError(t, err)
	assert.Empty(t, rows)

	require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "k5"}, wmGuardNow))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_items WHERE `+WatchmanWaitingClause))
	assert.Equal(t, 1, wmJournalSummary(t, d, time.UTC).Waiting)

	titles := map[string]string{}
	q, err := d.Query(`SELECT guard_key, ` + WatchmanShownChoiceSQL + ` FROM watchman_items`)
	require.NoError(t, err)
	defer q.Close()
	for q.Next() {
		var key, title string
		require.NoError(t, q.Scan(&key, &title))
		titles[key] = title
	}
	require.NoError(t, q.Err())
	assert.Equal(t, map[string]string{"k1": "Command allowed once", "k2": "Command refused",
		"k3": "Command sent back to rewrite", "k4": "Command not checked", "k5": ""}, titles)
}

// A permission prompt Go sent back is a command that was handled, as a guard
// item is: nobody judges, counts or learns it, and it starts no night. The
// model's own allow or deny stays a decision.
func TestPermissionSentBackIsNoDecision(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	add := func(choice, errText, at string) int64 {
		res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, question, choice, error, unsure, created_at)
			VALUES (1, 4, 'permission', 'permission', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), 'done', 'answered', 'Bash: ls', ?, ?, 1, ?)`, choice, errText, at)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	sent := []int64{add("rewrite", "", "2026-12-20T02:00:00Z"), add("rewrite", "it changed", "2026-12-20T02:01:00Z")}
	count := func(clause string) int {
		return countRows(t, d, `SELECT COUNT(*) FROM watchman_items WHERE `+clause)
	}
	for _, clause := range []string{WatchmanWaitingClause, WatchmanTwinDecisionSQL, WatchmanDecidedClause, watchmanStartsNightClause} {
		assert.Zero(t, count(clause), clause)
	}
	for _, id := range sent {
		r, err := d.WatchmanItemFeedback(t.Context(), id, "ok", "", "", wmGuardNow)
		require.NoError(t, err)
		assert.Equal(t, WatchmanFeedbackResult{}, r)
		var title string
		require.NoError(t, d.QueryRow(`SELECT `+WatchmanShownChoiceSQL+` FROM watchman_items WHERE id = ?`, id).Scan(&title))
		assert.Equal(t, "Command sent back to rewrite", title)
	}

	add("deny", "", "2026-12-18T02:00:00Z")
	add("allow", "", "2026-12-18T02:01:00Z")
	for _, clause := range []string{WatchmanTwinDecisionSQL, WatchmanDecidedClause, watchmanStartsNightClause} {
		assert.Equal(t, 2, count(clause), clause)
	}
	s := wmJournalSummary(t, d, time.UTC)
	assert.Equal(t, []int{0, 2, 2}, []int{s.Waiting, s.Decided, s.Unsure})
	assert.Equal(t, 17, s.NightStart.Day(), "the night of the model's decisions, not of the prompts sent back")

	// Not even a feedback written past the predicate is learned.
	_, err := d.Exec(`UPDATE watchman_items SET feedback = 'ok', feedback_at = ?`, wmTime(wmGuardNow))
	require.NoError(t, err)
	rows, err := d.WatchmanJournalFeedback(1, nil, false, 50)
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	for _, r := range rows {
		assert.NotContains(t, sent, r.ID)
	}
}

// The phone knows a prompt that was sent back by its choice, or by the title
// the feed puts there (WatchmanTwinDecision).
func TestPermissionSentBack_SameOnThePhone(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "WatchtowerInterface", "Sources", "WatchtowerInterface", "Watchman", "WatchmanTwinDecision.swift"))
	require.NoError(t, err)
	d := openTestDB(t)
	var title string
	require.NoError(t, d.QueryRow(`SELECT `+WatchmanShownChoiceSQL+`
		FROM (SELECT 'permission' AS kind, 'answered' AS outcome, 'rewrite' AS choice, '' AS error)`).Scan(&title))
	assert.Contains(t, string(src), `sentBackChoices: Set<String> = ["rewrite", "`+title+`"]`)
}

// The Desktop shows the same title for the same choice (WatchmanItem.guardTitle).
func TestGuardTitles_SameOnTheDesktop(t *testing.T) {
	d := openTestDB(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "WatchtowerDesktop", "Sources", "WatchtowerCore", "Models", "WatchmanItem.swift"))
	require.NoError(t, err)
	title := func(choice, errText string) string {
		var out string
		require.NoError(t, d.QueryRow(`SELECT `+WatchmanShownChoiceSQL+`
			FROM (SELECT 'guard' AS kind, 'answered' AS outcome, ? AS choice, ? AS error)`, choice, errText).Scan(&out))
		require.NotEmpty(t, out)
		return `"` + out + `"`
	}
	for _, line := range []string{
		`case "allow": ` + title("allow", ""),
		`case "rewrite": ` + title("rewrite", ""),
		`default: errorText.isEmpty ? ` + title("deny", "") + ` : ` + title("deny", "model unavailable"),
	} {
		assert.Contains(t, string(src), line)
	}
}

// The Mac stores the state of a correction nobody confirmed as this sentence,
// and Go tells the phone from it: the two never drift apart (#3033).
func TestWatchmanCorrectionUnconfirmed_SameOnTheDesktop(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "WatchtowerDesktop", "Sources", "WatchtowerCore", "Models", "WatchmanItem.swift"))
	require.NoError(t, err)
	assert.Contains(t, string(src), `"`+WatchmanCorrectionUnconfirmed+`"`)
	assert.True(t, WatchmanCorrectionMayHaveGone(WatchmanCorrectionUnconfirmed))
	assert.True(t, WatchmanCorrectionMayHaveGone("the line to session 3 was cut off and may be in its prompt"))
	for _, surelyNotSent := range []string{"", "its session is not running on this Mac", "the line to session 3 was refused"} {
		assert.False(t, WatchmanCorrectionMayHaveGone(surelyNotSent), surelyNotSent)
	}
}

// wmQueryPlan is the steps SQLite plans for query.
func wmQueryPlan(t *testing.T, d *DB, query string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	return plan
}

// The hook reads on every tool call: both reads search the call's index.
func TestTakeGuardPass_ReadsUseTheCallIndex(t *testing.T) {
	d := openTestDB(t)
	for _, keys := range [][]any{{"k1"}, {"k1", "k2"}} {
		call := append([]any{int64(5)}, keys...)
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{guardNewestSQL(len(keys)), call},
			{guardPassSQL(len(keys)), append(call[:len(call):len(call)], GuardByWatchman, wmTime(wmGuardNow))},
		} {
			plan := wmQueryPlan(t, d, q.sql, q.args...)
			require.NotEmpty(t, plan)
			assert.Contains(t, plan[0], "SEARCH watchman_items USING INDEX idx_watchman_items_guard_key (session_id=? AND guard_key=?)")
		}
	}
}

// A check or a rewrite alone starts no night: the Inbox entry keeps the last
// night's counts. A command parked to the owner does start one.
func TestWatchmanJournalSummary_CommandsStartNoNight(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	_, err := d.Exec(`UPDATE watchman_workbenches SET enabled_at = '2026-12-20T09:00:00Z'`)
	require.NoError(t, err)
	evening := wmGuardNow.Add(4 * time.Hour) // the next journal night
	require.NoError(t, d.RecordGuardRewrite(wmGuardCall(5, "k1"), evening))
	s := wmJournalSummary(t, d, time.UTC)
	require.NotNil(t, s)
	assert.True(t, s.NightStart.IsZero(), "commands only: no night yet")

	_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, unsure, created_at)
		VALUES (1, 'ask', 'ask', 9, 'done', 'answered', 1, ?)`, wmTime(wmGuardNow))
	require.NoError(t, err)
	wmGuardCheck(t, d, 5, "k2", false, "No.", evening)
	_, _, err = d.QueueGuardCheck(wmGuardCall(5, "k3"), evening)
	require.NoError(t, err)
	s = wmJournalSummary(t, d, time.UTC)
	assert.Equal(t, WatchmanNightStart(wmGuardNow, time.UTC), s.NightStart)
	assert.Equal(t, wmGuardNow, s.UpdatedAt)
	assert.Equal(t, []int{0, 1, 1}, []int{s.Waiting, s.Decided, s.Unsure})

	require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "k4"}, evening))
	s = wmJournalSummary(t, d, time.UTC)
	assert.Equal(t, WatchmanNightStart(evening, time.UTC), s.NightStart)
	assert.Equal(t, 1, s.Waiting)
}

// Of the leasable items at most one check is taken at a time.
func TestLeaseWatchmanItem_OneCheckAtATime(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	first, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
	require.NoError(t, err)
	second, _, err := d.QueueGuardCheck(wmGuardCall(6, "k1"), wmGuardNow)
	require.NoError(t, err)
	it, err := d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, wmAll)
	require.NoError(t, err)
	require.Equal(t, first, it.ID)
	it, err = d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, wmAll)
	require.NoError(t, err)
	require.Nil(t, it, "a check is being decided")
	ask := wmQueueAsk(t, d, 9)
	it, err = d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, wmAll)
	require.NoError(t, err)
	require.Equal(t, ask, it.ID)
	// A lease that ran out holds no place: the one not tried yet is taken, alone.
	later := wmGuardNow.Add(2 * time.Minute)
	it, err = d.leaseAnyWatchmanItem(later, time.Hour, wmAll)
	require.NoError(t, err)
	require.Equal(t, second, it.ID)
	it, err = d.leaseAnyWatchmanItem(later, time.Minute, func(it WatchmanItem) bool { return it.ID == first })
	require.NoError(t, err)
	require.Nil(t, it)
}

// Failures count per session since the last check that worked; those left out,
// rewrites and the owner's stops are neither.
func TestGuardChecksFailed_InARow(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	at, n := wmGuardNow, 0
	answer := func(session int64, allow bool, errText string) {
		t.Helper()
		n++
		at = at.Add(3 * time.Minute)
		id, _, err := d.QueueGuardCheck(wmGuardCall(session, fmt.Sprint("k", n)), at)
		require.NoError(t, err)
		wmGuardAnswer(t, d, id, allow, WatchmanOutcome{Error: errText}, at)
	}
	want := func(failed int) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			got, err := d.GuardChecksFailedTx(tx, 5, "learning")
			assert.Equal(t, failed, got)
			return err
		}))
	}
	want(0)
	answer(5, false, "x")
	answer(5, false, "learning")
	answer(6, false, "x")
	answer(6, true, "")
	require.NoError(t, d.RecordGuardRewrite(wmGuardCall(5, "r"), at))
	require.NoError(t, d.ParkWatchmanGuard(WatchmanItem{WorkbenchID: 1, SessionID: 5}, at))
	answer(5, false, "y")
	want(2)
	answer(5, false, "")
	want(0)
	answer(5, false, "x")
	want(1)
}

func TestMoveGuardPass(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	id := wmGuardCheck(t, d, 5, "k1", true, "", wmGuardNow)
	end := wmGuardNow.Add(GuardPassFor)
	move := func(from, to time.Time) bool {
		t.Helper()
		ok, err := d.MoveGuardPass(id, from, to)
		require.NoError(t, err)
		return ok
	}
	assert.False(t, move(end.Add(time.Second), end.Add(time.Hour)), "moved meanwhile")
	assert.True(t, move(end, end.Add(time.Hour)))
	assert.True(t, wmTakePass(t, d, 5, GuardByWatchman, end.Add(time.Minute), "k1").Passed)
	assert.False(t, move(end.Add(time.Hour), end.Add(2*time.Hour)), "used")

	stop := WatchmanItem{WorkbenchID: 1, SessionID: 5, GuardKey: "k2"}
	require.NoError(t, d.ParkWatchmanGuard(stop, wmGuardNow))
	_, err := d.Exec(`UPDATE watchman_items SET pass_by = 'owner', pass_until = ? WHERE guard_key = 'k2'`, wmTime(end))
	require.NoError(t, err)
	require.NoError(t, d.QueryRow(`SELECT id FROM watchman_items WHERE guard_key = 'k2'`).Scan(&id))
	assert.False(t, move(end, end.Add(time.Hour)), "the owner's pass is his")
}

// A check whose session finished, is being deleted or is gone ends in upkeep
// and loses its text, unless its worker still holds it; a living session's
// stays, taken back or not (WATCHMAN-04).
func TestCloseStaleGuardChecks(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	ids := map[int64]int64{}
	for _, s := range []int64{5, 6, 7, 8} {
		if s != 8 { // 8 is gone
			_, err := d.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id) VALUES (?, 1, 'claude', 'acme', '/tmp/acme', ?)`, s, fmt.Sprint("sid-", s))
			require.NoError(t, err)
		}
		id, _, err := d.QueueGuardCheck(wmGuardCall(s, "k1"), wmGuardNow)
		require.NoError(t, err)
		ids[s] = id
	}
	parked := WatchmanItem{WorkbenchID: 1, SessionID: 8, Question: "force push", GuardKey: "k2", GuardText: "git push -f", ParkReason: "x"}
	require.NoError(t, d.ParkWatchmanGuard(parked, wmGuardNow))
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-25T09:00:00.000Z' WHERE id = 6`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-25T09:00:00.000Z' WHERE id = 7`)
	require.NoError(t, err)
	it, err := d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, func(it WatchmanItem) bool { return it.ID == ids[6] })
	require.NoError(t, err)
	require.NotNil(t, it)

	n, err := d.CloseStaleGuardChecks(wmGuardNow)
	require.NoError(t, err)
	assert.EqualValues(t, 2, n)
	assert.Equal(t, "deciding", wmGuardItem(t, d, ids[6]).State, "its worker still holds it")
	n, err = d.CloseStaleGuardChecks(wmGuardNow.Add(2 * time.Minute))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "its lease ran out")
	for _, s := range []int64{6, 7, 8} {
		got := wmGuardItem(t, d, ids[s])
		assert.Equal(t, []string{"done", "superseded", ""}, []string{got.State, got.Outcome, got.GuardText}, "session %d", s)
		assert.NotNil(t, got.DecidedAt)
		assert.Nil(t, got.LeaseUntil)
	}
	live := wmGuardItem(t, d, ids[5])
	assert.Equal(t, []string{"queued", "make deploy"}, []string{live.State, live.GuardText})
	var text string
	require.NoError(t, d.QueryRow(`SELECT guard_text FROM watchman_items WHERE guard_key = 'k2'`).Scan(&text))
	assert.Equal(t, "git push -f", text, "the owner's item is no open check")
}

// A check that was tried goes behind the checks that wait, but behind none
// that cannot be taken.
func TestLeaseWatchmanItem_TriedCheckGoesLast(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	tried, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
	require.NoError(t, err)
	other, _, err := d.QueueGuardCheck(wmGuardCall(6, "k1"), wmGuardNow)
	require.NoError(t, err)
	lease := func(at time.Time, eligible func(WatchmanItem) bool) *WatchmanItem {
		t.Helper()
		it, err := d.leaseAnyWatchmanItem(at, time.Minute, eligible)
		require.NoError(t, err)
		require.NotNil(t, it)
		return it
	}
	requeue := func(it *WatchmanItem) {
		t.Helper()
		ok, err := d.RequeueWatchmanItem(it.ID, *it.LeaseUntil, wmGuardNow, "x", 0, OwnerMergeAsk{}, wmGuardNow)
		require.NoError(t, err)
		require.True(t, ok)
	}
	it := lease(wmGuardNow, wmAll)
	require.Equal(t, tried, it.ID)
	requeue(it)
	it = lease(wmGuardNow, func(it WatchmanItem) bool { return it.ID != other })
	require.Equal(t, tried, it.ID, "the other one cannot be taken")
	requeue(it)
	it = lease(wmGuardNow, wmAll)
	require.Equal(t, other, it.ID)
	requeue(it)
	require.Equal(t, other, lease(wmGuardNow, wmAll).ID, "tried less often")
	// Its worker died: that try counts too, and the older one is next.
	require.Equal(t, tried, lease(wmGuardNow.Add(2*time.Minute), wmAll).ID)
}

// A refusal of the moment is not remembered: the same call is checked anew. An
// ordinary failure is, and only the owner's typing is no failed check.
func TestGuardOwnerRefusals(t *testing.T) {
	for errText, tc := range map[string]struct {
		refused bool
		failed  int
	}{GuardOwnerUnread: {false, 1}, GuardOwnerWriting: {false, 0}, "the model failed": {true, 1}} {
		t.Run(errText, func(t *testing.T) {
			d := openTestDB(t)
			wmTestWorkbench(t, d, 1)
			id, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
			require.NoError(t, err)
			wmGuardAnswer(t, d, id, false, WatchmanOutcome{Error: errText}, wmGuardNow)
			state := wmTakePass(t, d, 5, GuardByWatchman, wmGuardNow.Add(time.Minute), "k1")
			assert.Equal(t, tc.refused, state.Refused != "")
			assert.Zero(t, state.Open)
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				n, err := d.GuardChecksFailedTx(tx, 5, "learning")
				assert.Equal(t, tc.failed, n)
				return err
			}))
		})
	}
}

// Only what the owner does himself settles a lost conversation, not a stop the
// agent went on without.
func TestOwnerLinesGone_SettledByTheOwnerOnly(t *testing.T) {
	later := wmGuardNow.Add(time.Minute)
	for name, tc := range map[string]struct {
		end  func(d *DB, tx *sql.Tx, id int64) error
		want bool
	}{
		"waits": {func(*DB, *sql.Tx, int64) error { return nil }, false},
		"the agent went on": {func(d *DB, tx *sql.Tx, id int64) error {
			_, err := d.SettleGuardStopTx(tx, id, later)
			return err
		}, false},
		"not allowed": {func(d *DB, tx *sql.Tx, id int64) error {
			_, err := d.DenyGuardStopTx(tx, id, later)
			return err
		}, true},
		"allowed": {func(d *DB, tx *sql.Tx, id int64) error {
			_, err := d.AllowGuardStopTx(tx, id, "k1", later)
			return err
		}, true},
		"allowed, ran out unused": {func(d *DB, tx *sql.Tx, id int64) error {
			if _, err := d.AllowGuardStopTx(tx, id, "k1", later); err != nil {
				return err
			}
			return d.ReturnGuardStopTx(tx, id, "Allow it?", later.Add(2*time.Hour))
		}, true},
		"allowed, then the agent went on": {func(d *DB, tx *sql.Tx, id int64) error {
			if _, err := d.AllowGuardStopTx(tx, id, "k1", later); err != nil {
				return err
			}
			_, err := d.SettleGuardStopTx(tx, id, later.Add(time.Hour))
			return err
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wmTestWorkbench(t, d, 1)
			wmSession(t, d, 5, 1, "claude", nil, false)
			id, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
			require.NoError(t, err)
			it, err := d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, func(it WatchmanItem) bool { return it.ID == id })
			require.NoError(t, err)
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				ok, err := d.LeaveGuardCheckTx(tx, id, *it.LeaseUntil, "make deploy", WatchmanOutcome{ParkReason: "it is gone", Error: OwnerLinesGone}, wmGuardNow)
				require.True(t, ok)
				return err
			}))
			left := wmGuardItem(t, d, id)
			assert.Equal(t, []string{"parked", "it is gone", OwnerLinesGone, "Bash: make deploy", "make deploy"},
				[]string{left.Outcome, left.ParkReason, left.Error, left.Question, left.GuardText})
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return tc.end(d, tx, id) }))
			got, err := d.OwnerLinesGoneSettled(context.Background(), 5, wmGuardNow)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// leftCheck is a check of k1 in session 5 that was left to the owner.
func leftCheck(t *testing.T, d *DB) int64 {
	t.Helper()
	id, _, err := d.QueueGuardCheck(wmGuardCall(5, "k1"), wmGuardNow)
	require.NoError(t, err)
	it, err := d.leaseAnyWatchmanItem(wmGuardNow, time.Minute, func(it WatchmanItem) bool { return it.ID == id })
	require.NoError(t, err)
	require.NotNil(t, it)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		ok, err := d.LeaveGuardCheckTx(tx, id, *it.LeaseUntil, "make deploy", WatchmanOutcome{ParkReason: "it is gone", Error: OwnerLinesGone}, wmGuardNow)
		require.True(t, ok)
		return err
	}))
	return id
}

// The owner's no stands for the same call as any refusal does, and is known
// after that. It ends what Watchman has for the call, a check being decided
// too; so does his yes, which is for one run.
func TestOwnersAnswerToAGuardStop_SameCall(t *testing.T) {
	at := wmGuardNow.Add(time.Minute)
	for name, allow := range map[string]bool{"no": false, "yes": true} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wmTestWorkbench(t, d, 1)
			stop := leftCheck(t, d)
			var open [3]int64
			for i, c := range []GuardCall{wmGuardCall(5, "k1"), wmGuardCall(5, "k2"), wmGuardCall(6, "k1")} {
				var err error
				open[i], _, err = d.QueueGuardCheck(c, at)
				require.NoError(t, err)
			}
			_, err := d.leaseAnyWatchmanItem(at, time.Minute, func(it WatchmanItem) bool { return it.ID == open[0] })
			require.NoError(t, err)
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				if allow {
					_, err := d.AllowGuardStopTx(tx, stop, "k1", at)
					return err
				}
				_, err := d.DenyGuardStopTx(tx, stop, at)
				return err
			}))
			assert.Equal(t, "superseded", wmGuardItem(t, d, open[0]).Outcome)
			assert.Empty(t, wmGuardItem(t, d, open[0]).GuardText)
			assert.Equal(t, "queued", wmGuardItem(t, d, open[1]).State, "another call")
			assert.Equal(t, "queued", wmGuardItem(t, d, open[2]).State, "another session")

			no, err := d.OwnerRefusedGuardCall(context.Background(), 5, "k1")
			require.NoError(t, err)
			state := wmTakePass(t, d, 5, GuardByWatchman, at.Add(GuardPassFor-time.Minute), "k1")
			if allow {
				assert.Nil(t, no)
				assert.Equal(t, GuardState{}, state)
				return
			}
			require.NotNil(t, no)
			assert.True(t, no.Equal(at))
			assert.Equal(t, GuardState{Refused: GuardOwnerRefused}, state)
			assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, GuardByWatchman, at.Add(GuardPassFor), "k1"))
			assert.Equal(t, GuardState{}, wmTakePass(t, d, 5, GuardByOwner, at, "k1"), "an owner's action asks him again")
		})
	}
}

// A pass Watchman gave before does not outlive the owner's no.
func TestDenyGuardStop_EndsWatchmansPass(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	stop := leftCheck(t, d)
	wmGuardCheck(t, d, 5, "k1", true, "", wmGuardNow)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { _, err := d.DenyGuardStopTx(tx, stop, wmGuardNow); return err }))
	assert.False(t, wmTakePass(t, d, 5, GuardByWatchman, wmGuardNow.Add(time.Minute), "k1").Passed)
}
