package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanblock"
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
	p, err := LoadProgress(context.Background(), d, wb, session, now, nil)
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
		{TargetID: code, Title: "code", Stage: "code", SinceChange: 30 * time.Minute, SessionID: worker, Rounds: []Round{}},
		{TargetID: review, Title: "review", Stage: "review", SinceChange: time.Hour,
			Rounds: []Round{{Start: utc("2026-12-10T08:00:00Z")}}},
		{TargetID: merged, Title: "merged", Stage: "merged", SinceChange: 24 * time.Hour,
			Rounds: []Round{{Start: utc("2026-12-09T08:00:00Z"), End: utc("2026-12-09T09:00:00Z")}}},
	}, p.Items, "leaves only: a parent's status is derived and never enters review")
	p.Items, p.Timeline, p.Criteria = nil, nil, nil
	assert.Equal(t, Progress{TargetID: root, Met: 1, Total: 2, Merged: 1, Tasks: 4, Running: 2, RoundsToday: 1,
		RootSessionID: lead, Elsewhere: []ElsewhereTarget{}}, p, "the lead on the root is no task")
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
	for _, outcome := range []string{"parked", "handed"} { // the owner marked them done
		newItem(t, d, wb, s, "ask", outcome, "", "", at)
		exec(t, d, `UPDATE watchman_items SET owner_done_at = ? WHERE id = (SELECT MAX(id) FROM watchman_items)`, at)
	}
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, 3, p.Decisions)
	assert.Equal(t, 1, p.Corrections)
}

func TestProgress_Empty(t *testing.T) {
	d, wb := board(t)
	loose := newSession(t, d, wb, "claude", 0)
	newItem(t, d, wb, loose, "ask", "answered", "", "sqlite", "2026-12-10T08:00:00Z")
	p := progress(t, d, wb, loose, testNow)
	assert.Equal(t, Progress{Running: 1, Decisions: 1, Items: []TaskProgress{}, Criteria: []CriterionProgress{}, Elsewhere: []ElsewhereTarget{}, RootSessionID: loose,
		Timeline: []TimelineEvent{{utc("2026-12-10T08:00:00Z"), "watchman", "Which cache? → sqlite", "item:1"}}}, p, "no target")

	root := newTarget(t, d, wb, 0)
	lead := newSession(t, d, wb, "claude", root)
	p = progress(t, d, wb, lead, testNow)
	assert.Equal(t, Progress{TargetID: root, Running: 1, Items: []TaskProgress{}, Timeline: []TimelineEvent{}, RootSessionID: lead,
		Criteria: []CriterionProgress{}, Elsewhere: []ElsewhereTarget{}}, p, "no sub-targets, no goal")
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "null", "empty lists are []")
}

func TestProgress_UnknownSession(t *testing.T) {
	d, wb := board(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	_, err = LoadProgress(context.Background(), d, wb, newSession(t, d, other, "claude", 0), testNow, nil)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
	_, err = LoadProgress(context.Background(), d, wb, 999, testNow, nil)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
}

// working marks a session's agent as working.
func working(t *testing.T, d *db.DB, session int64) {
	t.Helper()
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, session)
}

func TestProgress_NowIsTheWorkingSessionsActivity(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	task := func(title, state string) int64 {
		s := newSession(t, d, wb, "claude", moves(t, d, wb, root, title, step{"in_progress", "2026-12-10T08:30:00Z"}))
		exec(t, d, `UPDATE terminal_sessions SET agent_state = NULLIF(?, '') WHERE id = ?`, state, s)
		return s
	}
	busy, silent := task("busy", "working"), task("between calls", "working")
	task("waiting", "waiting")
	task("approval", "approval")
	task("never reported", "")
	moves(t, d, wb, root, "no session", step{"in_progress", "2026-12-10T08:30:00Z"})
	lead := newSession(t, d, wb, "claude", root)
	working(t, d, lead)

	var read []int64
	p, err := LoadProgress(context.Background(), d, wb, lead, testNow, func(_ context.Context, session int64) Activity {
		read = append(read, session)
		return Activity{Text: map[int64]string{busy: " make test\nsecond line", lead: "Read plan.md"}[session], Tool: "Bash",
			Detail: "Run the tests"}
	})
	require.NoError(t, err)
	assert.Equal(t, []int64{busy, silent, lead}, read, "once per task and for the root, working sessions only")
	assert.Equal(t, lead, p.RootSessionID)
	assert.Equal(t, "Read plan.md", p.RootNow, "the root's activity, though the root is no task")
	assert.Equal(t, 6, p.Tasks)
	require.Len(t, p.Items, 6)
	assert.Equal(t, "make test", p.Items[0].Now, "one line")
	for _, it := range p.Items[1:] {
		assert.Empty(t, it.Now, it.Title)
	}

	p.Items[0].Now, p.RootNow = "", ""
	assert.Equal(t, p, progress(t, d, wb, lead, testNow), "without a reader the rest is the same")
}

