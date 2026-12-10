package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
)

// step is one status a task entered, at an RFC 3339 time.
type step struct{ status, at string }

// moves creates a task under parent whose history is exactly steps.
func moves(t *testing.T, d *db.DB, wb, parent int64, title string, steps ...step) int64 {
	t.Helper()
	id := newTarget(t, d, wb, parent)
	exec(t, d, `UPDATE targets SET text = ? WHERE id = ?`, title, id)
	exec(t, d, `UPDATE target_status_history SET changed_at = '2026-12-01T08:00:00Z' WHERE target_id = ?`, id)
	for _, s := range steps {
		exec(t, d, `UPDATE targets SET status = ? WHERE id = ?`, s.status, id)
		exec(t, d, `UPDATE target_status_history SET changed_at = ?
			WHERE id = (SELECT MAX(id) FROM target_status_history WHERE target_id = ?)`, s.at, id)
	}
	return id
}

func progress(t *testing.T, d *db.DB, wb, session int64, now time.Time) Progress {
	t.Helper()
	p, err := LoadProgress(context.Background(), d, wb, session, now)
	require.NoError(t, err)
	return p
}

// newItem plants a finished watchman item of a session.
func newItem(t *testing.T, d *db.DB, wb, session int64, kind, outcome, feedback, choice, at string) {
	t.Helper()
	exec(t, d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, feedback, question, choice, created_at, decided_at)
		VALUES (?, ?, ?, 'session', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), 'done', ?, ?, 'Which cache?', ?, ?, ?)`,
		wb, session, kind, outcome, feedback, choice, at, at)
}

func utc(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestProgress_StagesFromStatusHistory(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	plan := moves(t, d, wb, root, "plan")
	phase := newTarget(t, d, wb, root)
	code := moves(t, d, wb, phase, "code", step{"in_progress", "2026-12-10T08:30:00Z"})
	review := moves(t, d, wb, phase, "review", step{"in_progress", "2026-12-10T06:00:00Z"}, step{"in_review", "2026-12-10T08:00:00Z"})
	merged := moves(t, d, wb, root, "merged", step{"in_review", "2026-12-09T08:00:00Z"}, step{"done", "2026-12-09T09:00:00Z"})
	moves(t, d, wb, 0, "outside the subtree", step{"in_progress", "2026-12-10T08:00:00Z"})
	judge(t, d, mustSet(t, d, root, 0, "a", "b").Criteria[0].ID, "met")
	lead, worker := newSession(t, d, wb, "claude", root), newSession(t, d, wb, "codex", code)
	finished, shell := newSession(t, d, wb, "claude", review), newSession(t, d, wb, "shell", plan)
	exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:00:00.000Z' WHERE id = ?`, finished)
	require.NotZero(t, shell)

	p := progress(t, d, wb, lead, testNow)
	assert.Equal(t, []TaskProgress{
		{TargetID: plan, Title: "plan", Stage: "plan", SinceChange: testNow.Sub(utc("2026-12-01T08:00:00Z")), Rounds: []Round{}},
		{TargetID: code, Title: "code", Stage: "code", Now: "code", SinceChange: 30 * time.Minute, SessionID: worker, Rounds: []Round{}},
		{TargetID: review, Title: "review", Stage: "review", Now: "review", SinceChange: time.Hour,
			Rounds: []Round{{Start: utc("2026-12-10T08:00:00Z")}}},
		{TargetID: merged, Title: "merged", Stage: "merged", SinceChange: 24 * time.Hour,
			Rounds: []Round{{Start: utc("2026-12-09T08:00:00Z"), End: utc("2026-12-09T09:00:00Z")}}},
	}, p.Items, "leaves only: a parent's status is derived and never enters review")
	p.Items, p.Timeline = nil, nil
	assert.Equal(t, Progress{TargetID: root, Met: 1, Total: 2, Merged: 1, Tasks: 4, Running: 2, RoundsToday: 1}, p)
}

