package db

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
)

// driveFixture is a workbench with a root target and one leaf under it, the
// root armed.
func driveFixture(t *testing.T) (d *DB, wb, root, leaf int64) {
	t.Helper()
	d = openTestDB(t)
	wb = newTestWorkbench(t, d)
	root = SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	leaf = SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{Int64: root, Valid: true}, "task")
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"}))
	return d, wb, root, leaf
}

func driveSession(t *testing.T, d *DB, wb, target int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, wb, target)
	require.NoError(t, err)
	id, _ := res.LastInsertId()
	return id
}

func TestWatchmanArmedTargets_OnlyTargets(t *testing.T) {
	d, wb, root, _ := driveFixture(t)
	s := driveSession(t, d, wb, root)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: time.Now(), ArmedBy: "cli"}))
	got, err := d.WatchmanArmedTargets()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, root, got[0].TargetID)
	assert.Equal(t, wb, got[0].WorkbenchID)
	assert.False(t, got[0].ArmedAt.IsZero())
}

// Only the armed target's own final merge blocks every start; a leaf's merge,
// fix or hand-over blocks its leaf (TestWatchmanLeafBusy).
func TestWatchmanTargetBusy(t *testing.T) {
	type itemFor func(wb, root, leaf, session int64) WatchmanItem
	final := func(wb, root, _, _ int64) WatchmanItem {
		return WatchmanItem{WorkbenchID: wb, TargetID: root, Kind: "merge", RefKind: "target", RefID: root}
	}
	onLeaf := func(kind, ref string) itemFor {
		return func(wb, _, leaf, s int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, TargetID: leaf, SessionID: s, Kind: kind, RefKind: ref, RefID: 1}
		}
	}
	for name, c := range map[string]struct {
		item itemFor
		set  string
		busy bool
	}{
		"the final merge, queued":           {final, "queued", true},
		"the final merge, deciding":         {final, "deciding", true},
		"the final merge, waiting fix":      {final, "waiting_fix", true},
		"the final merge, done":             {final, "done", false},
		"merge of a leaf's session, queued": {onLeaf("merge", "round"), "queued", false},
		"merge of a leaf's session, fix":    {onLeaf("merge", "round"), "waiting_fix", false},
		"hand-over of a leaf's session":     {onLeaf("handover", "ask"), "queued", false},
		"an ask is not drive work":          {onLeaf("ask", "ask"), "queued", false},
		"the final merge of a target under it": {func(wb, _, leaf, _ int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, TargetID: leaf, Kind: "merge", RefKind: "target", RefID: leaf}
		}, "queued", false},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb, root, leaf := driveFixture(t)
			s := driveSession(t, d, wb, leaf)
			id, _, err := d.queueWatchmanItemOnce(c.item(wb, root, leaf, s))
			require.NoError(t, err)
			_, err = d.Exec(`UPDATE watchman_items SET state = ? WHERE id = ?`, c.set, id)
			require.NoError(t, err)
			busy, err := d.WatchmanTargetBusy(root)
			require.NoError(t, err)
			assert.Equal(t, c.busy, busy)
		})
	}
}