// The link and the activity follow the session that was active last, as
// sessionstart's latestTargetSession picks it.
func TestProgress_TaskSessionIsTheLastActive(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	task, tie := moves(t, d, wb, root, "task"), moves(t, d, wb, root, "tie")
	at := func(target int64, active string) int64 {
		s := newSession(t, d, wb, "claude", target)
		exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, active, s)
		return s
	}
	older := at(task, "2026-12-10T08:50:00Z")
	newer := at(task, "2026-12-10T08:00:00Z")
	at(tie, "2026-12-10T08:00:00Z")
	last := at(tie, "2026-12-10T08:00:00Z")
	working(t, d, newer)
	working(t, d, last)

	var read []int64
	p, err := LoadProgress(context.Background(), d, wb, newSession(t, d, wb, "claude", root), testNow,
		func(_ context.Context, session int64) Activity { read = append(read, session); return Activity{} })
	require.NoError(t, err)
	require.Len(t, p.Items, 2)
	assert.Equal(t, older, p.Items[0].SessionID)
	assert.Equal(t, last, p.Items[1].SessionID, "a tie goes to the highest id")
	assert.Equal(t, []int64{last}, read, "the linked session of the first task does not work")
	assert.Equal(t, 5, p.Running)
}

// A helper that inherited the target stands for the task, and for the goal,
// only when no other session is on it.
func TestProgress_AHelperIsNotTheTasksSession(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	task, alone := moves(t, d, wb, root, "task"), moves(t, d, wb, root, "alone")
	at := func(target int64, active string, inherited int) int64 {
		s := newSession(t, d, wb, "claude", target)
		exec(t, d, `UPDATE terminal_sessions SET last_active_at = ?, target_inherited = ? WHERE id = ?`, active, inherited, s)
		return s
	}
	const older, newer = "2026-12-10T08:00:00Z", "2026-12-10T08:50:00Z"
	rootOwn := at(root, older, 0)
	at(root, newer, 1)
	own := at(task, older, 2)
	at(task, newer, 1)
	helper := at(alone, newer, 1)

	p, err := LoadProgress(context.Background(), d, wb, rootOwn, testNow,
		func(context.Context, int64) Activity { return Activity{} })
	require.NoError(t, err)
	require.Len(t, p.Items, 2)
	assert.Equal(t, own, p.Items[0].SessionID)
	assert.Equal(t, helper, p.Items[1].SessionID)
	assert.Equal(t, rootOwn, p.RootSessionID)
}