func TestProgress_SentBackRound(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	moves(t, d, wb, root, "task",
		step{"in_review", "2026-12-10T05:00:00Z"}, step{"in_progress", "2026-12-10T06:00:00Z"},
		step{"in_review", "2026-12-10T07:00:00Z"}, step{"done", "2026-12-10T08:00:00Z"})
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 1)
	assert.Equal(t, []Round{
		{Start: utc("2026-12-10T05:00:00Z"), End: utc("2026-12-10T06:00:00Z"), SentBack: true},
		{Start: utc("2026-12-10T07:00:00Z"), End: utc("2026-12-10T08:00:00Z")},
	}, p.Items[0].Rounds)
	assert.Equal(t, 2, p.RoundsToday)
}

func TestProgress_BlockedKeepsLastStage(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	moves(t, d, wb, root, "in review", step{"in_review", "2026-12-10T07:00:00Z"}, step{"blocked", "2026-12-10T08:00:00Z"})
	moves(t, d, wb, root, "in code", step{"in_review", "2026-12-10T06:00:00Z"}, step{"in_progress", "2026-12-10T07:00:00Z"},
		step{"blocked", "2026-12-10T08:00:00Z"})
	moves(t, d, wb, root, "never started", step{"blocked", "2026-12-10T08:00:00Z"})
	bare := moves(t, d, wb, root, "no history", step{"blocked", "2026-12-10T08:00:00Z"})
	exec(t, d, `DELETE FROM target_status_history WHERE target_id = ?`, bare)
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 4)
	for i, want := range []string{"review", "code", "plan", "plan"} {
		assert.Equal(t, want, p.Items[i].Stage, p.Items[i].Title)
		assert.True(t, p.Items[i].Blocked)
	}
	assert.Zero(t, p.Items[3].SinceChange, "no history: unknown")
	assert.Empty(t, p.Items[3].Rounds)
}

func TestProgress_SnoozedShowsPlan(t *testing.T) {
	kyiv := time.FixedZone("EET", 2*60*60)
	for until, want := range map[string]*time.Time{
		"2026-12-14":           new(time.Date(2026, 12, 14, 0, 0, 0, 0, kyiv)),
		"2026-12-14T10:30":     new(time.Date(2026, 12, 14, 10, 30, 0, 0, kyiv)),
		"2026-12-14T10:30:00Z": new(utc("2026-12-14T10:30:00Z")),
		"":                     nil,
		"next week":            nil, // `targets snooze` stores its argument as typed
	} {
		t.Run(until, func(t *testing.T) {
			d, wb := board(t)
			root := newTarget(t, d, wb, 0)
			id := moves(t, d, wb, root, "task", step{"in_progress", "2026-12-10T07:00:00Z"}, step{"snoozed", "2026-12-10T08:00:00Z"})
			exec(t, d, `UPDATE targets SET snooze_until = ? WHERE id = ?`, until, id)
			p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow.In(kyiv))
			require.Len(t, p.Items, 1)
			assert.Equal(t, "plan", p.Items[0].Stage)
			if want == nil {
				assert.Nil(t, p.Items[0].SnoozedUntil)
				return
			}
			require.NotNil(t, p.Items[0].SnoozedUntil)
			assert.True(t, want.Equal(*p.Items[0].SnoozedUntil), "%s", p.Items[0].SnoozedUntil)
		})
	}
}

func TestProgress_DismissedHidden(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	kept := moves(t, d, wb, root, "kept")
	gone := moves(t, d, wb, root, "gone", step{"in_review", "2026-12-10T07:00:00Z"}, step{"dismissed", "2026-12-10T08:00:00Z"})
	phase := newTarget(t, d, wb, root)
	moves(t, d, wb, phase, "under a dismissed phase", step{"in_review", "2026-12-10T07:00:00Z"})
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, phase)
	newSession(t, d, wb, "claude", gone)
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 1)
	assert.Equal(t, kept, p.Items[0].TargetID)
	assert.Equal(t, 1, p.Tasks)
	assert.Equal(t, 1, p.Running, "the lead only")
	assert.Zero(t, p.RoundsToday)
	assert.Empty(t, p.Timeline)
}