// Work in flight on a leaf keeps the drive off it, and off it only; asked of
// the goal, it is the work in flight anywhere under it.
func TestWatchmanLeafBusy(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		item func(d *DB, wb, root, leaf, session int64) WatchmanItem
		set  string
		busy bool
	}{
		"merge of a session on a leaf, queued": {func(_ *DB, wb, _, _, s int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, SessionID: s, Kind: "merge", RefKind: "round", RefID: 1}
		}, "queued", true},
		"merge on a leaf target, waiting fix": {func(_ *DB, wb, _, leaf, _ int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, TargetID: leaf, Kind: "merge", RefKind: "round", RefID: 1}
		}, "waiting_fix", true},
		"its own final merge, deciding": {func(_ *DB, wb, _, leaf, _ int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, TargetID: leaf, Kind: "merge", RefKind: "target", RefID: leaf}
		}, "deciding", true},
		"merge done": {func(_ *DB, wb, _, _, s int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, SessionID: s, Kind: "merge", RefKind: "round", RefID: 1}
		}, "done", false},
		"handover undecided": {func(_ *DB, wb, _, _, s int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, SessionID: s, Kind: "handover", RefKind: "ask", RefID: 1}
		}, "queued", true},
		"an ask is not drive work": {func(_ *DB, wb, _, _, s int64) WatchmanItem {
			return WatchmanItem{WorkbenchID: wb, SessionID: s, Kind: "ask", RefKind: "ask", RefID: 1}
		}, "queued", false},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb, root, leaf := driveFixture(t)
			s := driveSession(t, d, wb, leaf)
			id, _, err := d.queueWatchmanItemOnce(c.item(d, wb, root, leaf, s))
			require.NoError(t, err)
			_, err = d.Exec(`UPDATE watchman_items SET state = ? WHERE id = ?`, c.set, id)
			require.NoError(t, err)
			busy, err := d.WatchmanLeafBusy(ctx, leaf)
			require.NoError(t, err)
			assert.Equal(t, c.busy, busy)
			busy, err = d.WatchmanLeafBusy(ctx, root)
			require.NoError(t, err)
			assert.Equal(t, c.busy, busy, "the goal")
			sibling := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{Int64: root, Valid: true}, "sibling")
			busy, err = d.WatchmanLeafBusy(ctx, sibling)
			require.NoError(t, err)
			assert.False(t, busy, "a sibling")
		})
	}
	t.Run("owed handover start", func(t *testing.T) {
		d, wb, _, leaf := driveFixture(t)
		s := driveSession(t, d, wb, leaf)
		id, _, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, SessionID: s, Kind: "handover", RefKind: "ask", RefID: 1})
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered', error = ? WHERE id = ?`, WatchmanStartClaimed, id)
		require.NoError(t, err)
		busy, err := d.WatchmanLeafBusy(ctx, leaf)
		require.NoError(t, err)
		assert.True(t, busy)
	})
	t.Run("failed handover start: a session being deleted is no replacement", func(t *testing.T) {
		d, wb, _, leaf := driveFixture(t)
		s := driveSession(t, d, wb, leaf)
		id, _, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, SessionID: s, Kind: "handover", RefKind: "ask", RefID: 1})
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered', error = ?, decided_at = '2000-01-01T00:00:00Z' WHERE id = ?`,
			WatchmanHandoverMayHaveStarted, id)
		require.NoError(t, err)
		next := driveSession(t, d, wb, leaf)
		_, err = d.Exec(`UPDATE terminal_sessions SET agent_state_at = ?, delete_requested_at = ? WHERE id = ?`,
			AgentStateStamp(time.Now()), AgentStateStamp(time.Now()), next)
		require.NoError(t, err)
		busy, err := d.WatchmanLeafBusy(ctx, leaf)
		require.NoError(t, err)
		assert.True(t, busy, "deleting")
		_, err = d.Exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, next)
		require.NoError(t, err)
		busy, err = d.WatchmanLeafBusy(ctx, leaf)
		require.NoError(t, err)
		assert.False(t, busy, "the same session, kept")
	})
	t.Run("another target's merge", func(t *testing.T) {
		d, wb, root, _ := driveFixture(t)
		other := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "other")
		_, _, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, TargetID: other, Kind: "merge", RefKind: "round", RefID: 1})
		require.NoError(t, err)
		busy, err := d.WatchmanLeafBusy(ctx, root)
		require.NoError(t, err)
		assert.False(t, busy)
	})
}

// eligible are the ids WatchmanEligibleLeaves gives at now.
func eligible(t *testing.T, d *DB, root int64, now time.Time) []int64 {
	t.Helper()
	got, err := d.WatchmanEligibleLeaves(context.Background(), root, now)
	require.NoError(t, err)
	ids := []int64{}
	for _, l := range got {
		ids = append(ids, int64(l.ID))
	}
	return ids
}