// An item that names a target belongs to that target, whichever session it
// came from; only one without a target follows its session.
func TestProgress_ItemsFollowTheirTarget(t *testing.T) {
	const at = "2026-12-10T08:00:00Z"
	d, wb := board(t)
	old, root := newTarget(t, d, wb, 0), newTarget(t, d, wb, 0)
	kept := moves(t, d, wb, root, "kept")
	gone := moves(t, d, wb, root, "gone")
	s, worker := newSession(t, d, wb, "claude", old), newSession(t, d, wb, "claude", kept)
	about := func(session, target int64, choice string) {
		newItem(t, d, wb, session, "ask", "answered", "corrected", choice, at)
		exec(t, d, `UPDATE watchman_items SET target_id = NULLIF(?, 0) WHERE id = (SELECT MAX(id) FROM watchman_items)`, target)
	}
	about(s, old, "old goal")
	exec(t, d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, root, s)
	about(s, root, "new goal")
	about(s, 0, "untargeted")
	about(worker, kept, "task")
	about(worker, 0, "task, untargeted")
	about(s, gone, "dismissed")
	about(newSession(t, d, wb, "claude", 0), kept, "from a session outside")
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, gone)
	choices := func() (out []string) {
		p := progress(t, d, wb, s, testNow)
		for _, ev := range p.Timeline {
			if ev.Kind == "watchman" {
				out = append(out, strings.TrimPrefix(ev.Text, "Which cache? → "))
			}
		}
		assert.Len(t, out, p.Decisions)
		assert.Len(t, out, p.Corrections)
		return out
	}
	assert.ElementsMatch(t, []string{"new goal", "untargeted", "task", "task, untargeted", "from a session outside"}, choices())

	exec(t, d, `UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, s)
	assert.ElementsMatch(t, []string{"old goal", "new goal", "untargeted", "dismissed"}, choices(), "no target: the session's own items")
}

// A merge the owner made is on the timeline but is no decision of Watchman's;
// one that still waits for him, with its card up, is neither.
func TestProgress_OwnerMergeIsNoDecision(t *testing.T) {
	const at = "2026-12-10T08:00:00Z"
	d, wb := board(t)
	s := newSession(t, d, wb, "claude", newTarget(t, d, wb, 0))
	for _, rationale := range []string{"merge commit abc", db.WatchmanMergedByOwner, db.WatchmanSettledByOwner, db.WatchmanMergedBySomeoneElse} {
		newItem(t, d, wb, s, "merge", "merged", "", rationale, at)
		exec(t, d, `UPDATE watchman_items SET rationale = choice WHERE id = (SELECT MAX(id) FROM watchman_items)`)
	}
	newItem(t, d, wb, s, "merge", "", "", "waits", at)
	exec(t, d, `UPDATE watchman_items SET state = 'queued', decided_at = NULL, owner_merge_since = ?, owner_merge_card = '{"pr":7}'
		WHERE id = (SELECT MAX(id) FROM watchman_items)`, at)

	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, 1, p.Decisions, "only Watchman's own merge")
	assert.Len(t, p.Timeline, 4, "every merge that landed")
}

// A session being deleted reads as already deleted: it has no progress, and
// its items without a target leave the others' progress. A finished one counts.
func TestProgress_DeletingSessionIsGone(t *testing.T) {
	const at = "2026-12-10T08:00:00Z"
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	task := moves(t, d, wb, root, "task")
	lead, finished, deleting := newSession(t, d, wb, "claude", root), newSession(t, d, wb, "claude", task), newSession(t, d, wb, "claude", task)
	newItem(t, d, wb, finished, "ask", "answered", "corrected", "finished", at)
	newItem(t, d, wb, deleting, "ask", "answered", "corrected", "deleting", at)
	newItem(t, d, wb, deleting, "ask", "answered", "corrected", "deleting, about the task", at)
	exec(t, d, `UPDATE watchman_items SET target_id = ? WHERE id = (SELECT MAX(id) FROM watchman_items)`, task)
	exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:30:00.000Z' WHERE id IN (?, ?)`, finished, deleting)
	require.Equal(t, 3, progress(t, d, wb, lead, testNow).Decisions)

	exec(t, d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T08:40:00.000Z' WHERE id = ?`, deleting)
	p := progress(t, d, wb, lead, testNow)
	assert.Equal(t, 2, p.Decisions)
	assert.Equal(t, 2, p.Corrections)
	var texts []string
	for _, ev := range p.Timeline {
		texts = append(texts, ev.Text)
	}
	assert.ElementsMatch(t, []string{"Which cache? → finished", "Which cache? → deleting, about the task"}, texts)
	_, err := LoadProgress(context.Background(), d, wb, deleting, testNow, nil)
	assert.ErrorIs(t, err, db.ErrTerminalSessionNotFound)

	exec(t, d, `DELETE FROM terminal_sessions WHERE id = ?`, deleting)
	assert.Equal(t, p, progress(t, d, wb, lead, testNow), "the same once the row is gone")
}

