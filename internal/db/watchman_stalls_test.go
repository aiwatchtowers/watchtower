package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWatchmanStall_RoundTrip(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	s := newTestSession(t, d, wb)

	st, err := d.WatchmanStall(s)
	require.NoError(t, err)
	require.Nil(t, st, "no row yet")

	stopped := time.Date(2026, 11, 21, 10, 0, 0, 123456789, time.UTC)
	ping := stopped.Add(3 * time.Minute)
	require.NoError(t, d.UpsertWatchmanStall(WatchmanStallRow{SessionID: s, StoppedAt: stopped, Pings: 1, LastPingAt: &ping,
		Head: "abc123", AsksSeen: 2}))
	st, err = d.WatchmanStall(s)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.True(t, st.StoppedAt.Equal(stopped), "nanoseconds kept")
	assert.Equal(t, 1, st.Pings)
	require.NotNil(t, st.LastPingAt)
	assert.True(t, st.LastPingAt.Equal(ping))
	assert.Equal(t, "abc123", st.Head)
	assert.Equal(t, 2, st.AsksSeen)
	assert.Nil(t, st.ParkedAt)

	parked := ping.Add(5 * time.Minute)
	st.Pings, st.ParkedAt = 3, &parked
	require.NoError(t, d.UpsertWatchmanStall(*st))
	st, err = d.WatchmanStall(s)
	require.NoError(t, err)
	assert.Equal(t, 3, st.Pings)
	require.NotNil(t, st.ParkedAt)
	assert.True(t, st.ParkedAt.Equal(parked))

	require.NoError(t, d.DeleteWatchmanStall(s))
	st, err = d.WatchmanStall(s)
	require.NoError(t, err)
	assert.Nil(t, st)
	require.NoError(t, d.DeleteWatchmanStall(s), "deleting no row is fine")
}

// Clearing the owed marker writes only the marker, only in the row that was
// read: none once the row is gone (the session armed again), and nothing in a
// later stop's row or in one that owes no restart.
func TestClearWatchmanStallRestarting(t *testing.T) {
	d := openTestDB(t)
	s := newTestSession(t, d, newTestWorkbench(t, d))
	stopped := time.Date(2026, 11, 21, 10, 0, 0, 123456789, time.UTC)
	ping := stopped.Add(-time.Minute)
	read := WatchmanStallRow{SessionID: s, StoppedAt: stopped, Pings: 3, LastPingAt: &ping, Head: "abc123", AsksSeen: 2,
		LastDelivery: WatchmanStallRestarting, RestartedFrom: 7}
	later, typed, moved := read, read, read
	later.StoppedAt = stopped.Add(time.Nanosecond)
	typed.LastDelivery = "typed"
	moved.Pings, moved.Head, moved.AsksSeen = 1, "def456", 4 // written since the read
	cleared := moved
	cleared.LastDelivery = ""
	for _, c := range []struct {
		name         string
		stored, want *WatchmanStallRow
	}{{"gone", nil, nil}, {"another stop", &later, &later}, {"no restart owed", &typed, &typed}, {"owed", &moved, &cleared}} {
		t.Run(c.name, func(t *testing.T) {
			require.NoError(t, d.DeleteWatchmanStall(s))
			if c.stored != nil {
				require.NoError(t, d.UpsertWatchmanStall(*c.stored))
			}
			require.NoError(t, d.ClearWatchmanStallRestarting(read))
			got, err := d.WatchmanStall(s)
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

// The stall counts go with the arming: a session taken back, finished or
// being deleted loses its row; one armed directly or under an armed target
// keeps it. A deleted session's row cascades.
func TestWatchmanStalls_PrunedWithArming(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, wb, "board item")
	armed := newTestSession(t, d, wb)
	underTarget := newTestSession(t, d, wb)
	taken := newTestSession(t, d, wb)
	finished := newTestSession(t, d, wb)
	deleting := newTestSession(t, d, wb)
	gone := newTestSession(t, d, wb)
	_, err := d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, underTarget)
	require.NoError(t, err)
	wmArmSession(t, d, armed)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	for _, s := range []int64{taken, finished, deleting, gone} {
		wmArmSession(t, d, s)
	}
	for _, s := range []int64{armed, underTarget, taken, finished, deleting, gone} {
		require.NoError(t, d.UpsertWatchmanStall(WatchmanStallRow{SessionID: s, StoppedAt: time.Now(), Pings: 1}))
	}
	_, err = d.DeleteWatchmanArming("session", taken)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, AgentStateStamp(time.Now()), finished)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, AgentStateStamp(time.Now()), deleting)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, gone)
	require.NoError(t, err)

	n, err := d.PruneWatchmanStalls()
	require.NoError(t, err)
	assert.EqualValues(t, 3, n, "taken back, finished, being deleted (the deleted one cascaded)")
	var left []int64
	rows, err := d.Query(`SELECT session_id FROM watchman_stalls ORDER BY session_id`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		left = append(left, id)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []int64{armed, underTarget}, left)
}

func stallItems(t *testing.T, d *DB, session int64) []WatchmanItem {
	t.Helper()
	rows, err := d.Query(`SELECT `+watchmanItemCols+` FROM watchman_items WHERE kind = 'stall' AND ref_id = ? ORDER BY id`, session)
	require.NoError(t, err)
	defer rows.Close()
	var out []WatchmanItem
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		require.NoError(t, err)
		out = append(out, *it)
	}
	require.NoError(t, rows.Err())
	return out
}

// A stall item is a finished park of ref ('session', S), unsure; one waits
// per session at a time, and one the owner marked done gives way to the next.
func TestInsertWatchmanStallItem_OnePerOpenStall(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, wb, "board item")
	s := newTestSession(t, d, wb)
	at := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	const reason = "The agent stopped and did not go on after 3 pings"

	require.NoError(t, d.InsertWatchmanStallItem(s, target, wb, reason, at))
	first := stallItems(t, d, s)
	require.Len(t, first, 1)
	const stuck = "The agent stopped and Watchman could not get a ping through for 9 minutes"
	require.NoError(t, d.InsertWatchmanStallItem(s, target, wb, stuck, at.Add(time.Hour)), "an open one: no second item")
	items := stallItems(t, d, s)
	require.Len(t, items, 1)
	assert.Equal(t, first[0].ID, items[0].ID, "the open item keeps its id")
	assert.Equal(t, stuck, items[0].ParkReason, "a re-park updates the reason")
	require.NoError(t, d.InsertWatchmanStallItem(s, target, wb, reason, at.Add(time.Hour)))
	items = stallItems(t, d, s)
	require.Len(t, items, 1)
	it := items[0]
	assert.Equal(t, "session", it.RefKind)
	assert.Equal(t, s, it.SessionID)
	assert.Equal(t, target, it.TargetID)
	assert.Equal(t, wb, it.WorkbenchID)
	assert.Equal(t, "done", it.State)
	assert.Equal(t, "parked", it.Outcome)
	assert.Equal(t, reason, it.ParkReason)
	assert.True(t, it.Unsure)
	assert.True(t, it.CreatedAt.Equal(at))
	require.NotNil(t, it.DecidedAt)
	assert.True(t, it.DecidedAt.Equal(at))
	done, err := d.WatchmanStallItemDone(s)
	require.NoError(t, err)
	assert.False(t, done)

	_, err = d.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE id = ?`, wmTime(at.Add(2*time.Hour)), it.ID)
	require.NoError(t, err)
	done, err = d.WatchmanStallItemDone(s)
	require.NoError(t, err)
	assert.True(t, done, "Mark done")

	later := at.Add(3 * time.Hour)
	require.NoError(t, d.InsertWatchmanStallItem(s, 0, wb, reason, later))
	items = stallItems(t, d, s)
	require.Len(t, items, 1, "the marked-done item gave way")
	assert.NotEqual(t, it.ID, items[0].ID)
	assert.True(t, items[0].CreatedAt.Equal(later))
	assert.Zero(t, items[0].TargetID)
	done, err = d.WatchmanStallItemDone(s)
	require.NoError(t, err)
	assert.False(t, done)
}

// ParkWatchmanStall writes the item and the parked row in one transaction
// that re-checks the arming: a session taken back gets neither.
func TestParkWatchmanStall_RechecksArming(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	s := newTestSession(t, d, wb)
	at := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	row := WatchmanStallRow{SessionID: s, StoppedAt: at.Add(-10 * time.Minute), Pings: 1, LastDelivery: "typed"}

	parked, err := d.ParkWatchmanStall(row, 0, wb, "reason", at)
	require.NoError(t, err)
	assert.False(t, parked, "not armed")
	assert.Empty(t, stallItems(t, d, s))
	st, err := d.WatchmanStall(s)
	require.NoError(t, err)
	assert.Nil(t, st)

	wmArmSession(t, d, s)
	parked, err = d.ParkWatchmanStall(row, 0, wb, "reason", at)
	require.NoError(t, err)
	assert.True(t, parked)
	items := stallItems(t, d, s)
	require.Len(t, items, 1)
	assert.Equal(t, "reason", items[0].ParkReason)
	st, err = d.WatchmanStall(s)
	require.NoError(t, err)
	require.NotNil(t, st.ParkedAt)
	assert.True(t, st.ParkedAt.Equal(at))
	assert.Equal(t, "typed", st.LastDelivery)
}

// A stall item waits for the owner (the Inbox count) until Mark done, and
// is never counted as a decision.
func TestWatchmanJournalSummary_StallWaitsUntilMarkDone(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	s := newTestSession(t, d, wb)
	at := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, d.InsertWatchmanStallItem(s, 0, wb, "The agent stopped and did not go on after 3 pings", at))

	summary := func() *WatchmanJournalSummary {
		t.Helper()
		var out *WatchmanJournalSummary
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			var err error
			out, err = WatchmanJournalSummaryTx(context.Background(), tx, time.UTC)
			return err
		}))
		require.NotNil(t, out)
		return out
	}
	got := summary()
	assert.Equal(t, 1, got.Waiting)
	assert.Zero(t, got.Decided)

	_, err := d.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE kind = 'stall'`, wmTime(at))
	require.NoError(t, err)
	got = summary()
	assert.Zero(t, got.Waiting, "Mark done")
	assert.Zero(t, got.Decided)
}