func TestProgress_TimelineTodayNewestFirstCap50(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	g := mustSet(t, d, root, 0, "tests pass", "docs")
	exec(t, d, `DELETE FROM watchman_criterion_events`)
	event := func(criterion int64, at, verdict, by string) {
		exec(t, d, `INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, by) VALUES (?, ?, ?, ?, ?)`,
			root, criterion, at, verdict, by)
	}
	event(g.Criteria[0].ID, "2026-12-10T08:10:00Z", "met", "judge")
	event(g.Criteria[1].ID, "2026-12-10T08:05:00Z", "open", "owner_edit")
	event(999, "2026-12-10T08:04:00Z", "not_met", "judge")
	event(g.Criteria[1].ID, "2026-12-09T08:05:00Z", "met", "judge")
	task := moves(t, d, wb, root, "task", step{"in_progress", "2026-12-10T08:20:00Z"}, step{"in_review", "2026-12-10T08:30:00Z"})
	newItem(t, d, wb, s, "ask", "answered", "", "sqlite\nbecause", "2026-12-10T08:15:00Z")
	newItem(t, d, wb, s, "ask", "parked", "", "", "2026-12-10T08:14:00Z")
	newItem(t, d, wb, s, "merge", "merged", "", "PR #7 into main", "2026-12-10T08:40:00Z")
	newItem(t, d, wb, s, "ask", "answered", "", "yesterday's", "2026-12-09T08:15:00Z")
	newItem(t, d, wb, newSession(t, d, wb, "claude", 0), "ask", "answered", "", "another session's", "2026-12-10T08:15:00Z")

	ref := func(kind string, id int64) string { return fmt.Sprintf("%s:%d", kind, id) }
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, []TimelineEvent{
		{utc("2026-12-10T08:40:00Z"), "merge", "Merged PR #7 into main", "item:3"},
		{utc("2026-12-10T08:30:00Z"), "status", "task: Code → Review", ref("target", task)},
		{utc("2026-12-10T08:20:00Z"), "status", "task: Plan → Code", ref("target", task)},
		{utc("2026-12-10T08:15:00Z"), "watchman", "Which cache? → sqlite", "item:1"},
		{utc("2026-12-10T08:14:00Z"), "watchman", "Which cache? (parked)", "item:2"},
		{utc("2026-12-10T08:10:00Z"), "criterion", "tests pass: met", ref("criterion", g.Criteria[0].ID)},
		{utc("2026-12-10T08:05:00Z"), "criterion", "docs: open", ref("criterion", g.Criteria[1].ID)},
		{utc("2026-12-10T08:04:00Z"), "criterion", "Removed criterion: not met", "criterion:999"},
	}, p.Timeline)

	for i := range 60 {
		event(g.Criteria[0].ID, fmt.Sprintf("2026-12-10T07:%02d:00Z", i), "met", "judge")
	}
	p = progress(t, d, wb, s, testNow)
	require.Len(t, p.Timeline, 50)
	assert.Equal(t, "merge", p.Timeline[0].Kind)
	assert.Equal(t, utc("2026-12-10T07:18:00Z"), p.Timeline[49].At, "the oldest are cut")
}

// Today is the owner's local day: from local midnight, not UTC's.
func TestProgress_TodayIsLocal(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.FixedZone("EET", 2*60*60)) // 23:00 UTC on the 9th
	before := moves(t, d, wb, root, "before", step{"in_review", "2026-12-09T21:59:59Z"})
	after := moves(t, d, wb, root, "after", step{"in_review", "2026-12-09T22:00:00Z"})
	s := newSession(t, d, wb, "claude", root)
	newItem(t, d, wb, s, "ask", "answered", "", "before", "2026-12-09T21:59:59.9Z")
	newItem(t, d, wb, s, "ask", "answered", "", "after", "2026-12-09T22:00:00.5Z")
	require.NotZero(t, before)

	p := progress(t, d, wb, s, now)
	assert.Equal(t, 1, p.RoundsToday)
	require.Len(t, p.Timeline, 2)
	assert.Equal(t, "Which cache? → after", p.Timeline[0].Text)
	assert.Equal(t, fmt.Sprintf("target:%d", after), p.Timeline[1].Ref)
}