// A leaf is the drive's while nobody has it: todo, not held, not asked about,
// no unfinished session on it, not claimed in the last 10 min.
func TestWatchmanEligibleLeaves(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	exec := func(t *testing.T, d *DB, q string, args ...any) {
		t.Helper()
		_, err := d.Exec(q, args...)
		require.NoError(t, err)
	}
	type take func(t *testing.T, d *DB, wb, leaf int64)
	status := func(set string) take {
		return func(t *testing.T, d *DB, _, leaf int64) { exec(t, d, `UPDATE targets SET `+set+` WHERE id = ?`, leaf) }
	}
	session := func(set string) take {
		return func(t *testing.T, d *DB, wb, leaf int64) {
			exec(t, d, `UPDATE terminal_sessions SET `+set+` WHERE id = ?`, driveSession(t, d, wb, leaf))
		}
	}
	start := func(ago time.Duration, ok, failed int) take {
		return func(t *testing.T, d *DB, _, leaf int64) {
			exec(t, d, `INSERT INTO watchman_starts (target_id, cause, started_at, ok, failed) VALUES (?, 'drive', ?, ?, ?)`,
				leaf, wmTime(now.Add(-ago)), ok, failed)
		}
	}
	// started is a session whose row its start's claim, ago old, names.
	started := func(ago time.Duration, ok, failed int, set string) take {
		return func(t *testing.T, d *DB, wb, leaf int64) {
			id := driveSession(t, d, wb, leaf)
			exec(t, d, `UPDATE terminal_sessions SET `+set+` WHERE id = ?`, id)
			exec(t, d, `INSERT INTO watchman_starts (target_id, cause, started_at, ok, failed, session_id) VALUES (?, 'drive', ?, ?, ?, ?)`,
				leaf, wmTime(now.Add(-ago)), ok, failed, id)
		}
	}
	for name, c := range map[string]struct {
		with take
		free bool
	}{
		"a row that never launched, claimed 10 min ago": {started(10*time.Minute, 0, 0, `title = 'lost'`), true},
		"a row still launching":                         {started(10*time.Minute-time.Second, 0, 0, `title = 'starting'`), false},
		"a confirmed start with no report":              {started(time.Hour, 1, 0, `title = 'quiet'`), false},
		"an unconfirmed start that reported":            {started(time.Hour, 0, 0, `agent_state_at = '2026-12-01T11:00:00Z'`), false},
		"an unconfirmed start with a folder":            {started(time.Hour, 0, 0, `agent_cwd = '/tmp/acme'`), false},
		"nobody has it":                                 {func(*testing.T, *DB, int64, int64) {}, true},
		"in progress":                                   {status(`status = 'in_progress'`), false},
		"blocked":                                       {status(`status = 'blocked'`), false},
		"held by a step":                                {status(`blocked_who = 'outside'`), false},
		"asked about": {func(t *testing.T, d *DB, wb, leaf int64) {
			exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title) VALUES (?, ?, 'question', 'q?')`, wb, leaf)
		}, false},
		"a session on it":               {session(`title = 'open'`), false},
		"a finished session on it":      {session(`finished_at = '2026-12-01T11:00:00Z'`), true},
		"a terminal on it":              {session(`kind = 'shell'`), true},
		"a session being deleted":       {session(`delete_requested_at = '2026-12-01T11:00:00Z'`), true},
		"a session whose launch failed": {session(`agent_state = 'waiting', agent_state_at = '2026-12-01T11:00:00Z', agent_failed_at = '2026-12-01T11:00:00Z'`), true},
		"a session whose turn failed": {session(`agent_state = 'waiting', agent_state_at = '2026-12-01T11:00:00Z',
			agent_failed_at = '2026-12-01T11:00:00Z', agent_cwd = '/tmp/acme'`), false},
		"a claim in flight":             {start(10*time.Minute-time.Second, 0, 0), false},
		"a claim 10 min old":            {start(10*time.Minute, 0, 0), true},
		"a launch that failed just now": {start(time.Minute, 0, 1), false},
		"a start whose session ended":   {start(time.Minute, 1, 0), false},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb, root, leaf := driveFixture(t)
			c.with(t, d, wb, leaf)
			want := []int64{}
			if c.free {
				want = append(want, leaf)
			}
			assert.Equal(t, want, eligible(t, d, root, now))
		})
	}
	t.Run("board order, each leaf on its own", func(t *testing.T) {
		d, wb, root, first := driveFixture(t)
		second := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "second")
		urgent := SeedTestWorkbenchTarget(t, d, wb, nullID(root), "urgent")
		exec(t, d, `UPDATE targets SET priority = 'high' WHERE id = ?`, urgent)
		assert.Equal(t, []int64{urgent, first, second}, eligible(t, d, root, now))
		driveSession(t, d, wb, urgent)
		driveSession(t, d, wb, root)
		assert.Equal(t, []int64{first, second}, eligible(t, d, root, now), "a session on the goal takes no leaf")
	})
	t.Run("a goal with no children is its own leaf", func(t *testing.T) {
		d, _, _, leaf := driveFixture(t)
		assert.Equal(t, []int64{leaf}, eligible(t, d, leaf, now))
	})
}

// The claim of a next task reads its leaf again: a start, a session, a status
// or a merge that came since the drive's look refuses it, and no row is
// written.
func TestClaim_NextTaskLeafTakenSinceTheLook(t *testing.T) {
	next := func(a *armedTree, leaf int64) WatchmanStart {
		return WatchmanStart{TargetID: leaf, NextTask: true, DriveRoot: a.r}
	}
	for name, take := range map[string]func(t *testing.T, a *armedTree){
		"claimed": func(t *testing.T, a *armedTree) {
			require.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, next(a, a.l1)))
		},
		"a session": func(t *testing.T, a *armedTree) { driveSession(t, a.d, a.wb, a.l1) },
		"begun":     func(t *testing.T, a *armedTree) { setTargetStatusRaw(t, a.d, a.l1, "in_progress") },
		"a merge": func(t *testing.T, a *armedTree) {
			_, _, err := a.d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: a.wb, TargetID: a.l1, Kind: "merge", RefKind: "round", RefID: 1})
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArmedTree(t)
			take(t, a)
			before := a.rows(t, a.l1)
			assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, next(a, a.l1)))
			assert.Equal(t, before, a.rows(t, a.l1), "nothing is written")
			assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, next(a, a.l2)), "the next leaf is free")
		})
	}
}

// A leaf whose intent changed since the drive judged it may wait for another
// task of its plan now: the claim refuses it and writes no row.
func TestClaim_NextTaskIntentChangedSinceTheLook(t *testing.T) {
	a := newArmedTree(t)
	var seen string
	require.NoError(t, a.d.QueryRow(`SELECT intent FROM targets WHERE id = ?`, a.l1).Scan(&seen))
	next := WatchmanStart{TargetID: a.l1, NextTask: true, DriveRoot: a.r, Intent: &seen}
	_, err := a.d.Exec(`UPDATE targets SET intent = 'docs/plan.md — Task 2' WHERE id = ?`, a.l1)
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, next))
	assert.Zero(t, a.rows(t, a.l1), "nothing is written")
	seen = "docs/plan.md — Task 2"
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, next))
}

// A session on a group between the goal and the leaf works the group's leaves:
// one that came since the drive's look refuses them, not the leaves outside.
// A finished one, and one on the goal itself, holds none.
func TestClaim_NextTaskGroupTakenSinceTheLook(t *testing.T) {
	a := newArmedTree(t)
	task := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(a.l1), "task")
	deep := SeedTestWorkbenchTarget(t, a.d, a.wb, nullID(task), "deep")
	driveSession(t, a.d, a.wb, a.r)
	group := driveSession(t, a.d, a.wb, a.l1)
	next := func(leaf int64) WatchmanStart { return WatchmanStart{TargetID: leaf, NextTask: true, DriveRoot: a.r} }
	assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, next(deep)))
	assert.Zero(t, a.rows(t, deep), "nothing is written")
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, next(a.l2)), "outside the group")
	_, err := a.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, wmTime(a.now), group)
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, next(deep)), "the group's session finished")
}

// The final merge of the goal queued since the drive's look refuses the next
// task: nothing starts under a goal that is landing.
func TestClaim_NextTaskFinalMergeSinceTheLook(t *testing.T) {
	a := newArmedTree(t)
	_, _, err := a.d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: a.wb, TargetID: a.r, Kind: "merge", RefKind: "target", RefID: a.r})
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimTaken, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, NextTask: true, DriveRoot: a.r}))
}

// A nested armed target moved under another goal between the drive's look and
// the claim: the old goal's room says nothing about the new one, so the claim
// refuses and writes no row; judged on the new goal it is made.
func TestClaim_NextTaskMovedToAnotherGoalSinceTheLook(t *testing.T) {
	a := newArmedTree(t)
	a.arm(t, a.l1)
	a.arm(t, a.other)
	a.reparent(t, a.l1, a.other)
	next := WatchmanStart{TargetID: a.l1, RootID: a.l1, NextTask: true, DriveRoot: a.r}
	assert.Equal(t, WatchmanClaimMoved, a.limitClaim(t, a.d, next))
	assert.Zero(t, a.rows(t, a.l1), "nothing is written")
	next.DriveRoot = a.other
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, next))
}

// A next task under a nested armed target takes a place of the goal the drive
// runs on, and is held with it: the nested arming gives no second limit.
func TestClaim_NextTaskIsJudgedOnTheDriveRoot(t *testing.T) {
	a := newArmedTree(t)
	a.parallel(t, "1")
	a.arm(t, a.l1)
	driveSession(t, a.d, a.wb, a.l2)
	assert.Equal(t, WatchmanClaimAtLimit, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, RootID: a.l1, NextTask: true, DriveRoot: a.r}))
	assert.Equal(t, WatchmanClaimMade, a.limitClaim(t, a.d, WatchmanStart{TargetID: a.l1, RootID: a.l1}), "a start of the nested goal's own")

	s := newDriveStop(t, PluginSilentStop) // on s.leaf
	free := SeedTestWorkbenchTarget(t, s.d, s.wb, nullID(s.root), "free")
	require.NoError(t, s.d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: free, ArmedAt: s.at, ArmedBy: "cli"}))
	_, res, err := s.d.ClaimWatchmanStartArmed(context.Background(), WatchmanStart{TargetID: free, RootID: free, Cause: WatchmanStartDrive,
		NextTask: true, DriveRoot: s.root, StartedAt: s.at.Add(time.Minute)}, 10, s.at)
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimHeld, res)
}

func TestWatchmanTargetSessions_SubtreeUnfinished(t *testing.T) {
	d, wb, root, leaf := driveFixture(t)
	onRoot := driveSession(t, d, wb, root)
	onLeaf := driveSession(t, d, wb, leaf)
	ended := driveSession(t, d, wb, leaf)
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, AgentStateStamp(time.Now()), ended)
	require.NoError(t, err)
	driveSession(t, d, wb, SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "elsewhere"))
	got, err := d.WatchmanTargetSessions(root)
	require.NoError(t, err)
	assert.Equal(t, []int64{onRoot, onLeaf}, got)
}

func TestQueueWatchmanFinalMerge(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d, wb, root, _ := driveFixture(t)
	it := WatchmanItem{WorkbenchID: wb, TargetID: root, Question: "feature/x", ApprovedHead: "h1"}
	id, res, err := d.QueueWatchmanFinalMerge(ctx, it, now, nil)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalQueued, res)
	got, err := d.WatchmanItemByRef("target", root, "merge")
	require.NoError(t, err)
	assert.Equal(t, id, got.ID)
	assert.Equal(t, "queued", got.State)
	assert.Equal(t, "feature/x", got.Question)
	assert.Equal(t, "h1", got.ApprovedHead)
	assert.Equal(t, root, got.TargetID)

	// Open: kept as it is.
	it.ApprovedHead = "h2"
	again, res, err := d.QueueWatchmanFinalMerge(ctx, it, now, nil)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalKept, res)
	assert.Equal(t, id, again)
	got, err = d.WatchmanItemByRef("target", root, "merge")
	require.NoError(t, err)
	assert.Equal(t, "h1", got.ApprovedHead)

	// Merged: kept.
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged' WHERE id = ?`, id)
	require.NoError(t, err)
	_, res, err = d.QueueWatchmanFinalMerge(ctx, it, now, nil)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalKept, res)

	// Taken back: nothing written, even over a requeueable item.
	_, err = d.Exec(`UPDATE watchman_items SET outcome = 'superseded' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = d.DeleteWatchmanArming("target", root)
	require.NoError(t, err)
	_, res, err = d.QueueWatchmanFinalMerge(ctx, it, now, nil)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalDisarmed, res)
	got, err = d.WatchmanItemByRef("target", root, "merge")
	require.NoError(t, err)
	assert.Equal(t, "done", got.State)
}

func TestInsertWatchmanTargetFinished_OnceAndArmedOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d, wb, root, _ := driveFixture(t)
	ok, err := d.InsertWatchmanTargetFinished(ctx, wb, root, "Target #1 finished: PR #7", now)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = d.InsertWatchmanTargetFinished(ctx, wb, root, "Target #1 finished: PR #8", now)
	require.NoError(t, err)
	assert.False(t, ok, "once")
	got, err := d.WatchmanItemByRef("target", root, "drive")
	require.NoError(t, err)
	assert.Equal(t, "Target #1 finished: PR #7", got.Choice)
	assert.Equal(t, "done", got.State)
	assert.Equal(t, "answered", got.Outcome)

	otherRoot := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "unarmed")
	ok, err = d.InsertWatchmanTargetFinished(ctx, wb, otherRoot, "Target finished", now)
	require.NoError(t, err)
	assert.False(t, ok, "a target that is not armed gets nothing")
	got, err = d.WatchmanItemByRef("target", otherRoot, "drive")
	require.NoError(t, err)
	assert.Nil(t, got)
}

// A target under another armed target is driven by the outer one, whichever
// was armed first.
func TestWatchmanArmedTargets_OutermostOnly(t *testing.T) {
	for _, innerFirst := range []bool{true, false} {
		d, wb, root, leaf := driveFixture(t)
		inner := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{Int64: leaf, Valid: true}, "inner")
		_, err := d.DeleteWatchmanArming("target", root)
		require.NoError(t, err)
		at := time.Now()
		first, second := root, inner
		if innerFirst {
			first, second = inner, root
		}
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: first, ArmedAt: at, ArmedBy: "cli"}))
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: second, ArmedAt: at.Add(time.Second), ArmedBy: "cli"}))
		got, err := d.WatchmanArmedTargets()
		require.NoError(t, err)
		require.Len(t, got, 1, "inner armed first = %v", innerFirst)
		assert.Equal(t, root, got[0].TargetID)
	}
}

// The approving round is written with the item (insert or requeue), never
// over a kept item.
// The umbrella landed on h1 and newer work was approved on h2: the landed item
// becomes history with its merge-call mark and its PR, and a new final item
// takes the target's ref for h2 (never a silent stall, never h1's PR again).
func TestQueueWatchmanFinalMerge_NewHeadAfterLandingQueuesNewItem(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d, wb, root, _ := driveFixture(t)
	it := WatchmanItem{WorkbenchID: wb, TargetID: root, Question: "feature/x", ApprovedHead: "h1", RoundID: 0}
	old, _, err := d.QueueWatchmanFinalMerge(ctx, it, now, nil)
	require.NoError(t, err)
	mark := WatchmanMergeCallPrefix + "#7 at 2026-12-01T12:00:00Z"
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged', choice = 'PR #7 into main', error = ? WHERE id = ?`, mark, old)
	require.NoError(t, err)

	it.ApprovedHead = "h2"
	refuse := func(WatchmanItem) bool { return false }
	_, res, err := d.QueueWatchmanFinalMerge(ctx, it, now, refuse)
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalKept, res, "requeue decides")

	id, res, err := d.QueueWatchmanFinalMerge(ctx, it, now.Add(time.Hour), func(WatchmanItem) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, WatchmanFinalQueued, res)
	assert.NotEqual(t, old, id)
	got, err := d.WatchmanItemByRef("target", root, "merge")
	require.NoError(t, err)
	assert.Equal(t, id, got.ID)
	assert.Equal(t, "queued", got.State)
	assert.Equal(t, "h2", got.ApprovedHead)
	assert.Empty(t, got.Error)
	hist, err := d.WatchmanItemByRef("target", -old, "merge")
	require.NoError(t, err)
	require.NotNil(t, hist)
	assert.Equal(t, "merged", hist.Outcome)
	assert.Equal(t, "PR #7 into main", hist.Choice)
	assert.Equal(t, mark, hist.Error)
	merges, err := d.WatchmanTargetMerges(ctx, root)
	require.NoError(t, err)
	require.Len(t, merges, 1, "the landed item stays in the target's merge history")
	assert.Equal(t, old, merges[0].ID)
}