// 00212 rebuilds watchman_items with 'stall' in its kind CHECK: every row,
// column, index, the foreign key and the AUTOINCREMENT mark survive; an
// unknown kind is still refused. The Down drops the stall items and table.
func TestMigration00212_StallKindRebuildKeepsRows(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	_, err = raw.Exec(`PRAGMA foreign_keys = ON`)
	require.NoError(t, err)
	require.NoError(t, gooseUpTo(raw, "migrations", 211))
	_, err = raw.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id)
		VALUES (10, 1, 'claude', 'New session', '/tmp/acme', 'uuid')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome,
			attempts, question, choice, unsure, park_reason, cost_usd, created_at, decided_at, feedback, feedback_text, feedback_at,
			owner_done_at, correction_sent_at, moves)
		VALUES (40, 1, 10, NULL, 'review_code', 'session', 10, 'done', 'changes', 2, 'q', 'changes', 1, '', 0.5,
			'2026-11-20T09:00:00Z', '2026-11-20T09:05:00Z', 'corrected', 'fix it', '2026-11-20T10:00:00Z',
			'2026-11-20T11:00:00Z', '2026-11-20T10:01:00Z', 2)`)
	require.NoError(t, err)
	_, err = raw.Exec(`DELETE FROM watchman_items WHERE id = 40`) // the high-water mark stays 40
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO watchman_items (id, workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
			attempts, question, choice, unsure, park_reason, cost_usd, created_at, decided_at, feedback, feedback_text, feedback_at,
			owner_done_at, correction_sent_at, moves)
		VALUES (7, 1, 10, 'review_code', 'session', 10, 'done', 'changes', 2, 'q', 'changes', 1, '', 0.5,
			'2026-11-20T09:00:00Z', '2026-11-20T09:05:00Z', 'corrected', 'fix it', '2026-11-20T10:00:00Z',
			'2026-11-20T11:00:00Z', '2026-11-20T10:01:00Z', 2)`)
	require.NoError(t, err)

	require.NoError(t, gooseUpTo(raw, "migrations", 212))

	var kind, outcome, feedbackText, ownerDone, sent string
	var attempts, moves int
	var cost float64
	require.NoError(t, raw.QueryRow(`SELECT kind, outcome, attempts, cost_usd, feedback_text, owner_done_at, correction_sent_at, moves
		FROM watchman_items WHERE id = 7`).Scan(&kind, &outcome, &attempts, &cost, &feedbackText, &ownerDone, &sent, &moves))
	assert.Equal(t, "review_code", kind)
	assert.Equal(t, "changes", outcome)
	assert.Equal(t, 2, attempts)
	assert.InDelta(t, 0.5, cost, 1e-9)
	assert.Equal(t, "fix it", feedbackText)
	assert.Equal(t, "2026-11-20T11:00:00Z", ownerDone)
	assert.Equal(t, "2026-11-20T10:01:00Z", sent)
	assert.Equal(t, 2, moves)
	for _, idx := range []string{"idx_watchman_items_queue", "idx_watchman_items_wb", "idx_watchman_items_created"} {
		var n int
		require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n))
		assert.Equal(t, 1, n, idx)
	}
	var fkTable string
	require.NoError(t, raw.QueryRow(`SELECT "table" FROM pragma_foreign_key_list('watchman_items')`).Scan(&fkTable))
	assert.Equal(t, "projects", fkTable)
	var seq int64
	require.NoError(t, raw.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'watchman_items'`).Scan(&seq))
	assert.EqualValues(t, 40, seq, "the AUTOINCREMENT mark is carried")
	var fkOn int
	require.NoError(t, raw.QueryRow(`PRAGMA foreign_keys`).Scan(&fkOn))
	assert.Equal(t, 1, fkOn, "foreign keys are back on")

	_, err = raw.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, park_reason, created_at)
		VALUES (1, 10, 'stall', 'session', 10, 'done', 'parked', 'stopped', '2026-11-21T09:00:00Z')`)
	require.NoError(t, err, "'stall' is accepted")
	_, err = raw.Exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, created_at)
		VALUES (1, 'bogus', 'session', 11, '2026-11-21T09:00:00Z')`)
	require.Error(t, err, "an unknown kind is refused")
	_, err = raw.Exec(`INSERT INTO watchman_stalls (session_id, stopped_at) VALUES (10, '2026-11-21T09:00:00Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`DELETE FROM terminal_sessions WHERE id = 10`)
	require.NoError(t, err)
	var stalls int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM watchman_stalls`).Scan(&stalls))
	assert.Zero(t, stalls, "a deleted session's count cascades")

	require.NoError(t, gooseDownTo(raw, "migrations", 211))
	var n int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'stall'`).Scan(&n))
	assert.Zero(t, n, "the Down drops the stall items")
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = 7`).Scan(&n))
	assert.Equal(t, 1, n, "other rows stay")
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'watchman_stalls'`).Scan(&n))
	assert.Zero(t, n)
}