// A child on another workbench's board is neither a task nor what makes its
// parent a phase.
func TestProgress_OtherWorkbenchHidden(t *testing.T) {
	d, wb := board(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	root := newTarget(t, d, wb, 0)
	task := moves(t, d, wb, root, "task", step{"in_review", "2026-12-10T08:00:00Z"})
	for _, parent := range []int64{root, task} {
		foreign := moves(t, d, other, 0, "foreign", step{"in_review", "2026-12-10T08:00:00Z"})
		exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, parent, foreign)
	}
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 1)
	assert.Equal(t, task, p.Items[0].TargetID)
	assert.Equal(t, 1, p.RoundsToday)
	assert.Len(t, p.Timeline, 1)

	root = newTarget(t, d, other, 0)
	exec(t, d, `UPDATE targets SET parent_id = ? WHERE id = ?`, root, task)
	assert.Empty(t, progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow).Items, "a root on another board has no tasks here")
}

// Blocking a review ends its round and is no "sent back", whatever follows.
func TestProgress_ReviewInterruptedByBlocked(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	first := Round{Start: utc("2026-12-10T05:00:00Z"), End: utc("2026-12-10T06:00:00Z")}
	for _, next := range []string{"in_review", "in_progress"} {
		moves(t, d, wb, root, next, step{"in_review", "2026-12-10T05:00:00Z"}, step{"blocked", "2026-12-10T06:00:00Z"},
			step{next, "2026-12-10T07:00:00Z"})
	}
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 2)
	assert.Equal(t, []Round{first, {Start: utc("2026-12-10T07:00:00Z")}}, p.Items[0].Rounds)
	assert.Equal(t, []Round{first}, p.Items[1].Rounds)
	assert.Equal(t, 3, p.RoundsToday)
}

// One connection (a nested read would hang, the activity reader's too), query_only (a write would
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
		worker := newSession(t, d, wb, "codex", id)
		working(t, d, worker)
		newItem(t, d, wb, worker, "ask", "answered", "", "a", "2026-12-10T08:00:00Z")
	}
	var n atomic.Int64
	pool := sql.OpenDB(countingConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, &n})
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	_, err = pool.Exec(`PRAGMA query_only = ON`)
	require.NoError(t, err)
	load := func() (Progress, int64) {
		n.Store(0)
		var reads int64
		one := &db.DB{DB: pool}
		p, err := LoadProgress(context.Background(), one, wb, s, testNow, func(ctx context.Context, session int64) Activity {
			reads++
			require.Zero(t, pool.Stats().InUse, "the snapshot is closed; a read here would hang")
			var kind string
			assert.NoError(t, one.QueryRowContext(ctx, `SELECT kind FROM terminal_sessions WHERE id = ?`, session).Scan(&kind))
			return Activity{Text: kind}
		})
		require.NoError(t, err)
		require.EqualValues(t, p.Tasks, reads)
		assert.Equal(t, "codex", p.Items[0].Now)
		return p, n.Load() - reads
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

// A guard denial's command goes neither into the timeline, which the phone
// gets, nor into the chat's prompt; Redact does not know every secret.
func TestProgress_GuardDenialHidesTheCommand(t *testing.T) {
	const command = "deploy --target internal-host -p hunter2"
	require.Equal(t, command, watchman.Redact(command), "a command Redact does not catch")
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	lead := newSession(t, d, wb, "claude", goal)
	arm(t, d, lead, "cli")
	for _, question := range []string{
		"release — Bash: " + command,
		"outward — mcp__chat__send: " + command,
		"unreadable — (unknown tool): " + command,
		"release — " + command, // none of these is what the hook writes
		command + " — Bash: x",
		command,
		"",
	} {
		require.NoError(t, d.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: wb, SessionID: lead, TargetID: goal, Question: question, ParkReason: "release"}, testNow))
	}
	want := []string{"release — Bash", "outward — mcp__chat__send", "unreadable", "release", "guard", "guard", "guard"}

	var timeline []string
	for _, ev := range progress(t, d, wb, lead, testNow).Timeline {
		if strings.HasPrefix(ev.Ref, "item:") {
			assert.Equal(t, "watchman", ev.Kind)
			timeline = append(timeline, strings.TrimSuffix(ev.Text, " (parked)"))
		}
	}
	slices.Reverse(timeline) // it is newest first
	assert.Equal(t, want, timeline)

	_, prompt, _, err := composeAt(context.Background(), d, goalChat(t, d, goal), "t1", "Hi", 0, false, true, testNow, nil, t.Logf)
	require.NoError(t, err)
	assert.NotContains(t, prompt, "hunter2")
	var items []string
	for _, it := range dataOf(t, prompt).Items {
		items = append(items, it.Question)
	}
	assert.Equal(t, want, items)
}