func TestQueueWatchmanFinalMerge_RoundOnlyOnInsertOrRequeue(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d, wb, root, _ := driveFixture(t)
	round := func() int64 {
		var r sql.NullInt64
		require.NoError(t, d.QueryRow(`SELECT round_id FROM watchman_items WHERE ref_kind = 'target' AND ref_id = ? AND kind = 'merge'`, root).Scan(&r))
		return r.Int64
	}
	// The approving rounds' merge items, in the target's folder (the queue
	// checks the approval is that folder's).
	for _, r := range []int64{5, 9} {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			_, _, err := QueueWatchmanMergeTx(tx, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: r, Question: "feature/x"})
			return err
		}))
	}
	it := WatchmanItem{WorkbenchID: wb, TargetID: root, Question: "feature/x", ApprovedHead: "h1", RoundID: 5}
	_, res, err := d.QueueWatchmanFinalMerge(ctx, it, now, nil)
	require.NoError(t, err)
	require.Equal(t, WatchmanFinalQueued, res)
	assert.Equal(t, int64(5), round())
	it.RoundID, it.ApprovedHead = 9, "h2"
	_, res, err = d.QueueWatchmanFinalMerge(ctx, it, now, func(WatchmanItem) bool { return true })
	require.NoError(t, err)
	require.Equal(t, WatchmanFinalKept, res, "an open item is kept")
	assert.Equal(t, int64(5), round())
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE ref_kind = 'target' AND ref_id = ?`, root)
	require.NoError(t, err)
	_, res, err = d.QueueWatchmanFinalMerge(ctx, it, now, func(WatchmanItem) bool { return true })
	require.NoError(t, err)
	require.Equal(t, WatchmanFinalQueued, res)
	assert.Equal(t, int64(9), round())
}

func TestWatchmanUnsettledMergeCalls(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	add := func(ref int64, question, outcome, errText string) int64 {
		id, _, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, Kind: "merge", RefKind: "round", RefID: ref, Question: question})
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, error = ? WHERE id = ?`, outcome, errText, id)
		require.NoError(t, err)
		return id
	}
	mine := add(1, "feature/x", "", "")
	marked := add(2, "feature/x", "parked", WatchmanMergeCallPrefix+"#7 at 2026-12-01T10:00:00Z")
	add(3, "feature/x", "merged", WatchmanMergeCallPrefix+"#6 at 2026-12-01T09:00:00Z") // settled
	add(4, "task/y", "parked", WatchmanMergeCallPrefix+"#8 at 2026-12-01T10:00:00Z")    // another branch
	add(5, "feature/x", "parked", "")                                                   // no call
	closed := add(6, "feature/x", "parked", WatchmanMergeCallPrefix+"#5 at 2026-12-01T08:00:00Z")
	_, err := d.Exec(`UPDATE watchman_items SET park_reason = ? WHERE id = ?`, WatchmanParkPRClosed, closed) // its PR closed: settled
	require.NoError(t, err)
	wrongBase := add(7, "feature/x", "parked", WatchmanMergeCallPrefix+"#4 at 2026-12-01T07:00:00Z")
	_, err = d.Exec(`UPDATE watchman_items SET park_reason = ? WHERE id = ?`, WatchmanParkWrongBasePrefix+"release, not main", wrongBase) // retargeted while open (or an old merged-elsewhere row): settled
	require.NoError(t, err)
	mergedElsewhere := add(8, "feature/x", "parked", WatchmanMergeCallPrefix+"#3 at 2026-12-01T06:00:00Z")
	_, err = d.Exec(`UPDATE watchman_items SET park_reason = ? WHERE id = ?`, WatchmanParkMergedWrongBasePrefix+"release, not main", mergedElsewhere) // merged elsewhere: settled
	require.NoError(t, err)
	got, err := d.WatchmanUnsettledMergeCalls(ctx, mine)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, marked, got[0].ID)
}