// A session's own item queued or being decided — any kind — is pending;
// a done one, or another session's, is not.
func TestWatchmanSessionItemsPending(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	s := newTestSession(t, d, wb)
	other := newTestSession(t, d, wb)
	pending := func() bool {
		t.Helper()
		yes, err := d.WatchmanSessionItemsPending(s, time.Now())
		require.NoError(t, err)
		return yes
	}
	insert := func(session int64, kind, refKind string, ref int64, state string) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, wb, session, kind, refKind, ref, state, wmTime(time.Now()))
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	assert.False(t, pending(), "no items")
	insert(s, "stall", "session", s, "done")
	insert(other, "review_code", "round", 7, "queued")
	assert.False(t, pending(), "a done item, another session's queued one")
	review := insert(s, "review_code", "round", 8, "queued")
	assert.True(t, pending(), "its code review queued")
	_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding' WHERE id = ?`, review)
	require.NoError(t, err)
	assert.True(t, pending(), "its code review deciding")
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done' WHERE id = ?`, review)
	require.NoError(t, err)
	assert.False(t, pending(), "decided")
	stale := insert(s, "ask", "ask", 9, "queued")
	assert.False(t, pending(), "an ask item whose ask is gone")
	_, err = d.Exec(`DELETE FROM watchman_items WHERE id = ?`, stale)
	require.NoError(t, err)

	// An ask-bound item counts only while its ask is open.
	ask := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(s), Kind: "question", Title: "Flag?"})
	item := insert(s, "ask", "ask", ask, "queued")
	assert.True(t, pending(), "a question queued while its ask is open")
	markAskAnswered(t, d, ask)
	assert.False(t, pending(), "the owner answered it: stale, not waited on")
	// A handover held for the finish never counts on its own, whatever its
	// ask's status (spec 2026-12-08 §3): the finish review it waits for
	// counts by itself.
	_, err = d.Exec(`UPDATE watchman_items SET kind = 'handover', error = ? WHERE id = ?`, WatchmanHandoverHeld, item)
	require.NoError(t, err)
	assert.False(t, pending(), "a held handover alone")
	_, err = d.Exec(`UPDATE watchman_items SET error = '' WHERE id = ?`, item)
	require.NoError(t, err)
	assert.False(t, pending(), "a released handover of an ask the owner answered")
	_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
		VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', ?)`, wb, s, ask, wmTime(time.Now()))
	require.NoError(t, err)
	assert.True(t, pending(), "a released handover of an ask the twin answered as a question")
	_, err = d.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, WatchmanHandoverHeld, item)
	require.NoError(t, err)
	assert.False(t, pending(), "the same handover held: not on its own")
	insert(s, "review_code", "round", 10, "queued")
	assert.True(t, pending(), "held, its finish review queued")
}

// Only the session's own open asks behind a handover held for the finish
// count (spec 2026-12-08-watchman-held-handover §1): a released handover,
// a decided one, an answered ask or another session's held handover do not.
func TestWatchmanHeldHandoverOpenAsks(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	s := newTestSession(t, d, wb)
	other := newTestSession(t, d, wb)
	ctx := context.Background()
	handover := func(session, ask int64, state, errText string) int64 {
		t.Helper()
		res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
			VALUES (?, ?, 'handover', 'ask', ?, ?, ?, ?)`, wb, session, ask, state, errText, wmTime(time.Now()))
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	// assertCount checks one read: open, open questions, held, held questions.
	assertCount := func(session int64, want [4]int, msg string) {
		t.Helper()
		h, err := d.WatchmanHeldHandoverOpenAsks(ctx, session)
		require.NoError(t, err)
		assert.Equal(t, want, [4]int{h.Open, h.OpenQuestions, h.Held, h.HeldQuestions}, msg)
	}
	assertCount(s, [4]int{}, "no asks")

	q := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(s), Kind: "question", Title: "Left: the import"})
	item := handover(s, q, "queued", WatchmanHandoverHeld)
	assertCount(s, [4]int{1, 1, 1, 1}, "a held handover of an open question")
	_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding' WHERE id = ?`, item)
	require.NoError(t, err)
	assertCount(s, [4]int{1, 1, 1, 1}, "held and deciding")
	// A second handover item on one ask is refused by the items' unique
	// (ref_kind, ref_id, kind); another item on the same ask still counts once.
	_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, wb, s, q, WatchmanHandoverHeld, wmTime(time.Now()))
	require.Error(t, err, "one handover item per ask")
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, 'ask', 'ask', ?, 'queued', ?, ?)`, wb, s, q, WatchmanHandoverHeld, wmTime(time.Now()))
	require.NoError(t, err)
	assertCount(s, [4]int{1, 1, 1, 1}, "two items on one ask count once")
	twin, _ := res.LastInsertId()
	_, err = d.Exec(`DELETE FROM watchman_items WHERE id = ?`, twin)
	require.NoError(t, err)

	check := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(s), Kind: "check", Title: "Check the export"})
	handover(s, check, "queued", WatchmanHandoverHeld)
	assertCount(s, [4]int{2, 1, 2, 1}, "a held handover of an open check counts in all only")

	_, err = d.Exec(`UPDATE watchman_items SET error = '' WHERE id = ?`, item)
	require.NoError(t, err)
	assertCount(s, [4]int{2, 1, 1, 0}, "a released handover does not count")
	_, err = d.Exec(`UPDATE watchman_items SET error = ?, state = 'done' WHERE id = ?`, WatchmanHandoverHeld, item)
	require.NoError(t, err)
	assertCount(s, [4]int{2, 1, 1, 0}, "a decided handover does not count")
	_, err = d.Exec(`UPDATE watchman_items SET state = 'queued' WHERE id = ?`, item)
	require.NoError(t, err)
	assertCount(s, [4]int{2, 1, 2, 1}, "held again")

	markAskAnswered(t, d, q)
	assertCount(s, [4]int{1, 0, 1, 0}, "an answered ask does not count")

	theirs := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(other), Kind: "question", Title: "Theirs"})
	handover(other, theirs, "queued", WatchmanHandoverHeld)
	assertCount(s, [4]int{1, 0, 1, 0}, "another session's held handover does not count")
	assertCount(other, [4]int{1, 1, 1, 1}, "it counts for its own session")

	mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(s), Kind: "question", Title: "Unrelated"})
	assertCount(s, [4]int{2, 1, 1, 0}, "an open ask with no held handover is open, not held")

	// An ask in the spec review's author loop is not one sessionstate counts:
	// neither open nor held here, even with a held handover on it.
	loop := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(s), Kind: "question", Title: "Spec: review"})
	_, err = d.Exec(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'running', '2026-10-01T00:00:00Z', 'author')`, loop)
	require.NoError(t, err)
	handover(s, loop, "queued", WatchmanHandoverHeld)
	assertCount(s, [4]int{2, 1, 1, 0}, "a spec-loop ask is excluded")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = d.WatchmanHeldHandoverOpenAsks(cancelled, s)
	require.Error(t, err, "the read honours its context")
}

// watchmanPendingCase is one case of testdata/watchman_session_pending_cases.json:
// the rows (watchmanLearningCase's shape and seed) and whether session_id
// reads as waiting on Watchman (WatchmanSessionItemsPending).
type watchmanPendingCase struct {
	watchmanLearningCase
	SessionID int64 `json:"session_id"`
	Pending   bool  `json:"pending"`
}

// The shared cases: the held-handover deadlock rows of sessions 374 and 370
// (spec 2026-12-08 §3) and their neighbours.
func TestWatchmanSessionItemsPending_Cases(t *testing.T) {
	raw, err := os.ReadFile("testdata/watchman_session_pending_cases.json")
	require.NoError(t, err)
	var cases []watchmanPendingCase
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			d := openTestDB(t)
			c.seed(t, d)
			got, err := d.WatchmanSessionItemsPending(c.SessionID, time.Now())
			require.NoError(t, err)
			assert.Equal(t, c.Pending, got)
		})
	}
}