// What became of a stopped command: the timeline, the session's journal and
// the chat's prompt show the limit, the tool and the title, never the command
// or a reason that quotes it; none of it is a decision.
func TestProgress_GuardAnswersShowTheirTitle(t *testing.T) {
	const command = "deploy --target internal-host -p hunter2"
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	lead := newSession(t, d, wb, "claude", goal)
	arm(t, d, lead, "cli")
	call := func(key string) db.GuardCall {
		return db.GuardCall{WorkbenchID: wb, SessionID: lead, TargetID: goal, Key: key, Text: command,
			Question: "unreadable — Bash: " + command, Limit: "unreadable"}
	}
	answer := func(key string, allow bool, o db.WatchmanOutcome) {
		t.Helper()
		id, _, err := d.QueueGuardCheck(call(key), testNow)
		require.NoError(t, err)
		it, err := d.LeaseArmedWatchmanItem(testNow, time.Minute, nil)
		require.NoError(t, err)
		require.Equal(t, id, it.ID)
		o.Rationale = "it runs " + command
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			_, err := d.AnswerGuardCheckTx(tx, id, *it.LeaseUntil, allow, o, testNow)
			return err
		}))
	}
	answer("k1", true, db.WatchmanOutcome{})
	answer("k2", false, db.WatchmanOutcome{})
	answer("k3", false, db.WatchmanOutcome{Error: "model unavailable"})
	require.NoError(t, d.RecordGuardRewrite(call("k4"), testNow))
	require.NoError(t, d.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: wb, SessionID: lead, TargetID: goal,
		Question: "release — Bash: " + command, ParkReason: "release"}, testNow))
	want := []string{"unreadable — Bash → Command allowed once", "unreadable — Bash → Command refused",
		"unreadable — Bash → Command not checked", "unreadable — Bash → Command sent back to rewrite", "release — Bash (parked)"}
	texts := func(events []TimelineEvent) (out []string) {
		for _, ev := range events {
			if strings.HasPrefix(ev.Ref, "item:") {
				out = append(out, ev.Text)
			}
		}
		slices.Reverse(out) // newest first
		return out
	}
	p := progress(t, d, wb, lead, testNow)
	assert.Equal(t, want, texts(p.Timeline))
	assert.Zero(t, p.Decisions)
	journals, err := LoadJournals(context.Background(), d, []int64{lead}, testNow)
	require.NoError(t, err)
	assert.Equal(t, want, texts(journals[lead]))

	_, prompt, _, err := composeAt(context.Background(), d, goalChat(t, d, goal), "t1", "Hi", 0, false, true, testNow, nil, t.Logf)
	require.NoError(t, err)
	assert.NotContains(t, prompt, "hunter2")
	var choices []string
	for _, it := range dataOf(t, prompt).Items {
		choices = append(choices, it.Question+" → "+it.Choice)
	}
	assert.Equal(t, append(want[:4:4], "release — Bash → "), choices)
}

// The phone reads by target, the CLI by session.
func TestProgress_ByTargetIsTheSessionsProgress(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	moves(t, d, wb, goal, "code", step{"in_progress", "2026-12-10T08:30:00Z"})
	lead, loose := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", 0)
	newItem(t, d, wb, lead, "ask", "answered", "", "yes", "2026-12-10T08:00:00Z")
	newItem(t, d, wb, loose, "ask", "answered", "corrected", "no", "2026-12-10T08:00:00Z")
	for session, key := range map[int64]ProgressKey{lead: {Workbench: wb, Target: goal}, loose: {Workbench: wb, Session: loose}} {
		got, err := LoadProgressOf(context.Background(), d, key, testNow, nil)
		require.NoError(t, err)
		assert.Equal(t, 1, got.Decisions)
		assert.Equal(t, progress(t, d, wb, session, testNow), got)
	}
}