// A merge call released on its PR — closed, or retargeted away from the base
// while open — refuses that PR forever; one merged into another base is not
// listed (a merged PR never reopens), nor an unsettled or unmarked one.
func TestWatchmanReleasedMergeCalls(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	add := func(ref int64, question, outcome, reason, errText string) int64 {
		id, _, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, Kind: "merge", RefKind: "round", RefID: ref, Question: question})
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, park_reason = ?, error = ? WHERE id = ?`, outcome, reason, errText, id)
		require.NoError(t, err)
		return id
	}
	mark := func(n int) string { return fmt.Sprintf("%s#%d at 2026-12-01T10:00:00Z", WatchmanMergeCallPrefix, n) }
	mine := add(1, "feature/x", "", "", "")
	closed := add(2, "feature/x", "parked", WatchmanParkPRClosed, mark(7))
	retargeted := add(3, "feature/x", "parked", WatchmanParkWrongBasePrefix+"release, not main", mark(8))
	add(4, "feature/x", "parked", WatchmanParkMergedWrongBasePrefix+"release, not main", mark(9)) // merged elsewhere
	add(5, "feature/x", "parked", "CI never reported on the PR", mark(10))                        // unsettled
	add(6, "feature/x", "merged", "", mark(11))                                                   // merged
	add(7, "feature/x", "parked", WatchmanParkPRClosed, "")                                       // no call
	add(8, "task/y", "parked", WatchmanParkPRClosed, mark(12))                                    // another branch
	got, err := d.WatchmanReleasedMergeCalls(ctx, mine)
	require.NoError(t, err)
	var ids []int64
	for _, it := range got {
		ids = append(ids, it.ID)
	}
	assert.Equal(t, []int64{closed, retargeted}, ids)
}

// A merge call's fate is recorded on its item in any state but one a live
// pass holds: merged (choice, rationale) or parked on the PR's close, the
// mark kept; never twice.
func TestSettleWatchmanMergeCall(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	mark := WatchmanMergeCallPrefix + "#7 at 2026-12-01T10:00:00Z"
	add := func(ref int64, state, lease string) int64 {
		id, _, err := d.queueWatchmanItemOnce(WatchmanItem{WorkbenchID: wb, Kind: "merge", RefKind: "round", RefID: ref, Question: "feature/x"})
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE watchman_items SET state = ?, lease_until = NULLIF(?, ''), error = ? WHERE id = ?`, state, lease, mark, id)
		require.NoError(t, err)
		return id
	}
	settle := func(id int64, merged bool) bool {
		var ok bool
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			var err error
			if merged {
				ok, err = SettleWatchmanMergedTx(ctx, tx, id, "PR #7 into main", "mc1", now)
			} else {
				ok, err = SettleWatchmanMergeClosedTx(ctx, tx, id, now)
			}
			return err
		}))
		return ok
	}
	queued := add(1, "queued", "")
	assert.True(t, settle(queued, true), "a queued item taken back")
	it, err := d.WatchmanItemByRef("round", 1, "merge")
	require.NoError(t, err)
	assert.Equal(t, "done", it.State)
	assert.Equal(t, "merged", it.Outcome)
	assert.Equal(t, "mc1", it.Rationale)
	assert.Nil(t, it.LeaseUntil)
	assert.False(t, settle(queued, true), "never twice")
	assert.False(t, settle(queued, false), "a merged item is not closed")

	held := add(2, "deciding", now.Add(time.Hour).Format(time.RFC3339))
	assert.False(t, settle(held, true), "a live pass holds it")
	stale := add(3, "deciding", now.Add(-time.Hour).Format(time.RFC3339))
	assert.True(t, settle(stale, false), "a lease run out")
	it, err = d.WatchmanItemByRef("round", 3, "merge")
	require.NoError(t, err)
	assert.Equal(t, "parked", it.Outcome)
	assert.Equal(t, WatchmanParkPRClosed, it.ParkReason)
	assert.Equal(t, mark, it.Error, "the mark stays")
	// The pass whose lease ran out writes nothing after the settle: its
	// finish is a compare-and-set on the lease the settle cleared.
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		done, err := d.FinishWatchmanItemTx(tx, stale, now.Add(-time.Hour), WatchmanOutcome{Outcome: "superseded"})
		assert.False(t, done, "late finish after the settle")
		return err
	}))
	it, err = d.WatchmanItemByRef("round", 3, "merge")
	require.NoError(t, err)
	assert.Equal(t, "parked", it.Outcome)
}