// Fix 8: a session ArmWatchmanSet newly arms — directly or under a target
// it arms — starts its stall count afresh (Take back and re-arm before the
// daemon's prune); one already armed keeps its row, and a re-arm that
// inserts nothing changes no stall row.
func TestArmWatchmanSet_ClearsStallsOfNewlyArmed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, wb, "board item")
	kept := newTestSession(t, d, wb)
	retaken := newTestSession(t, d, wb)
	underTarget := newTestSession(t, d, wb)
	_, err := d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, underTarget)
	require.NoError(t, err)
	wmArmSession(t, d, kept)
	for _, s := range []int64{kept, retaken, underTarget} {
		require.NoError(t, d.UpsertWatchmanStall(WatchmanStallRow{SessionID: s, StoppedAt: time.Now(), Pings: 3}))
	}
	has := func(s int64) bool {
		t.Helper()
		st, err := d.WatchmanStall(s)
		require.NoError(t, err)
		return st != nil
	}
	now := time.Now()
	inserted, err := d.ArmWatchmanSet([]WatchmanArming{{Scope: "session", RefID: kept, ArmedAt: now, ArmedBy: "cli"}}, nil)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.True(t, has(kept), "a re-arm of an armed session keeps its count")

	inserted, err = d.ArmWatchmanSet([]WatchmanArming{
		{Scope: "session", RefID: kept, ArmedAt: now, ArmedBy: "cli"},
		{Scope: "session", RefID: retaken, ArmedAt: now, ArmedBy: "cli"},
		{Scope: "target", RefID: target, ArmedAt: now, ArmedBy: "cli"},
	}, nil)
	require.NoError(t, err)
	assert.True(t, inserted)
	assert.True(t, has(kept), "already armed: kept")
	assert.False(t, has(retaken), "newly armed: afresh")
	assert.False(t, has(underTarget), "newly armed under the target: afresh")
}

// restartLedger seeds old's ledger rows and a restart claim replacing old,
// and returns the replacement, started in dir.
func restartLedger(t *testing.T, d *DB, old int64, dir string, roots ...string) int64 {
	t.Helper()
	wb := int64(0)
	require.NoError(t, d.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, old).Scan(&wb))
	newID := newTestSession(t, d, wb)
	_, err := d.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, dir, newID)
	require.NoError(t, err)
	for _, root := range roots {
		_, err := d.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, 'b', ?)`,
			old, root, AgentStateStamp(time.Now()))
		require.NoError(t, err)
	}
	wmTarget(t, d, 900+old, nil)
	_, err = d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id) VALUES (?, 'restart', ?, ?)`,
		900+old, wmTime(time.Now()), old)
	require.NoError(t, err)
	return newID
}

func ledgerRoots(t *testing.T, d *DB, session int64) []string {
	t.Helper()
	rows, err := d.Query(`SELECT root FROM terminal_session_worktrees WHERE session_id = ? ORDER BY root`, session)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		require.NoError(t, rows.Scan(&r))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// workTree makes dir (under a resolved temp dir) a git work tree: a ".git"
// directory is what gitdir.FindWorkTree stops at.
func workTree(t *testing.T, dir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	return dir
}

func tempRoot(t *testing.T) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return r
}

// The replacement starts in a subdirectory of a work tree nested in an
// enclosing checkout: only the ledger row of that work tree's root moves — not
// the enclosing checkout's (even when the nested one was never recorded), a
// sibling sharing its prefix, nor a root below the folder.
func TestCompleteWatchmanRestart_LedgerRootIsTheWorkTreeOfTheFolder(t *testing.T) {
	repo := workTree(t, tempRoot(t))
	wt := workTree(t, filepath.Join(repo, ".claude", "worktrees", "task"))
	sibling := workTree(t, wt+"-other")
	dir := filepath.Join(wt, "svc", "api")
	inner := workTree(t, filepath.Join(dir, "inner"))
	for _, c := range []struct {
		name      string
		recorded  []string
		wantMoved []string
	}{
		{"nested work tree recorded", []string{repo, wt, sibling, inner}, []string{wt}},
		{"nested work tree never recorded", []string{repo, sibling, inner}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := openTestDB(t)
			old := newTestSession(t, d, newTestWorkbench(t, d))
			newID := restartLedger(t, d, old, dir, c.recorded...)
			require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
			assert.Equal(t, c.wantMoved, ledgerRoots(t, d, newID))
			assert.Contains(t, ledgerRoots(t, d, old), repo, "the enclosing checkout keeps its provenance")
			assert.Len(t, ledgerRoots(t, d, old), len(c.recorded)-len(c.wantMoved))
		})
	}
}

// The folder reached through a symlink resolves to the recorded root.
func TestCompleteWatchmanRestart_LedgerRootThroughASymlink(t *testing.T) {
	d := openTestDB(t)
	target := workTree(t, tempRoot(t))
	require.NoError(t, os.MkdirAll(filepath.Join(target, "sub"), 0o755))
	link := filepath.Join(tempRoot(t), "link")
	require.NoError(t, os.Symlink(target, link))
	old := newTestSession(t, d, newTestWorkbench(t, d))
	newID := restartLedger(t, d, old, filepath.Join(link, "sub"), target)
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	assert.Equal(t, []string{target}, ledgerRoots(t, d, newID))
	assert.Empty(t, ledgerRoots(t, d, old))
}

// A work tree lookup that fails (a broken .git entry) is not "no work tree":
// the restart is not completed, nothing is written, and the ledger row stays
// with the old session until a later try succeeds (T8).
func TestCompleteWatchmanRestart_WorkTreeLookupErrorRollsBack(t *testing.T) {
	d := openTestDB(t)
	repo := tempRoot(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git"), []byte("not a gitdir pointer\n"), 0o644)) // #nosec G306 -- test fixture
	old := newTestSession(t, d, newTestWorkbench(t, d))
	newID := restartLedger(t, d, old, repo, repo)
	err := d.CompleteWatchmanRestart(old, newID, "ended", time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	require.Error(t, err)
	assert.Equal(t, []string{repo}, ledgerRoots(t, d, old), "the ledger row stays with the old session")
	assert.Empty(t, ledgerRoots(t, d, newID))
	var ok int
	require.NoError(t, d.QueryRow(`SELECT ok FROM watchman_starts WHERE cause = 'restart' AND replaces_session_id = ?`, old).Scan(&ok))
	assert.Zero(t, ok, "the start is not marked made")

	require.NoError(t, os.Remove(filepath.Join(repo, ".git")))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Date(2026, 12, 1, 12, 1, 0, 0, time.UTC)))
	assert.Equal(t, []string{repo}, ledgerRoots(t, d, newID), "a later try hands it over")
}