// A read costs what its subtree holds, not what the board or the history of
// all targets does: the hub reads many targets in one publish cycle.
func TestProgress_ReadsOnlyTheSubtree(t *testing.T) {
	d, wb := board(t)
	explain := func(query string) string {
		rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, newTarget(t, d, wb, 0), wb)
		require.NoError(t, err)
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			plan.WriteString(detail + "\n")
		}
		require.NoError(t, rows.Err())
		return plan.String()
	}
	for name, query := range map[string]string{"tasks": tasksSQL, "history": historySQL} {
		plan := explain(query)
		assert.Contains(t, plan, "SEARCH t USING INDEX idx_targets_parent", name)
		assert.Contains(t, plan, "SEARCH c USING INDEX idx_targets_parent", name)
		assert.NotContains(t, plan, "idx_targets_project", name)
		assert.NotContains(t, plan, "SCAN h", name)
	}
}

// review plants a review round of session s taken at head.
func review(t *testing.T, d *db.DB, wb, s int64, head string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status, head_sha)
		VALUES (?, ?, '/tmp/acme', 'b', 't', 'sent', ?)`, wb, s, head)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// A task serves the criteria whose evidence (now or in the judge's past
// events) names it, its review round or the commit a round was taken at.
func TestProgress_ServesFromTheJudgesEvidence(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	byTarget := moves(t, d, wb, root, "by target")
	byReview := moves(t, d, wb, root, "by review")
	byCommit := moves(t, d, wb, root, "by commit")
	none := moves(t, d, wb, root, "none")
	round := review(t, d, wb, newSession(t, d, wb, "codex", byReview), "")
	review(t, d, wb, newSession(t, d, wb, "codex", byCommit), "abcdef0123456789")
	g := mustSet(t, d, root, 0, "first", "second", "third")
	c := func(i int) int64 { return g.Criteria[i].ID }
	exec(t, d, `UPDATE watchman_criteria SET verdict = 'met', evidence = ? WHERE id = ?`,
		`[{"kind":"target","ref":"#`+itoa(byTarget)+`","label":"x"},{"kind":"review","ref":"`+itoa(round)+`","label":"r"}]`, c(2))
	exec(t, d, `UPDATE watchman_criteria SET evidence = 'not json' WHERE id = ?`, c(1))
	exec(t, d, `INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, evidence, by) VALUES (?, ?, '2026-12-10T08:00:00Z', 'met', ?, 'judge')`,
		root, c(0), `[{"kind":"commit","ref":"ABCDEF0","label":"c"},{"kind":"target","ref":"`+itoa(byTarget)+`","label":"x"},{"kind":"commit","ref":"abc","label":"short"}]`)
	exec(t, d, `INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, evidence, by) VALUES (?, ?, '2026-12-10T08:00:00Z', 'open', ?, 'owner_edit')`,
		root, c(1), `[{"kind":"target","ref":"`+itoa(none)+`","label":"drafted"}]`)

	serves := map[int64][]int64{}
	for _, it := range progress(t, d, wb, s, testNow).Items {
		serves[it.TargetID] = it.Serves
	}
	assert.Equal(t, []int64{c(0), c(2)}, serves[byTarget], "in the goal's order, once each")
	assert.Equal(t, []int64{c(2)}, serves[byReview])
	assert.Equal(t, []int64{c(0)}, serves[byCommit])
	assert.Empty(t, serves[none], "the owner's edit is no evidence")
}

// Changes: the PR cache's row for the task's PR (its own folder first) or
// branch, and the heads of its review rounds, newest first.
func TestProgress_ChangesFromThePRCacheAndRounds(t *testing.T) {
	d, wb := board(t)
	db.SeedTestHomeFolders(t, d)
	var home int64
	require.NoError(t, d.QueryRow(`SELECT id FROM workbench_folders WHERE workbench_id = ? ORDER BY id LIMIT 1`, wb).Scan(&home))
	exec(t, d, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, wb)
	var other int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM workbench_folders`).Scan(&other))
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	withPR := moves(t, d, wb, root, "pr")
	exec(t, d, `UPDATE targets SET pr = 'https://example.com/acme/x/pull/42', workbench_folder_id = ? WHERE id = ?`, other, withPR)
	withBranch := moves(t, d, wb, root, "branch")
	exec(t, d, `UPDATE targets SET branch = 'wt/feature' WHERE id = ?`, withBranch)
	unchecked := moves(t, d, wb, root, "unchecked")
	exec(t, d, `UPDATE targets SET pr = '#7' WHERE id = ?`, unchecked)
	bare := moves(t, d, wb, root, "bare")
	for _, r := range []struct {
		folder     int64
		ref, state string
		pr         any
		at         string
	}{
		{home, "pr:42", "open", 42, "2026-12-10T09:00:00Z"},
		{other, "pr:42", "merged", 42, "2026-12-10T08:00:00Z"},
		{home, "branch:wt/feature", "open", 9, "2026-12-10T08:00:00Z"},
	} {
		exec(t, d, `INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, pr_number, additions, deletions, checked_at)
			VALUES (?, ?, ?, ?, ?, 120, 30, ?)`, wb, r.folder, r.ref, r.state, r.pr, r.at)
	}
	worker := newSession(t, d, wb, "codex", withPR)
	for _, head := range []string{"c1", "", "c2", "c1", "c3", "c4", "c5", "c6"} {
		review(t, d, wb, worker, head)
	}

	got := map[int64]TaskChanges{}
	for _, it := range progress(t, d, wb, s, testNow).Items {
		got[it.TargetID] = it.Changes
	}
	n := func(v int64) *int64 { return &v }
	assert.Equal(t, TaskChanges{PR: 42, PRState: "merged", Additions: n(120), Deletions: n(30), Commits: []string{"c6", "c5", "c4", "c3", "c1"}},
		got[withPR], "the row of the task's own folder; five newest heads, once each")
	assert.Equal(t, TaskChanges{PR: 9, PRState: "open", Branch: "wt/feature", Additions: n(120), Deletions: n(30)}, got[withBranch])
	assert.Equal(t, TaskChanges{PR: 7}, got[unchecked], "a PR the cache never checked")
	assert.Equal(t, TaskChanges{}, got[bare])

	// A session being deleted (PROJ-17) leaves the task's changes and what it serves.
	gone := newSession(t, d, wb, "codex", bare)
	review(t, d, wb, gone, "dead1")
	exec(t, d, `UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T10:00:00Z' WHERE id = ?`, gone)
	for _, it := range progress(t, d, wb, s, testNow).Items {
		if it.TargetID == bare {
			assert.Empty(t, it.Changes.Commits, "a deleting session's rounds are not the task's")
		}
	}
}