// driveStop is a session of the armed target root, stopped at because nothing
// checked its calls.
type driveStop struct {
	t              *testing.T
	d              *DB
	wb, root, leaf int64
	session        int64
	at             time.Time
}

func newDriveStop(t *testing.T, why string) *driveStop {
	t.Helper()
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return append(slices.Clone(prev), agentkind.Descriptor{Kind: "newagent", HookPlugin: true})
	})
	d, wb, root, leaf := driveFixture(t)
	s := &driveStop{t: t, d: d, wb: wb, root: root, leaf: leaf, at: time.Date(2026, 12, 1, 9, 0, 0, 5e6, time.UTC)}
	s.armAt(s.at.Add(-time.Hour), true)
	s.session = driveSession(t, d, wb, leaf)
	s.exec(`UPDATE terminal_sessions SET kind = 'newagent' WHERE id = ?`, s.session)
	require.NoError(t, d.StartHookPluginRun(s.session, "uuid", s.at.Add(-time.Minute)))
	require.False(t, s.held())
	require.NoError(t, d.RecordPluginStop(s.session, AgentStateStamp(s.at.Add(-time.Minute)), why, s.at))
	require.True(t, s.held(), why)
	return s
}

func (s *driveStop) held() bool {
	s.t.Helper()
	held, err := s.d.WatchmanDriveHeld(context.Background(), s.root)
	require.NoError(s.t, err)
	return held
}