// The replacement already recorded the same (root, branch): the old row is
// dropped, so one session owns the worktree.
func TestCompleteWatchmanRestart_LedgerRowTheReplacementHasAlready(t *testing.T) {
	d := openTestDB(t)
	wt := workTree(t, tempRoot(t))
	old := newTestSession(t, d, newTestWorkbench(t, d))
	newID := restartLedger(t, d, old, wt, wt)
	_, err := d.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, 'b', ?)`,
		newID, wt, AgentStateStamp(time.Now()))
	require.NoError(t, err)
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	assert.Equal(t, []string{wt}, ledgerRoots(t, d, newID))
	assert.Empty(t, ledgerRoots(t, d, old))
}

// The folder is resolved on disk before the transaction; a folder that changes
// before the transaction reads it again settles nothing (retried later).
func TestCompleteWatchmanRestart_FolderChangedAfterResolveSettlesNothing(t *testing.T) {
	d := openTestDB(t)
	wt := workTree(t, tempRoot(t))
	elsewhere := tempRoot(t)
	old := newTestSession(t, d, newTestWorkbench(t, d))
	newID := restartLedger(t, d, old, wt, wt)
	prev := watchmanRestartAfterResolve
	watchmanRestartAfterResolve = func() {
		_, err := d.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, elsewhere, newID)
		require.NoError(t, err)
	}
	t.Cleanup(func() { watchmanRestartAfterResolve = prev })
	require.Error(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	assert.Equal(t, []string{wt}, ledgerRoots(t, d, old))
	var finished sql.NullString
	require.NoError(t, d.QueryRow(`SELECT finished_at FROM terminal_sessions WHERE id = ?`, old).Scan(&finished))
	assert.False(t, finished.Valid, "the old session is not ended")
	watchmanRestartAfterResolve = prev
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()), "the retry reads the new folder")
}

// The completion marks the restart claim made by the replacement in its own
// transaction; with no claim to mark nothing is settled.
func TestCompleteWatchmanRestart_MarksTheClaimOrSettlesNothing(t *testing.T) {
	d := openTestDB(t)
	old := newTestSession(t, d, newTestWorkbench(t, d))
	newID := restartLedger(t, d, old, tempRoot(t))
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	var ok, sid int64
	require.NoError(t, d.QueryRow(`SELECT ok, session_id FROM watchman_starts WHERE replaces_session_id = ?`, old).Scan(&ok, &sid))
	assert.Equal(t, int64(1), ok)
	assert.Equal(t, newID, sid)
	by, err := d.WatchmanStartedByRestart(newID)
	require.NoError(t, err)
	assert.True(t, by, "the replacement is known as a restart")

	other := newTestSession(t, d, newTestWorkbench(t, d))
	require.Error(t, d.CompleteWatchmanRestart(other, newID, "ended", time.Now()), "no claim replaces it")
	var finished sql.NullString
	require.NoError(t, d.QueryRow(`SELECT finished_at FROM terminal_sessions WHERE id = ?`, other).Scan(&finished))
	assert.False(t, finished.Valid)
}

// A restart with a replacement carries the old session's held handover over:
// the open ask and its held item become the replacement's (still queued and
// held, nothing superseded), so the replacement's finish naming the ask
// releases it. An open ask with no held item stays with the old session; a
// failure part-way moves nothing.
func TestCompleteWatchmanRestart_CarriesTheHeldHandover(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	old := newTestSession(t, d, wb)
	newID := restartLedger(t, d, old, tempRoot(t))
	ask := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(old), Kind: "question", Title: "Left: the import"})
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, wb, old, ask, WatchmanHandoverHeld, wmTime(time.Now()))
	require.NoError(t, err)
	item, _ := res.LastInsertId()
	plain := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(old), Kind: "question", Title: "Which format"})
	owners := func() (askSession, itemSession, plainSession int64, state, outcome, errText string) {
		t.Helper()
		require.NoError(t, d.QueryRow(`SELECT session_id FROM owner_asks WHERE id = ?`, ask).Scan(&askSession))
		require.NoError(t, d.QueryRow(`SELECT session_id FROM owner_asks WHERE id = ?`, plain).Scan(&plainSession))
		require.NoError(t, d.QueryRow(`SELECT session_id, state, COALESCE(outcome, ''), error FROM watchman_items WHERE id = ?`, item).
			Scan(&itemSession, &state, &outcome, &errText))
		return
	}

	// Mid-failure: the claim cannot be marked (it went), the transaction rolls back.
	_, err = d.Exec(`UPDATE watchman_starts SET failed = 1 WHERE replaces_session_id = ?`, old)
	require.NoError(t, err)
	require.Error(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	a, i, p, state, outcome, errText := owners()
	assert.Equal(t, [3]int64{old, old, old}, [3]int64{a, i, p}, "nothing moved")
	assert.Equal(t, [3]string{"queued", "", WatchmanHandoverHeld}, [3]string{state, outcome, errText})

	_, err = d.Exec(`UPDATE watchman_starts SET failed = 0 WHERE replaces_session_id = ?`, old)
	require.NoError(t, err)
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	a, i, p, state, outcome, errText = owners()
	assert.Equal(t, [3]int64{newID, newID, old}, [3]int64{a, i, p}, "the held ask and its item moved; the plain ask stayed")
	assert.Equal(t, [3]string{"queued", "", WatchmanHandoverHeld}, [3]string{state, outcome, errText}, "still held, not superseded")
	h, err := d.WatchmanHeldHandoverOpenAsks(context.Background(), newID)
	require.NoError(t, err)
	assert.Equal(t, [2]int{1, 1}, [2]int{h.Held, h.HeldQuestions}, "the replacement's held ask")

	released, err := d.FinishTerminalSessionSettling(newID, "Done.", time.Now(), ask)
	require.NoError(t, err)
	assert.True(t, released, "the replacement's finish naming the ask releases it")
	_, _, _, state, _, errText = owners()
	assert.Equal(t, [2]string{"queued", ""}, [2]string{state, errText})
}

// heldRestart seeds a restart of a new session with, on the old one, ask
// `title` held behind a queued handover item; it returns the replacement,
// the ask and the item.
func heldRestart(t *testing.T, d *DB) (old, newID, ask, item int64) {
	t.Helper()
	wb := newTestWorkbench(t, d)
	old = newTestSession(t, d, wb)
	newID = restartLedger(t, d, old, tempRoot(t))
	ask = mustInsertAsk(t, d, OwnerAsk{WorkbenchID: wb, SessionID: nullID(old), Kind: "question", Title: "Left: the import"})
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, wb, old, ask, WatchmanHandoverHeld, wmTime(time.Now()))
	require.NoError(t, err)
	item, _ = res.LastInsertId()
	return old, newID, ask, item
}

// heldItem is item's session, state, outcome and error, and its ask's session.
func heldItem(t *testing.T, d *DB, ask, item int64) (askSession, itemSession int64, state, outcome, errText string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT session_id FROM owner_asks WHERE id = ?`, ask).Scan(&askSession))
	require.NoError(t, d.QueryRow(`SELECT session_id, state, COALESCE(outcome, ''), error FROM watchman_items WHERE id = ?`, item).
		Scan(&itemSession, &state, &outcome, &errText))
	return
}