// Two folders hold the same PR number and branch name: a task reads only its
// own folder's rows, a task with no folder the home folder's, and a padded
// number keys as the cache does (pr:0042 = pr:42). Nothing falls back across
// folders (F2, F6).
func TestProgress_ChangesStayInTheTasksFolder(t *testing.T) {
	d, wb := board(t)
	db.SeedTestHomeFolders(t, d)
	var home int64
	require.NoError(t, d.QueryRow(`SELECT id FROM workbench_folders WHERE workbench_id = ? ORDER BY id LIMIT 1`, wb).Scan(&home))
	exec(t, d, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, wb)
	var other int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM workbench_folders`).Scan(&other))
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	homePR := moves(t, d, wb, root, "home pr")
	exec(t, d, `UPDATE targets SET pr = '#0042' WHERE id = ?`, homePR)
	homeBranch := moves(t, d, wb, root, "home branch")
	exec(t, d, `UPDATE targets SET branch = 'wt/shared' WHERE id = ?`, homeBranch)
	otherOnly := moves(t, d, wb, root, "other folder, never checked")
	exec(t, d, `UPDATE targets SET pr = '77', workbench_folder_id = ? WHERE id = ?`, other, otherOnly)
	for _, r := range []struct {
		folder     int64
		ref, state string
		at         string
	}{
		// The other folder's rows are newer: a fallback to "newest of any folder" would pick them.
		{home, "pr:42", "open", "2026-12-10T08:00:00Z"},
		{other, "pr:42", "merged", "2026-12-10T09:00:00Z"},
		{home, "branch:wt/shared", "open", "2026-12-10T08:00:00Z"},
		{other, "branch:wt/shared", "closed", "2026-12-10T09:00:00Z"},
		{home, "pr:77", "merged", "2026-12-10T09:00:00Z"},
	} {
		exec(t, d, `INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, pr_number, checked_at)
			VALUES (?, ?, ?, ?, 42, ?)`, wb, r.folder, r.ref, r.state, r.at)
	}

	got := map[int64]TaskChanges{}
	for _, it := range progress(t, d, wb, s, testNow).Items {
		got[it.TargetID] = it.Changes
	}
	assert.Equal(t, TaskChanges{PR: 42, PRState: "open"}, got[homePR], "no folder = the home folder; #0042 keys as pr:42")
	assert.Equal(t, TaskChanges{PR: 42, PRState: "open", Branch: "wt/shared"}, got[homeBranch], "the home folder's branch row")
	assert.Equal(t, TaskChanges{PR: 77}, got[otherOnly], "another folder's row of the same number is not this task's")
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// Where the board has `blocked` turned off the step alone holds the task: its
// status and stage stay, and the panel shows the block.
func TestProgress_BlockedTurnedOff(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	held := moves(t, d, wb, root, "held", step{"in_progress", "2026-12-10T07:00:00Z"})
	free := moves(t, d, wb, root, "free", step{"in_progress", "2026-12-10T07:00:00Z"})
	at := utc("2026-12-10T08:00:00Z")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return d.SetTargetBlockTx(tx, held, &db.TargetBlock{Who: "owner", Step: "Sign in to the test account", Why: "It asks for a code", At: &at})
	}))
	newSession(t, d, wb, "claude", held)
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 2)
	assert.True(t, p.Items[0].Blocked)
	assert.Equal(t, "code", p.Items[0].Stage)
	require.NotNil(t, p.Items[0].Block)
	assert.NotEmpty(t, p.Items[0].Block.Key)
	assert.Equal(t, &watchmanblock.Block{Key: p.Items[0].Block.Key, Row: watchmanblock.RowStep, NeedsOwner: true, Lines: []string{"Sign in to the test account"},
		Buttons: []watchmanblock.Button{watchmanblock.ButtonDone, watchmanblock.ButtonCant}, Since: &at, AgentWords: "It asks for a code"}, p.Items[0].Block)
	assert.Equal(t, free, p.Items[1].TargetID)
	assert.False(t, p.Items[1].Blocked)
	assert.Nil(t, p.Items[1].Block)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM targets WHERE id = ? AND status = 'in_progress'`, held))
}