// Decisions follow the journal's rule; neither counter is limited to today.
func TestProgress_DecisionsAndCorrections(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s, worker := newSession(t, d, wb, "claude", root), newSession(t, d, wb, "claude", moves(t, d, wb, root, "task"))
	exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:00:00.000Z' WHERE id = ?`, worker)
	at := "2026-12-08T08:00:00Z"
	newItem(t, d, wb, s, "ask", "answered", "corrected", "a", at)
	newItem(t, d, wb, s, "review_code", "approved", "ok", "", at)
	newItem(t, d, wb, worker, "merge", "merged", "", "PR #7", at)
	newItem(t, d, wb, s, "ask", "parked", "", "", at)
	newItem(t, d, wb, s, "ask", "owner_first", "", "", at)
	newItem(t, d, wb, s, "ask", "superseded", "", "", at)
	newItem(t, d, wb, s, "check", "answered", "", "", at)
	exec(t, d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, created_at) VALUES (?, ?, 'ask', 'ask', 1, ?)`, wb, s, at)
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, 3, p.Decisions)
	assert.Equal(t, 1, p.Corrections)
}

func TestProgress_Empty(t *testing.T) {
	d, wb := board(t)
	loose := newSession(t, d, wb, "claude", 0)
	newItem(t, d, wb, loose, "ask", "answered", "", "sqlite", "2026-12-10T08:00:00Z")
	p := progress(t, d, wb, loose, testNow)
	assert.Equal(t, Progress{Running: 1, Decisions: 1, Items: []TaskProgress{},
		Timeline: []TimelineEvent{{utc("2026-12-10T08:00:00Z"), "watchman", "Which cache? → sqlite", "item:1"}}}, p, "no target")

	root := newTarget(t, d, wb, 0)
	p = progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	assert.Equal(t, Progress{TargetID: root, Running: 1, Items: []TaskProgress{}, Timeline: []TimelineEvent{}}, p, "no sub-targets, no goal")
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "null", "empty lists are []")
}

func TestProgress_UnknownSession(t *testing.T) {
	d, wb := board(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	_, err = LoadProgress(context.Background(), d, wb, newSession(t, d, other, "claude", 0), testNow)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
	_, err = LoadProgress(context.Background(), d, wb, 999, testNow)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
}

// The report is read before the snapshot: what another process changes in
// between shows as the snapshot has it.
func TestProgress_ChangedBetweenReads(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	gone := moves(t, d, wb, root, "gone", step{"in_progress", "2026-12-10T08:00:00Z"})
	moved := moves(t, d, wb, root, "moved", step{"in_progress", "2026-12-10T08:00:00Z"})
	s := newSession(t, d, wb, "claude", root)
	now, err := reportNow(context.Background(), d, wb, s)
	require.NoError(t, err)
	require.Len(t, now, 2)

	exec(t, d, `DELETE FROM targets WHERE id = ?`, gone)
	exec(t, d, `UPDATE targets SET status = 'done' WHERE id = ?`, moved)
	p, err := loadSnapshot(context.Background(), d, wb, s, now, testNow)
	require.NoError(t, err)
	require.Len(t, p.Items, 1)
	assert.Equal(t, "merged", p.Items[0].Stage)
	assert.Empty(t, p.Items[0].Now, "the report's line was about the old status")

	exec(t, d, `DELETE FROM targets WHERE id = ?`, root)
	p, err = loadSnapshot(context.Background(), d, wb, s, now, testNow)
	require.NoError(t, err)
	assert.Zero(t, p.TargetID)
	assert.Empty(t, p.Items)

	exec(t, d, `DELETE FROM terminal_sessions WHERE id = ?`, s)
	_, err = loadSnapshot(context.Background(), d, wb, s, now, testNow)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
}

// One connection (a nested read would hang), query_only (a write would
// fail), and as many statements for 41 tasks as for one.
func TestProgress_ReadOnlyAndFlatQueryCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	defer d.Close()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	task := func() {
		id := moves(t, d, wb, root, "task", step{"in_review", "2026-12-10T08:00:00Z"})
		newItem(t, d, wb, newSession(t, d, wb, "codex", id), "ask", "answered", "", "a", "2026-12-10T08:00:00Z")
	}
	var n atomic.Int64
	pool := sql.OpenDB(countingConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, &n})
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	_, err = pool.Exec(`PRAGMA query_only = ON`)
	require.NoError(t, err)
	load := func() (Progress, int64) {
		n.Store(0)
		p := progress(t, &db.DB{DB: pool}, wb, s, testNow)
		return p, n.Load()
	}
	task()
	p, one := load()
	require.Equal(t, 1, p.Tasks)
	for range 40 {
		task()
	}
	p, many := load()
	assert.Equal(t, 41, p.Tasks)
	assert.Equal(t, 42, p.Running)
	assert.Equal(t, one, many)
}