// An ask the twin already answered as a question still waits behind its held
// handover (watchmanAskWaitsSQL): it moves with its item. One the owner
// answered does not wait: it stays, its item superseded by the old finish.
func TestCompleteWatchmanRestart_CarriesATwinAnsweredHeldHandover(t *testing.T) {
	for _, c := range []struct {
		name  string
		twin  bool
		moves bool
	}{
		{"answered by the twin", true, true},
		{"answered by the owner", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := openTestDB(t)
			old, newID, ask, item := heldRestart(t, d)
			markAskAnswered(t, d, ask)
			if c.twin {
				_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
					SELECT workbench_id, session_id, 'ask', 'ask', ref_id, 'done', 'answered', created_at FROM watchman_items WHERE id = ?`, item)
				require.NoError(t, err)
			}
			require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
			a, i, state, outcome, errText := heldItem(t, d, ask, item)
			if c.moves {
				assert.Equal(t, [2]int64{newID, newID}, [2]int64{a, i})
				assert.Equal(t, [3]string{"queued", "", WatchmanHandoverHeld}, [3]string{state, outcome, errText})
				return
			}
			assert.Equal(t, [2]int64{old, old}, [2]int64{a, i})
			assert.Equal(t, [2]string{"done", "superseded"}, [2]string{state, outcome})
		})
	}
}

// A replacement that already finished (the restart settled after its finish)
// takes no held handover: the ask and item stay with the old session, whose
// finish supersedes the item; the rest of the restart is settled.
func TestCompleteWatchmanRestart_FinishedReplacementTakesNoHandover(t *testing.T) {
	d := openTestDB(t)
	old, newID, ask, item := heldRestart(t, d)
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, AgentStateStamp(time.Now()), newID)
	require.NoError(t, err)
	require.NoError(t, d.CompleteWatchmanRestart(old, newID, "ended", time.Now()))
	a, i, state, outcome, _ := heldItem(t, d, ask, item)
	assert.Equal(t, [2]int64{old, old}, [2]int64{a, i}, "nothing moved")
	assert.Equal(t, [2]string{"done", "superseded"}, [2]string{state, outcome})
	var ok, sid int64
	require.NoError(t, d.QueryRow(`SELECT ok, session_id FROM watchman_starts WHERE replaces_session_id = ?`, old).Scan(&ok, &sid))
	assert.Equal(t, [2]int64{1, newID}, [2]int64{ok, sid}, "the claim is marked made")
	st, err := d.WatchmanStall(newID)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.Equal(t, old, st.RestartedFrom, "the replacement's row names the session it replaced")
	var finished sql.NullString
	require.NoError(t, d.QueryRow(`SELECT finished_at FROM terminal_sessions WHERE id = ?`, old).Scan(&finished))
	assert.True(t, finished.Valid, "the old session is ended")
}

// The old session's finish that validated its handover ask before the restart
// moved it, and commits after, releases nothing: the carried item is the
// replacement's now and waits for the replacement's own finish (spec
// 2026-12-08-watchman-held-handover §1).
func TestSettleWatchmanHandovers_OldSessionCannotReleaseACarriedAsk(t *testing.T) {
	d := openTestDB(t)
	old, newID, ask, item := heldRestart(t, d)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return moveHeldHandoversTx(tx, old, newID) }))
	var released bool
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		released, err = d.SettleWatchmanHandoversTx(tx, old, ask, time.Now())
		return err
	}))
	assert.False(t, released, "the old session's settle releases nothing")
	a, i, state, outcome, errText := heldItem(t, d, ask, item)
	assert.Equal(t, [2]int64{newID, newID}, [2]int64{a, i})
	assert.Equal(t, [3]string{"queued", "", WatchmanHandoverHeld}, [3]string{state, outcome, errText}, "still held for the replacement")

	released, err := d.FinishTerminalSessionSettling(newID, "Done.", time.Now(), ask)
	require.NoError(t, err)
	assert.True(t, released, "the replacement's own finish releases it")
}

// linkedWorkTree makes a linked worktree of a repository under base, as git
// lays it out (the admin dir under the common dir, a .git file pointing at
// it), on branch; it returns the worktree's root.
func linkedWorkTree(t *testing.T, base, branch string) string {
	t.Helper()
	if r, err := filepath.EvalSymlinks(base); err == nil {
		base = r
	}
	common := filepath.Join(base, "repo", ".git")
	admin := filepath.Join(common, "worktrees", "wt")
	root := filepath.Join(base, "wt")
	require.NoError(t, os.MkdirAll(admin, 0o755))
	require.NoError(t, os.MkdirAll(root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(admin, "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+admin+"\n"), 0o644))
	return root
}

// HandOverCheckinRestart moves the session's own arming, as it was made, with
// its worktree; one taken back meanwhile is not made again, and a new session
// gone leaves both with the stopped one.
func TestHandOverCheckinRestart(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	arming := func(id int64) (by string) {
		t.Helper()
		err := d.QueryRow(`SELECT armed_by || ' ' || armed_at FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, id).Scan(&by)
		if !errors.Is(err, sql.ErrNoRows) {
			require.NoError(t, err)
		}
		return by
	}
	armed := func(id int64) {
		t.Helper()
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: id, ArmedAt: at, ArmedBy: "phone"}))
	}

	instructions := func(oldID, newID int64) (out [2]string) {
		t.Helper()
		for i, id := range []int64{oldID, newID} {
			text, err := d.WatchmanInstruction("session", id)
			require.NoError(t, err)
			out[i] = text
		}
		return out
	}

	t.Run("handed over itself", func(t *testing.T) {
		oldID, newID := newTestSession(t, d, wb), newTestSession(t, d, wb)
		armed(oldID)
		was := arming(oldID)
		kept, err := d.HandOverCheckinRestart(oldID, newID)
		require.NoError(t, err)
		assert.False(t, kept)
		assert.Equal(t, was, arming(newID), "who handed it over and when")
		assert.Empty(t, arming(oldID))
	})
	t.Run("taken back meanwhile", func(t *testing.T) {
		oldID, newID := newTestSession(t, d, wb), newTestSession(t, d, wb)
		require.NoError(t, d.SetWatchmanInstruction("session", oldID, "leave contracts to me"))
		kept, err := d.HandOverCheckinRestart(oldID, newID)
		require.ErrorIs(t, err, ErrWatchmanTakenBack)
		assert.False(t, kept)
		assert.Empty(t, arming(newID))
		assert.Equal(t, [2]string{"leave contracts to me", ""}, instructions(oldID, newID))
	})
	t.Run("the new session is gone", func(t *testing.T) {
		oldID := newTestSession(t, d, wb)
		armed(oldID)
		_, err := d.HandOverCheckinRestart(oldID, oldID+1000)
		require.Error(t, err)
		assert.NotEmpty(t, arming(oldID), "nothing written")
	})
	// What the twin still owes the stopped session's work (an approved round's
	// merge above all) is done only under that session's own arming.
	for _, c := range []struct {
		kind, state, errText string
		kept                 bool
	}{
		{"merge", "queued", "", true},
		{"merge", "waiting_fix", "", true},
		{"merge", "deciding", "", true},
		{"review_code", "queued", "", true}, // its approval files the merge
		{"handover", "done", WatchmanStartPending, true},
		{"merge", "done", "", false},
	} {
		t.Run("open item: "+c.kind+" "+c.state, func(t *testing.T) {
			oldID, newID := newTestSession(t, d, wb), newTestSession(t, d, wb)
			armed(oldID)
			require.NoError(t, d.SetWatchmanInstruction("session", oldID, "leave contracts to me"))
			was := arming(oldID)
			_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
				VALUES (?, ?, ?, 'round', ?, ?, ?, ?)`, wb, oldID, c.kind, oldID, c.state, c.errText, wmTime(at))
			require.NoError(t, err)
			kept, err := d.HandOverCheckinRestart(oldID, newID)
			require.NoError(t, err)
			assert.Equal(t, c.kept, kept)
			assert.Equal(t, was, arming(newID))
			itemArmed, err := d.WatchmanItemArmed(oldID, 0)
			require.NoError(t, err)
			assert.Equal(t, c.kept, itemArmed, "the twin may act on the item")
			assert.Equal(t, [2]string{"leave contracts to me", "leave contracts to me"}, instructions(oldID, newID))
		})
	}
	t.Run("the instruction follows", func(t *testing.T) {
		oldID, newID := newTestSession(t, d, wb), newTestSession(t, d, wb)
		armed(oldID)
		require.NoError(t, d.SetWatchmanInstruction("session", oldID, "leave contracts to me"))
		_, err := d.HandOverCheckinRestart(oldID, newID)
		require.NoError(t, err)
		assert.Equal(t, [2]string{"leave contracts to me", "leave contracts to me"}, instructions(oldID, newID))
	})
	t.Run("the owner's newer instruction stays", func(t *testing.T) {
		oldID, newID := newTestSession(t, d, wb), newTestSession(t, d, wb)
		armed(oldID)
		require.NoError(t, d.SetWatchmanInstruction("session", oldID, "leave contracts to me"))
		require.NoError(t, d.SetWatchmanInstruction("session", newID, "ask before a merge"))
		_, err := d.HandOverCheckinRestart(oldID, newID)
		require.NoError(t, err)
		assert.Equal(t, "ask before a merge", instructions(oldID, newID)[1])
	})
	t.Run("the instruction follows under an armed target", func(t *testing.T) {
		oldID, newID := newTestSession(t, d, wb), newTestSession(t, d, wb)
		tid, err := d.CreateTarget(Target{Text: "Ship billing", PeriodStart: "2026-12-01", PeriodEnd: "2026-12-31", Level: "day", Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id IN (?, ?)`, tid, oldID, newID)
		require.NoError(t, err)
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: tid, ArmedAt: at, ArmedBy: "phone"}))
		require.NoError(t, d.SetWatchmanInstruction("session", oldID, "leave contracts to me"))
		kept, err := d.HandOverCheckinRestart(oldID, newID)
		require.NoError(t, err)
		assert.False(t, kept)
		assert.Empty(t, arming(newID), "the target covers it")
		assert.Equal(t, "leave contracts to me", instructions(oldID, newID)[1])
	})
}