func (s *driveStop) exec(q string, args ...any) {
	s.t.Helper()
	_, err := s.d.Exec(q, args...)
	require.NoError(s.t, err)
}

// armAt hands the target over at at; anew: after a Take back.
func (s *driveStop) armAt(at time.Time, anew bool) {
	s.t.Helper()
	if anew {
		_, err := s.d.DeleteWatchmanArming("target", s.root)
		require.NoError(s.t, err)
	}
	inserted, err := s.d.ArmWatchman(WatchmanArming{Scope: "target", RefID: s.root, ArmedAt: at, ArmedBy: "cli"})
	require.NoError(s.t, err)
	require.Equal(s.t, anew, inserted)
}

// A session stopped because nothing checked it holds the drive's next start,
// not the target's other work.
func TestWatchmanDriveHeld(t *testing.T) {
	for _, why := range []string{PluginSilentStop, PluginLostStop} {
		s := newDriveStop(t, why)
		busy, err := s.d.WatchmanTargetBusy(s.root)
		require.NoError(t, err)
		assert.False(t, busy, "finishing the target is not held")
		busy, err = s.d.WatchmanLeafBusy(context.Background(), s.root)
		require.NoError(t, err)
		assert.False(t, busy, "no work in flight keeps the target from being finished")
		require.NoError(t, s.d.RecordHookPluginHeartbeat(s.session, s.wb, "uuid", s.at.Add(time.Second), ""))
		assert.True(t, s.held(), "a late report of the stopped run")

		require.NoError(t, s.d.StartHookPluginRun(s.session, "uuid", s.at.Add(time.Minute)))
		assert.True(t, s.held(), "restarted, not reported yet")
		require.NoError(t, s.d.RecordHookPluginHeartbeat(s.session, s.wb, "uuid", s.at.Add(62*time.Second), ""))
		assert.False(t, s.held(), "the restart reported")

		s.exec(`UPDATE terminal_sessions SET hook_plugin_at = NULL WHERE id = ?`, s.session)
		require.True(t, s.held())
		s.exec(`UPDATE watchman_items SET owner_done_at = ? WHERE kind = 'guard'`, wmTime(s.at))
		assert.False(t, s.held(), "Mark done")
	}
}