// Every blocked task of the plan has its block, one without a step too.
func TestProgress_EveryBlockedTaskHasABlock(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	phase := newTarget(t, d, wb, root)
	moves(t, d, wb, phase, "a", step{"blocked", "2026-12-10T08:00:00Z"})
	moves(t, d, wb, root, "b", step{"in_review", "2026-12-10T07:00:00Z"}, step{"blocked", "2026-12-10T08:00:00Z"})
	p := progress(t, d, wb, newSession(t, d, wb, "claude", root), testNow)
	require.Len(t, p.Items, 2)
	for _, it := range p.Items {
		require.NotNil(t, it.Block, it.Title)
		assert.NotEmpty(t, it.Block.Lines)
	}
}

// A goal with no tasks under it is the task itself: what holds it is on the
// progress. A task whose sub-targets are all dismissed is a task again.
func TestProgress_BlockOfTheGoalItself(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	lead := newSession(t, d, wb, "claude", root)
	assert.Nil(t, progress(t, d, wb, lead, testNow).Block)
	at := utc("2026-12-10T08:00:00Z")
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE targets SET status_actor = 'agent', status = 'blocked' WHERE id = ?`, root); err != nil {
			return err
		}
		return d.SetTargetBlockTx(tx, root, &db.TargetBlock{Who: "owner", Step: "Sign in to the test account", At: &at})
	}))
	p := progress(t, d, wb, lead, testNow)
	require.Empty(t, p.Items)
	require.NotNil(t, p.Block)
	assert.Equal(t, []string{"Sign in to the test account"}, p.Block.Lines)

	task := newTarget(t, d, wb, root)
	dropped := newTarget(t, d, wb, task)
	exec(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = ?`, dropped)
	exec(t, d, `UPDATE targets SET status_actor = 'agent', status = 'blocked' WHERE id = ?`, task)
	p = progress(t, d, wb, lead, testNow)
	require.Len(t, p.Items, 1)
	assert.Equal(t, task, p.Items[0].TargetID)
	assert.NotNil(t, p.Items[0].Block)
	assert.Equal(t, 1, p.Tasks)
	assert.Nil(t, p.Block, "the goal has a task again")
}