// The replacement is on a target no longer under the armed one that covered the
// old session: Watchman would not act for it, so nothing is handed over.
func TestHandOverCheckinRestart_ReplacementNotCovered(t *testing.T) {
	d := openTestDB(t)
	old, newID, ask, item := heldRestart(t, d)
	target := func() int64 {
		tid, err := d.CreateTarget(Target{Text: "Ship billing", PeriodStart: "2026-12-01", PeriodEnd: "2026-12-31", Level: "day", Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
		require.NoError(t, err)
		return tid
	}
	armed, other := target(), target()
	for id, tid := range map[int64]int64{old: armed, newID: other} {
		_, err := d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, tid, id)
		require.NoError(t, err)
	}
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: armed, ArmedAt: time.Now(), ArmedBy: "phone"}))
	_, err := d.HandOverCheckinRestart(old, newID)
	require.ErrorIs(t, err, ErrWatchmanTakenBack)
	a, i, _, _, _ := heldItem(t, d, ask, item)
	assert.Equal(t, [2]int64{old, old}, [2]int64{a, i}, "nothing moved")
}

// A held handover of the session a check-in restarts goes to the replacement,
// as at a stall restart: only its finish can release it.
func TestHandOverCheckinRestart_CarriesHeldHandovers(t *testing.T) {
	d := openTestDB(t)
	old, newID, ask, item := heldRestart(t, d)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: old, ArmedAt: time.Now(), ArmedBy: "phone"}))
	kept, err := d.HandOverCheckinRestart(old, newID)
	require.NoError(t, err)
	assert.False(t, kept, "nothing is left on the old session")
	a, i, state, _, errText := heldItem(t, d, ask, item)
	assert.Equal(t, [2]int64{newID, newID}, [2]int64{a, i})
	assert.Equal(t, [2]string{"queued", WatchmanHandoverHeld}, [2]string{state, errText})
	released, err := d.FinishTerminalSessionSettling(newID, "Done.", time.Now(), ask)
	require.NoError(t, err)
	assert.True(t, released)
}

// A session taken back while its replacement was starting keeps its held
// handover: Watchman acts for neither, and the ask waits where the owner left
// it.
func TestHandOverCheckinRestart_TakenBackKeepsHeldHandovers(t *testing.T) {
	d := openTestDB(t)
	old, newID, ask, item := heldRestart(t, d)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: old, ArmedAt: time.Now(), ArmedBy: "phone"}))
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		_, err := DeleteWatchmanArmingTx(tx, "session", old)
		return err
	}))
	_, err := d.HandOverCheckinRestart(old, newID)
	require.ErrorIs(t, err, ErrWatchmanTakenBack)
	a, i, state, _, errText := heldItem(t, d, ask, item)
	assert.Equal(t, [2]int64{old, old}, [2]int64{a, i}, "nothing moved")
	assert.Equal(t, [2]string{"queued", WatchmanHandoverHeld}, [2]string{state, errText})
}

// A session handed over by a target above it, with no arming of its own, is
// not taken for one taken back: its held handover moves.
func TestHandOverCheckinRestart_ArmedTargetCarriesHeldHandovers(t *testing.T) {
	d := openTestDB(t)
	old, newID, ask, item := heldRestart(t, d)
	tid, err := d.CreateTarget(Target{Text: "Ship billing", PeriodStart: "2026-12-01", PeriodEnd: "2026-12-31", Level: "day", Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id IN (?, ?)`, tid, old, newID)
	require.NoError(t, err)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: tid, ArmedAt: time.Now(), ArmedBy: "phone"}))
	_, err = d.HandOverCheckinRestart(old, newID)
	require.NoError(t, err)
	a, i, _, _, _ := heldItem(t, d, ask, item)
	assert.Equal(t, [2]int64{newID, newID}, [2]int64{a, i})
}

// HandOverSessionWorktree hands the stopped session's worktree to the one
// started in its place, only while it is still the stopped one's:
//   - its placement moves while the worktree is on the branch it placed; a
//     checkout recreated at that path on another branch moves to no one;
//   - its ledger row moves (a row the new session recorded itself wins) and
//     stays ledger-only: no placement is ever made from a ledger row, however
//     old the worktree, so the new session's cleanup refuses it (born before
//     the new session) — a stale row for a recreated checkout included;
//   - a new session gone writes nothing: the stopped one keeps it.
func TestHandOverSessionWorktree(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	at := AgentStateStamp(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	owned := func(s int64) (branch sql.NullString, rows int) {
		t.Helper()
		require.NoError(t, d.QueryRow(`SELECT worktree_branch FROM terminal_sessions WHERE id = ?`, s).Scan(&branch))
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, s).Scan(&rows))
		return branch, rows
	}
	session := func(dir string, branch any, created time.Time) int64 {
		t.Helper()
		s := newTestSession(t, d, wb)
		_, err := d.Exec(`UPDATE terminal_sessions SET folder_path = ?, worktree_branch = ?, worktree_base = CASE WHEN ? IS NULL THEN NULL ELSE 'abc123' END,
			created_at = ? WHERE id = ?`, dir, branch, branch, created.UTC().Format(time.RFC3339), s)
		require.NoError(t, err)
		return s
	}
	ledger := func(s int64, root, branch string) {
		t.Helper()
		_, err := d.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, ?, ?)`, s, root, branch, at)
		require.NoError(t, err)
	}
	now := time.Now()
	earlier := now.Add(-time.Hour)

	t.Run("placed, still on its branch", func(t *testing.T) {
		wt := linkedWorkTree(t, t.TempDir(), "wt/billing")
		oldID, newID := session(wt, "wt/billing", earlier), session(wt, nil, now)
		ledger(oldID, wt, "wt/billing")
		ledger(newID, wt, "wt/billing") // the new session recorded the same row itself
		require.NoError(t, d.HandOverSessionWorktree(oldID, newID))
		branch, rows := owned(newID)
		assert.Equal(t, "wt/billing", branch.String)
		assert.Equal(t, 1, rows)
		branch, rows = owned(oldID)
		assert.False(t, branch.Valid)
		assert.Zero(t, rows)
	})
	t.Run("placed, checkout recreated on another branch", func(t *testing.T) {
		wt := linkedWorkTree(t, t.TempDir(), "owner/rework")
		oldID, newID := session(wt, "wt/billing", earlier), session(wt, nil, now)
		ledger(oldID, wt, "wt/billing") // stale: written for the worktree before it was recreated
		require.NoError(t, d.HandOverSessionWorktree(oldID, newID))
		branch, _ := owned(newID)
		assert.False(t, branch.Valid, "a recreated checkout is no one's placement")
		branch, _ = owned(oldID)
		assert.Equal(t, "wt/billing", branch.String, "the record stays as it was")
	})
	t.Run("a ledger-only worktree stays ledger-only", func(t *testing.T) {
		// Born after the stopped session started: its age still proves no
		// branch ownership, so nothing makes it the new session's placement.
		wt := linkedWorkTree(t, t.TempDir(), "wt2")
		oldID, newID := session("/tmp/acme", nil, earlier), session(wt, nil, now)
		ledger(oldID, wt, "wt2")
		require.NoError(t, d.HandOverSessionWorktree(oldID, newID))
		branch, rows := owned(newID)
		assert.False(t, branch.Valid, "a ledger row places nothing")
		assert.Equal(t, 1, rows)
		_, rows = owned(oldID)
		assert.Zero(t, rows)
	})
	t.Run("the new session is gone", func(t *testing.T) {
		wt := linkedWorkTree(t, t.TempDir(), "wt/other")
		keeper, gone := session(wt, "wt/other", earlier), session(wt, nil, now)
		ledger(keeper, wt, "wt/other")
		_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, gone)
		require.NoError(t, err)
		require.ErrorContains(t, d.HandOverSessionWorktree(keeper, gone), "is gone")
		branch, rows := owned(keeper)
		assert.Equal(t, "wt/other", branch.String)
		assert.Equal(t, 1, rows)
	})
}