// For an agent without a plugin a failed launch is no sign that it ran; a
// failed turn of a real run is. Deleting that session brings the hold back.
func TestWatchmanDriveHeld_AnotherAgent(t *testing.T) {
	s := newDriveStop(t, PluginSilentStop)
	other := driveSession(t, s.d, s.wb, s.leaf)
	s.exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL, created_at = ? WHERE id = ?`, wmTime(s.at.Add(time.Minute)), other)
	assert.True(t, s.held(), "no sign of it yet")
	require.NoError(t, s.d.setLaunchError(context.Background(), other, "no such binary", s.at.Add(time.Minute), false, ""))
	assert.True(t, s.held(), "its launch failed")
	s.exec(`UPDATE terminal_sessions SET agent_cwd = '/tmp/acme' WHERE id = ?`, other)
	assert.False(t, s.held(), "a real run whose turn failed")
	s.exec(`UPDATE terminal_sessions SET agent_cwd = NULL, agent_failed_at = NULL WHERE id = ?`, other)
	assert.False(t, s.held(), "it works")
	s.exec(`DELETE FROM terminal_sessions WHERE id = ?`, other)
	assert.True(t, s.held(), "deleted")
}

// A Take back and a new hand-over of the target free the drive; a stop after
// them holds it again.
func TestWatchmanDriveHeld_ArmedAnew(t *testing.T) {
	s := newDriveStop(t, PluginLostStop)
	s.armAt(s.at, true)
	assert.True(t, s.held(), "armed in the second of the stop")
	s.armAt(s.at.Add(time.Minute), false)
	assert.True(t, s.held(), "handed over again without a Take back: the arming stays the old one")
	s.armAt(s.at.Add(time.Minute), true)
	assert.False(t, s.held())
	require.NoError(t, s.d.StartHookPluginRun(s.session, "uuid", s.at.Add(2*time.Minute)))
	require.NoError(t, s.d.RecordPluginStop(s.session, AgentStateStamp(s.at.Add(2*time.Minute)), PluginLostStop, s.at.Add(3*time.Minute)))
	assert.True(t, s.held())
}

// A stop on one leaf holds the next start on every leaf of the armed target.
func TestClaimWatchmanStart_SiblingOfHeldLeaf(t *testing.T) {
	s := newDriveStop(t, PluginSilentStop)
	sibling := SeedTestWorkbenchTarget(t, s.d, s.wb, sql.NullInt64{Int64: s.root, Valid: true}, "sibling")
	held, err := s.d.WatchmanDriveHeld(context.Background(), sibling)
	require.NoError(t, err)
	require.False(t, held, "nothing stopped on the sibling itself")
	_, res, err := s.d.ClaimWatchmanStartArmed(context.Background(),
		WatchmanStart{TargetID: sibling, RootID: s.root, Cause: WatchmanStartDrive, NextTask: true, StartedAt: s.at.Add(time.Minute)}, 10, s.at)
	require.NoError(t, err)
	assert.Equal(t, WatchmanClaimHeld, res)
	n, err := s.d.CountWatchmanStartsUnder(s.root, s.at)
	require.NoError(t, err)
	assert.Zero(t, n, "nothing is counted")
}

// The claim asks again, for the next task's start only: a stop recorded after
// the drive's look is seen.
func TestClaimWatchmanStart_DriveHeld(t *testing.T) {
	s := newDriveStop(t, PluginSilentStop)
	claim := func(cause string, next bool) WatchmanClaim {
		t.Helper()
		_, res, err := s.d.ClaimWatchmanStartArmed(context.Background(),
			WatchmanStart{TargetID: s.root, RootID: s.root, Cause: cause, NextTask: next, StartedAt: s.at.Add(time.Minute)}, 10, s.at)
		require.NoError(t, err)
		return res
	}
	assert.Equal(t, WatchmanClaimHeld, claim(WatchmanStartDrive, true))
	n, err := s.d.CountWatchmanStartsUnder(s.root, s.at)
	require.NoError(t, err)
	assert.Zero(t, n, "nothing is counted")
	assert.Equal(t, WatchmanClaimMade, claim(WatchmanStartDrive, false), "an umbrella session finishes done work")
	assert.Equal(t, WatchmanClaimMade, claim(WatchmanStartFix, false))
}