// TestClaimWatchmanOwnerRestart: the owner's restart is claimed once; an open
// claim of its chain of restarts makes it give way, but not one that nothing
// can launch any more.
func TestClaimWatchmanOwnerRestart(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	wmTarget(t, d, 1, nil)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	// other is another writer's claim: ok and failed are its outcome.
	type other struct {
		child        bool // it replaces the session that oldID replaced
		named        bool // its new session's row is written
		at           time.Time
		ok, failed   bool
		stoppedArmed bool // the session it replaces is Watchman's
	}
	for name, tc := range map[string]struct {
		other *other
		busy  bool
	}{
		"no other claim":                          {nil, false},
		"one of the same session":                 {&other{at: now, stoppedArmed: true}, true},
		"one of another of the chain":             {&other{child: true, at: now, stoppedArmed: true}, true},
		"taken back before its session's row":     {&other{at: now}, false},
		"taken back, its session may be starting": {&other{at: now, named: true}, true},
		"the same, of another of the chain":       {&other{child: true, at: now, named: true}, true},
		"its process died":                        {&other{at: now.Add(-WatchmanStartInFlight), named: true, stoppedArmed: true}, false},
		"made":                                    {&other{at: now, named: true, ok: true, stoppedArmed: true}, false},
		"failed":                                  {&other{at: now, named: true, failed: true, stoppedArmed: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			first, oldID := newTestSession(t, d, wb), newTestSession(t, d, wb)
			claim := func(replaces, session int64, at time.Time, ok, failed bool) {
				t.Helper()
				_, err := d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id, session_id, ok, failed)
					VALUES (1, 'restart', ?, ?, ?, ?, ?)`, wmTime(at), replaces, session, ok, failed)
				require.NoError(t, err)
			}
			claim(first, oldID, now.Add(-time.Hour), true, false) // oldID replaced first
			if o := tc.other; o != nil {
				replaces, session := oldID, int64(0)
				if o.child {
					replaces = first
				}
				if o.named {
					session = newTestSession(t, d, wb)
				}
				if o.stoppedArmed {
					require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: replaces, ArmedAt: now, ArmedBy: "cli"}))
				}
				claim(replaces, session, o.at, o.ok, o.failed)
			}
			count := func() (n int) {
				t.Helper()
				require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE replaces_session_id IN (?, ?)`, first, oldID).Scan(&n))
				return n
			}
			before := count()
			id, busy, err := d.ClaimWatchmanOwnerRestart(t.Context(), oldID, 1, now)
			require.NoError(t, err)
			assert.Equal(t, tc.busy, busy)
			if tc.busy {
				assert.Zero(t, id)
				assert.Equal(t, before, count(), "nothing claimed")
				return
			}
			c, err := d.WatchmanRestartClaimFor(oldID, now)
			require.NoError(t, err)
			require.NotNil(t, c)
			assert.Equal(t, WatchmanRestartClaim{ID: id, StartedAt: now}, *c)
		})
	}
}

// TestHandOverCheckinRestart_EndsTheOwedRestart: the hand-over takes the stall
// watch's owed-restart marker with it, also off a session that stays handed over
// for its open work; a refused hand-over leaves the restart owed.
func TestHandOverCheckinRestart_EndsTheOwedRestart(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	owed := func(armed bool) (oldID int64) {
		t.Helper()
		oldID = newTestSession(t, d, wb)
		if armed {
			require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: oldID, ArmedAt: at, ArmedBy: "cli"}))
		}
		require.NoError(t, d.UpsertWatchmanStall(WatchmanStallRow{SessionID: oldID, StoppedAt: at, Pings: 3, LastDelivery: WatchmanStallRestarting}))
		return oldID
	}
	marker := func(id int64) string {
		t.Helper()
		st, err := d.WatchmanStall(id)
		require.NoError(t, err)
		require.NotNil(t, st)
		assert.Equal(t, 3, st.Pings, "the rest of the row stays")
		return st.LastDelivery
	}
	t.Run("handed over", func(t *testing.T) {
		oldID := owed(true)
		_, err := d.HandOverCheckinRestart(oldID, newTestSession(t, d, wb))
		require.NoError(t, err)
		assert.Empty(t, marker(oldID))
	})
	t.Run("kept for its open work", func(t *testing.T) {
		oldID := owed(true)
		_, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
			VALUES (?, ?, 'merge', 'round', ?, 'queued', ?)`, wb, oldID, oldID, wmTime(at))
		require.NoError(t, err)
		kept, err := d.HandOverCheckinRestart(oldID, newTestSession(t, d, wb))
		require.NoError(t, err)
		require.True(t, kept)
		assert.Empty(t, marker(oldID))
	})
	t.Run("refused", func(t *testing.T) {
		oldID := owed(false)
		_, err := d.HandOverCheckinRestart(oldID, newTestSession(t, d, wb))
		require.ErrorIs(t, err, ErrWatchmanTakenBack)
		assert.Equal(t, WatchmanStallRestarting, marker(oldID))
	})
}

// An owed restart of a session of the chain counts, but not one of a session
// being deleted: that one gets no replacement.
func TestWatchmanChainRestartOwedIn(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	target := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Ship it")
	oldID, id := newTestSession(t, d, wb), newTestSession(t, d, wb)
	_, err := d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, ok, session_id, replaces_session_id) VALUES (?, 'restart', ?, 1, ?, ?)`,
		target, wmTime(at), id, oldID)
	require.NoError(t, err)
	owed := func() bool {
		t.Helper()
		got, err := WatchmanChainRestartOwedIn(context.Background(), d, id)
		require.NoError(t, err)
		return got
	}
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: oldID, ArmedAt: at, ArmedBy: "cli"}))
	assert.False(t, owed())
	require.NoError(t, d.UpsertWatchmanStall(WatchmanStallRow{SessionID: oldID, StoppedAt: at, Pings: 3, LastDelivery: WatchmanStallRestarting}))
	assert.True(t, owed())
	_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, wmTime(at), oldID)
	require.NoError(t, err)
	assert.False(t, owed())
}

// The session of a start that gave way goes with its claim, unless somebody
// launched it meanwhile or deletes it; an owner's line that its unsent prompt
// held waits again.
func TestDropWatchmanStartSession(t *testing.T) {
	for name, tc := range map[string]struct {
		change string
		kept   bool
	}{
		"never launched":   {"", false},
		"launched since":   {`UPDATE terminal_sessions SET launch_gen = 1`, true},
		"is being deleted": {`UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T09:00:00Z'`, true},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			id := newTestSession(t, d, wb)
			target := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Ship it")
			now := wmTime(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
			const line = "The owner did it: Sign in."
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`UPDATE terminal_sessions SET held_prompt = ?`, []any{"Go. " + line}},
				{`INSERT INTO watchman_lines (session_id, line, created_at, delivered_at, delivery) VALUES (?, ?, ?, ?, ?)`,
					[]any{id, line, now, now, WatchmanLineOpened}},
				{`INSERT INTO watchman_starts (id, target_id, cause, started_at, session_id) VALUES (5, ?, 'restart', ?, ?)`, []any{target, now, id}},
			} {
				_, err := d.Exec(q.sql, q.args...)
				require.NoError(t, err)
			}
			if tc.change != "" {
				_, err := d.Exec(tc.change)
				require.NoError(t, err)
			}
			require.NoError(t, d.DropWatchmanStartSession(context.Background(), 5, id))
			var rows, claims int
			var waits bool
			require.NoError(t, d.QueryRow(`SELECT (SELECT COUNT(*) FROM terminal_sessions), (SELECT COUNT(*) FROM watchman_starts),
				(SELECT delivered_at IS NULL FROM watchman_lines)`).Scan(&rows, &claims, &waits))
			assert.Zero(t, claims)
			assert.Equal(t, tc.kept, rows == 1)
			assert.Equal(t, tc.kept, !waits)
		})
	}
}
