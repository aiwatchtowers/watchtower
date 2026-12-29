package agentbus

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const conv = "00000000-0000-4000-8000-0000000000a1"

type wakeBench struct {
	t      *testing.T
	d      *db.DB
	wb     int64
	folder string
	now    time.Time
}

func newWakeBench(t *testing.T) *wakeBench {
	t.Helper()
	d := db.OpenTestDB(t)
	folder := t.TempDir()
	wb, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	return &wakeBench{t: t, d: d, wb: wb, folder: folder, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
}

// session inserts a stopped session in the bench folder that has run
// before: its last run's SessionStart left the run's mark
// (MarkTerminalAgentRun), and no turn reported a state after it.
func (b *wakeBench) session(kind string, parent int64, target int64) int64 {
	b.t.Helper()
	var p, tg any
	if parent > 0 {
		p = parent
	}
	if target > 0 {
		tg = target
	}
	res, err := b.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, parent_session_id, target_id)
		VALUES (?, ?, 's', ?, ?, ?, ?)`, b.wb, kind, b.folder, conv, p, tg)
	require.NoError(b.t, err)
	id, _ := res.LastInsertId()
	if kind != "shell" {
		b.markRun(id)
	}
	return id
}

// markRun is a run's SessionStart on row id: the mark, no state.
func (b *wakeBench) markRun(id int64) {
	b.t.Helper()
	ok, err := b.d.MarkTerminalAgentRun(id, b.wb, conv, b.now.Add(-2*time.Hour), "")
	require.NoError(b.t, err)
	require.True(b.t, ok, "the run's mark")
}

// neverRan clears every report of a run from row id: a row whose first
// launch has not happened.
func (b *wakeBench) neverRan(id int64) {
	b.t.Helper()
	_, err := b.d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL, agent_turns = NULL,
		agent_transcript_path = NULL, finished_at = NULL WHERE id = ?`, id)
	require.NoError(b.t, err)
}

func (b *wakeBench) target(status string, parent int64) int64 {
	b.t.Helper()
	var p any
	if parent > 0 {
		p = parent
	}
	res, err := b.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id, status)
		VALUES ('ship', '2026-12-01', '2026-12-31', ?, ?, ?)`, b.wb, p, status)
	require.NoError(b.t, err)
	id, _ := res.LastInsertId()
	return id
}

// arm hands target to Watchman with parallel_sessions limit.
func (b *wakeBench) arm(target int64, limit string) {
	b.t.Helper()
	_, err := b.d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, ?, 'cli')`,
		target, b.now.Format(time.RFC3339))
	require.NoError(b.t, err)
	b.setLimit(limit)
}

func (b *wakeBench) setLimit(limit string) {
	b.t.Helper()
	_, err := b.d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, 'parallel_sessions', ?, ?)
		ON CONFLICT(workbench_id, key) DO UPDATE SET value = excluded.value`, b.wb, limit, stamp(b.now))
	require.NoError(b.t, err)
}

func (b *wakeBench) wake(session int64, state string, at time.Time) {
	b.t.Helper()
	_, err := b.d.Exec(`INSERT INTO session_wakes (session_id, workbench_id, state, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?)`, session, b.wb, state, stamp(at), stamp(at))
	require.NoError(b.t, err)
}

func (b *wakeBench) decide(receiver, sender int64, live map[int64]bool) WakeDecision {
	b.t.Helper()
	d, err := Wakeable(context.Background(), b.d, receiver, sender, live, b.now)
	require.NoError(b.t, err)
	return d
}

func TestWake_WakeableClaudeSession(t *testing.T) {
	b := newWakeBench(t)
	got := b.decide(b.session("claude", 0, 0), 0, nil)
	assert.True(t, got.OK, got.Reason)
}

func TestWake_LimitPerReceiverAndPerDay(t *testing.T) {
	b := newWakeBench(t)
	r := b.session("claude", 0, 0)
	b.wake(r, WakeResumed, b.now.Add(-50*time.Minute))
	b.wake(r, WakeResumed, b.now.Add(-20*time.Minute))
	assert.True(t, b.decide(r, 0, nil).OK, "two wakes in the hour: a third goes")
	b.wake(r, WakeResumed, b.now.Add(-10*time.Minute))
	got := b.decide(r, 0, nil)
	assert.False(t, got.OK, "the 4th in an hour is refused")
	assert.Contains(t, got.Reason, "3 times in the last hour")

	// An hour later the receiver may go again; the workbench's day counts
	// every row, failed ones included.
	day := newWakeBench(t)
	other := day.session("claude", 0, 0)
	for i := range 30 {
		state := WakeResumed
		if i%2 == 0 {
			state = WakeFailed
		}
		day.wake(other, state, day.now.Add(-time.Duration(2+i%20)*time.Hour))
	}
	got = day.decide(day.session("claude", 0, 0), 0, nil)
	assert.False(t, got.OK, "the 31st in a day is refused")
	assert.Contains(t, got.Reason, "30 wakes of the day")
}

func TestWake_FailedWakesCountTowardTheLimit(t *testing.T) {
	b := newWakeBench(t)
	r := b.session("claude", 0, 0)
	for _, ago := range []time.Duration{50 * time.Minute, 40 * time.Minute, 30 * time.Minute} {
		b.wake(r, WakeResumed, b.now.Add(-ago))
	}
	_, err := b.d.Exec(`UPDATE session_wakes SET state = 'failed', finished_at = ? WHERE session_id = ?`,
		stamp(b.now.Add(-2*time.Hour)), r)
	require.NoError(t, err)
	got := b.decide(r, 0, nil)
	assert.False(t, got.OK)
	assert.Contains(t, got.Reason, "3 times in the last hour", "failed rows count by their start")
}

func TestWake_CooldownAfterFailure(t *testing.T) {
	b := newWakeBench(t)
	r := b.session("claude", 0, 0)
	b.wake(r, WakeFailed, b.now.Add(-59*time.Minute))
	got := b.decide(r, 0, nil)
	assert.False(t, got.OK)
	assert.Contains(t, got.Reason, "failed less than an hour ago")

	b.now = b.now.Add(2 * time.Minute)
	assert.True(t, b.decide(r, 0, nil).OK, "an hour after the failure it may go")
}

func TestWake_ArmedSubtreeWithLiveSessionWaits(t *testing.T) {
	b := newWakeBench(t)
	root := b.target("in_progress", 0)
	leafA := b.target("in_progress", root)
	leafB := b.target("todo", root)
	b.arm(root, "1")
	receiver := b.session("claude", 0, leafA)
	sibling := b.session("claude", 0, leafB)

	got := b.decide(receiver, 0, map[int64]bool{sibling: true})
	assert.False(t, got.OK)
	assert.Contains(t, got.Reason, "Watchman target")
	assert.True(t, b.decide(receiver, 0, map[int64]bool{}).OK, "no live sibling: it may go")

	// Not armed: a live session of the same subtree does not hold it.
	_, err := b.d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	assert.True(t, b.decide(receiver, 0, map[int64]bool{sibling: true}).OK)
}

func TestWake_AllowedUnderTheLimit(t *testing.T) {
	b := newWakeBench(t)
	root := b.target("in_progress", 0)
	leaf := b.target("in_progress", root)
	b.arm(root, "3")
	receiver := b.session("claude", 0, leaf)
	one, two := b.session("claude", 0, leaf), b.session("claude", 0, root)
	helper, shell := b.session("claude", one, leaf), b.session("shell", 0, leaf)

	got := b.decide(receiver, 0, map[int64]bool{one: true, two: true, helper: true, shell: true, receiver: true})
	assert.True(t, got.OK, "two live of three; a sub-session, a shell and the receiver itself take no place: %s", got.Reason)
}

func TestWake_RefusedAtTheLimit(t *testing.T) {
	b := newWakeBench(t)
	root := b.target("in_progress", 0)
	leaf := b.target("in_progress", root)
	b.arm(root, "2")
	receiver := b.session("claude", 0, leaf)
	one, two, three := b.session("claude", 0, leaf), b.session("claude", 0, root), b.session("claude", 0, root)
	live := map[int64]bool{one: true, two: true}

	got := b.decide(receiver, 0, live)
	assert.False(t, got.OK)
	assert.Equal(t, "its Watchman target already runs 2 sessions", got.Reason)
	live[three] = true
	assert.False(t, b.decide(receiver, 0, live).OK, "above the limit (the owner's own session)")
	assert.True(t, b.decide(b.session("claude", one, leaf), one, live).OK, "a sub-session takes no place")

	b.setLimit("4")
	assert.True(t, b.decide(receiver, 0, live).OK, "a changed setting applies to the next wake")
}

// restarted claims, ago before now, a restart that puts next (0 = no row yet)
// in old's place, with its outcome.
func (b *wakeBench) restarted(target, old, next int64, ago time.Duration, ok, failed int) {
	b.t.Helper()
	_, err := b.d.Exec(`INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id, session_id, ok, failed)
		VALUES (?, 'restart', ?, ?, ?, ?, ?)`, target, stamp(b.now.Add(-ago)), old, next, ok, failed)
	require.NoError(b.t, err)
}

// No session of a chain of Watchman's restarts is woken while another of it
// runs, whichever came first: two agents would work one worktree. Once none
// runs, the old rule applies again.
func TestWake_ReplacedSessionWaitsForItsReplacement(t *testing.T) {
	b := newWakeBench(t)
	leaf := b.target("in_progress", 0)
	b.arm(leaf, "3")
	first, second, third := b.session("claude", 0, leaf), b.session("claude", 0, leaf), b.session("claude", 0, leaf)
	b.restarted(leaf, first, second, 2*time.Hour, 1, 0)

	got := b.decide(first, 0, map[int64]bool{second: true})
	assert.False(t, got.OK)
	assert.Equal(t, fmt.Sprintf("session #%d replaced it and runs", second), got.Reason)
	got = b.decide(second, 0, map[int64]bool{first: true})
	assert.False(t, got.OK, "the replaced one runs again")
	assert.Equal(t, fmt.Sprintf("session #%d of the same chain of restarts runs", first), got.Reason)
	assert.True(t, b.decide(second, 0, nil).OK, "the replacement itself is not held")
	_, err := b.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(b.now), second)
	require.NoError(t, err)
	assert.False(t, b.decide(first, 0, map[int64]bool{second: true}).OK, "finished on the board, it still runs")

	b.restarted(leaf, second, third, time.Hour, 1, 0)
	got = b.decide(first, 0, map[int64]bool{third: true})
	assert.False(t, got.OK)
	assert.Equal(t, fmt.Sprintf("session #%d replaced it and runs", third), got.Reason)
	assert.True(t, b.decide(first, 0, nil).OK, "none of the chain runs")
	assert.False(t, b.decide(third, 0, map[int64]bool{first: true}).OK, "two restarts back")
	beside := b.session("claude", 0, leaf)
	b.restarted(leaf, first, beside, time.Hour, 0, 1)
	assert.False(t, b.decide(beside, 0, map[int64]bool{third: true}).OK, "another replacement of the same session runs")
	assert.True(t, b.decide(third, 0, map[int64]bool{b.session("claude", 0, leaf): true}).OK, "one outside the chain")

	// Not under Watchman any more: the two still share the worktree.
	_, err = b.d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	assert.False(t, b.decide(first, 0, map[int64]bool{third: true}).OK)
}

// While the replacement's start has no outcome its agent may be about to run;
// a claim nobody settled (the process died) stops holding the wake after
// db.WatchmanStartInFlight.
func TestWake_ReplacedSessionWaitsForTheStart(t *testing.T) {
	b := newWakeBench(t)
	leaf := b.target("in_progress", 0)
	for name, tc := range map[string]struct {
		row    bool
		ago    time.Duration
		failed int
		ok     bool
	}{
		"no row yet":  {ago: time.Minute},
		"its row":     {row: true, ago: time.Minute},
		"it failed":   {row: true, ago: time.Minute, failed: 1, ok: true},
		"nobody said": {row: true, ago: db.WatchmanStartInFlight + time.Minute, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			old, next := b.session("claude", 0, leaf), int64(0)
			if tc.row {
				next = b.session("claude", 0, leaf)
			}
			b.restarted(leaf, old, next, tc.ago, 0, tc.failed)
			got := b.decide(old, 0, nil)
			assert.Equal(t, tc.ok, got.OK)
			if !tc.ok {
				assert.Equal(t, "its replacement is starting", got.Reason)
			}
		})
	}
}

// A restart under way of any session of the chain holds the wake of every other
// one: the new agent works the same worktree.
func TestWake_WaitsForAStartInItsChain(t *testing.T) {
	const starting = "another session of its chain of restarts is starting"
	b := newWakeBench(t)
	leaf := b.target("in_progress", 0)
	chain := func() (first, second int64) {
		first, second = b.session("claude", 0, leaf), b.session("claude", 0, leaf)
		b.restarted(leaf, first, second, 2*time.Hour, 1, 0)
		return first, second
	}
	t.Run("no row yet", func(t *testing.T) {
		first, second := chain()
		b.restarted(leaf, first, 0, time.Minute, 0, 0)
		got := b.decide(second, 0, nil)
		assert.False(t, got.OK)
		assert.Equal(t, starting, got.Reason)
	})
	t.Run("its row", func(t *testing.T) {
		first, second := chain()
		b.restarted(leaf, first, b.session("claude", 0, leaf), time.Minute, 0, 0)
		got := b.decide(second, 0, nil)
		assert.False(t, got.OK)
		assert.Equal(t, starting, got.Reason)
	})
	t.Run("it failed, or nobody said", func(t *testing.T) {
		first, second := chain()
		b.restarted(leaf, first, 0, time.Minute, 0, 1)
		b.restarted(leaf, first, 0, db.WatchmanStartInFlight+time.Minute, 0, 0)
		assert.True(t, b.decide(second, 0, nil).OK)
	})
	t.Run("another chain's", func(t *testing.T) {
		first, _ := chain()
		_, second := chain()
		b.restarted(leaf, first, 0, time.Minute, 0, 0)
		assert.True(t, b.decide(second, 0, nil).OK)
	})
}

func TestWake_FinishedSessionWakesOnlyForItsParent(t *testing.T) {
	b := newWakeBench(t)
	parent := b.session("claude", 0, 0)
	peer := b.session("claude", 0, 0)
	child := b.session("claude", parent, 0)
	_, err := b.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(b.now), child)
	require.NoError(t, err)

	assert.True(t, b.decide(child, parent, nil).OK)
	got := b.decide(child, peer, nil)
	assert.False(t, got.OK)
	assert.Contains(t, got.Reason, "only its parent")
}

func TestWake_FolderGoneFailsAtOnce(t *testing.T) {
	b := newWakeBench(t)
	wt := filepath.Join(t.TempDir(), "wt")
	require.NoError(t, os.Mkdir(wt, 0o700))
	r := b.session("claude", 0, 0)
	_, err := b.d.Exec(`UPDATE terminal_sessions SET folder_path = ?, worktree_branch = 'feature/x' WHERE id = ?`, wt, r)
	require.NoError(t, err)
	assert.True(t, b.decide(r, 0, nil).OK)

	require.NoError(t, os.Remove(wt))
	got := b.decide(r, 0, nil)
	assert.False(t, got.OK)
	assert.True(t, got.FolderGone)
	assert.Equal(t, wt, got.Path)

	// The agent's own working directory counts too.
	other := b.session("claude", 0, 0)
	_, err = b.d.Exec(`UPDATE terminal_sessions SET agent_cwd = ? WHERE id = ?`, wt, other)
	require.NoError(t, err)
	got = b.decide(other, 0, nil)
	assert.True(t, got.FolderGone)
	assert.Equal(t, wt, got.Path)
}

func TestWake_SwitchOffWaitsForNextRun(t *testing.T) {
	b := newWakeBench(t)
	r := b.session("claude", 0, 0)
	ctx := context.Background()
	on, err := WakesOn(ctx, b.d, b.wb)
	require.NoError(t, err)
	assert.True(t, on, "no row: on")

	require.NoError(t, SetWakes(ctx, b.d, b.wb, false, b.now))
	got := b.decide(r, 0, nil)
	assert.False(t, got.OK)
	assert.False(t, got.FolderGone)
	assert.Contains(t, got.Reason, "wakes are off")

	require.NoError(t, SetWakes(ctx, b.d, b.wb, true, b.now), "last write wins")
	assert.True(t, b.decide(r, 0, nil).OK)
}

func TestWake_ClosedTargetRefused(t *testing.T) {
	for _, status := range []string{"done", "dismissed"} {
		t.Run(status, func(t *testing.T) {
			b := newWakeBench(t)
			got := b.decide(b.session("claude", 0, b.target(status, 0)), 0, nil)
			assert.False(t, got.OK)
			assert.Contains(t, got.Reason, "its target is "+status)
		})
	}
	// An archived target is a closed one (archive hides only done and
	// dismissed work): the status rule covers it.
}

func TestWake_OnlyClaudeWithAConversation(t *testing.T) {
	b := newWakeBench(t)
	for _, kind := range []string{"codex", "shell"} {
		got := b.decide(b.session(kind, 0, 0), 0, nil)
		assert.False(t, got.OK, kind)
		assert.Contains(t, got.Reason, "not woken by a message", kind)
	}
	// A claude row always stores its conversation (the table's CHECK).
}

// Codex is not woken in v1 (owner ruling, #2965): a Codex run fires its
// SessionStart hook only with its first prompt, so a resumed Codex run that
// nobody types into never reports a state and the line gate never opens for
// the message the wake was for. The row waits, and says why.
func TestWake_CodexNotWokenInV1(t *testing.T) {
	b := newWakeBench(t)
	got := b.decide(b.session("codex", 0, 0), 0, nil)
	assert.Equal(t, WakeDecision{Reason: "a codex session is not woken by a message"}, got)
}

// A finished child of the armed subtree that runs again (its parent woke
// it, or the owner opened it) holds the subtree like any live session.
func TestWake_ArmedSubtreeCountsALiveFinishedSession(t *testing.T) {
	b := newWakeBench(t)
	root := b.target("in_progress", 0)
	leafA := b.target("in_progress", root)
	leafB := b.target("todo", root)
	b.arm(root, "1")
	receiver := b.session("claude", 0, leafA)
	finished := b.session("claude", 0, leafB)
	_, err := b.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(b.now), finished)
	require.NoError(t, err)

	got := b.decide(receiver, 0, map[int64]bool{finished: true})
	assert.False(t, got.OK)
	assert.Equal(t, "its Watchman target already runs 1 session", got.Reason)
	assert.True(t, b.decide(receiver, 0, map[int64]bool{}).OK, "stopped, it holds nothing")
}

func TestWake_DeletingOrGoneNotWakeable(t *testing.T) {
	b := newWakeBench(t)
	r := b.session("claude", 0, 0)
	_, err := b.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, stamp(b.now), r)
	require.NoError(t, err)
	assert.False(t, b.decide(r, 0, nil).OK)
	assert.False(t, b.decide(9999, 0, nil).OK)
}

func TestWake_OpenFinishAndOrphans(t *testing.T) {
	b := newWakeBench(t)
	ctx := context.Background()
	r := b.session("claude", 0, 0)
	other := b.session("claude", 0, 0)

	id, opened, err := OpenWake(ctx, b.d, r, b.wb, 0, b.now)
	require.NoError(t, err)
	assert.True(t, opened)
	again, opened, err := OpenWake(ctx, b.d, r, b.wb, 0, b.now)
	require.NoError(t, err)
	assert.Equal(t, id, again, "one open wake per session")
	assert.False(t, opened, "the second call opened nothing: the caller must not launch on it")

	require.NoError(t, FinishWake(ctx, b.d, id, WakeResumed, "", b.now))
	require.NoError(t, FinishWake(ctx, b.d, id, WakeFailed, "late", b.now), "a settled wake stays")
	var state string
	require.NoError(t, b.d.QueryRow(`SELECT state FROM session_wakes WHERE id = ?`, id).Scan(&state))
	assert.Equal(t, WakeResumed, state)

	liveID, _, err := OpenWake(ctx, b.d, r, b.wb, 0, b.now)
	require.NoError(t, err)
	deadID, _, err := OpenWake(ctx, b.d, other, b.wb, 0, b.now)
	require.NoError(t, err)
	require.NoError(t, ResolveOrphanWakes(ctx, b.d, map[int64]bool{r: true}, b.now))
	var reason *string
	require.NoError(t, b.d.QueryRow(`SELECT state, reason FROM session_wakes WHERE id = ?`, liveID).Scan(&state, &reason))
	assert.Equal(t, WakeResumed, state)
	require.NoError(t, b.d.QueryRow(`SELECT state, reason FROM session_wakes WHERE id = ?`, deadID).Scan(&state, &reason))
	assert.Equal(t, WakeFailed, state)
	require.NotNil(t, reason)
	assert.Equal(t, ReasonUnknownAfterRestart, *reason)
}

// A session that never ran (no hook ever reported a run: no run mark, no
// transcript) is not woken: its own first launch brings it up with its
// brief. A run's mark or a transcript path makes it wakeable again; a state
// alone (no mark) does not.
func TestWake_NeverRunSessionWaits(t *testing.T) {
	b := newWakeBench(t)
	id := b.session("claude", 0, 0)
	b.neverRan(id)
	assert.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, 0, nil))

	_, err := b.d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
		db.AgentStateStamp(b.now.Add(-time.Hour)), id)
	require.NoError(t, err)
	assert.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, 0, nil), "a state without the run's mark")

	b.neverRan(id)
	_, err = b.d.Exec(`UPDATE terminal_sessions SET agent_transcript_path = 'rollout.jsonl' WHERE id = ?`, id)
	require.NoError(t, err)
	assert.True(t, b.decide(id, 0, nil).OK, "a transcript path (Codex's SessionStart) is a run")
}

// Fix round 5, item 5: a run in a folder without the state hooks
// (ClearTerminalAgentState at its start) reports no hooks, and delivery
// never submits a line to it (sessionline): a finished one is not woken
// for its parent, and the message stays queued.
func TestWake_FinishedRunWithoutHooksIsNotWoken(t *testing.T) {
	b := newWakeBench(t)
	parent := b.session("claude", 0, 0)
	id := b.session("claude", parent, 0)
	ok, err := b.d.ClearTerminalAgentState(id, b.wb, conv)
	require.NoError(t, err)
	require.True(t, ok, "the no-hooks run's clear")
	_, err = b.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(b.now), id)
	require.NoError(t, err)
	assert.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, parent, nil))

	b.markRun(id) // the same finished row after a run with the hooks
	_, err = b.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(b.now), id)
	require.NoError(t, err)
	assert.True(t, b.decide(id, parent, nil).OK, "a finished run with the hooks, for its parent")
}

// Fix round 5, item 1: a Claude /clear, compact or fork moves the row's id
// (SwitchTerminalAgentSessionID) inside the same run; the run's mark stays,
// so a StopFailure after the move does not read as a failed first launch.
func TestWake_RunMovedToAnotherConversationIsWoken(t *testing.T) {
	b := newWakeBench(t)
	id := b.session("claude", 0, 0) // marked
	const moved = "8c1e2f3a-4b5c-4d6e-8f70-0a1b2c3d4e5f"
	ok, err := b.d.SwitchTerminalAgentSessionID(id, b.wb, moved)
	require.NoError(t, err)
	require.True(t, ok, "the id move")
	_, err = b.d.SetTerminalAgentState(id, b.wb, moved, "waiting", b.now.Add(-time.Hour), "",
		&db.AgentFailure{Error: "rate_limit"}, false, db.AgentOrder{})
	require.NoError(t, err)
	var failedAt, stateAt sql.NullString
	require.NoError(t, b.d.QueryRow(`SELECT agent_failed_at, agent_state_at FROM terminal_sessions WHERE id = ?`, id).
		Scan(&failedAt, &stateAt))
	require.True(t, failedAt.Valid && failedAt == stateAt, "the StopFailure stored its failure")
	assert.True(t, b.decide(id, 0, nil).OK, "the run that moved conversations ran")

	// A launch error after that run keeps it too.
	require.NoError(t, b.d.SetTerminalSessionLaunchError(context.Background(), id, "launch failed", b.now.Add(-time.Minute)))
	assert.True(t, b.decide(id, 0, nil).OK, "a launch error after the moved run")
}

// Fix round 4, item 1: a Claude run writes no transcript path, and its
// SessionStart (MarkTerminalAgentRun) leaves agent_state NULL until a turn
// reports. A Claude session whose last run ended before any turn has only
// that mark, and it ran: it is woken.
func TestWake_ClaudeRunEndedBeforeAnyTurnIsWoken(t *testing.T) {
	b := newWakeBench(t)
	id := b.session("claude", 0, 0)
	b.neverRan(id)
	require.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, 0, nil), "never launched")

	b.markRun(id)
	var state, path any
	require.NoError(t, b.d.QueryRow(`SELECT agent_state, agent_transcript_path FROM terminal_sessions WHERE id = ?`, id).
		Scan(&state, &path))
	require.Nil(t, state, "the mark stores no state")
	require.Nil(t, path, "a Claude run stores no transcript path")
	assert.True(t, b.decide(id, 0, nil).OK, "the run's mark is a run")
}

// Fix round 4, item 2: a first launch that never ran
// (SetTerminalSessionLaunchError) writes a failed 'waiting' state but no
// run mark: the session still never ran. The same error after a real run
// leaves that run's mark, and the session is woken.
func TestWake_FailedFirstLaunchIsNotARun(t *testing.T) {
	b := newWakeBench(t)
	id := b.session("claude", 0, 0)
	b.neverRan(id)
	require.NoError(t, b.d.SetTerminalSessionLaunchError(context.Background(), id, "launch failed", b.now.Add(-time.Hour)))
	assert.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, 0, nil), "a launch error is no run")

	ran := b.session("claude", 0, 0)
	require.NoError(t, b.d.SetTerminalSessionLaunchError(context.Background(), ran, "launch failed", b.now.Add(-time.Hour)))
	assert.True(t, b.decide(ran, 0, nil).OK, "a launch error after a run keeps the run")
}

// T5 cap ruling: a malformed agent_turns never fails the read (it would fail
// Send before its insert); it reads as no run mark.
func TestWake_MalformedTurnsReadAsNoMark(t *testing.T) {
	b := newWakeBench(t)
	id := b.session("claude", 0, 0)
	b.neverRan(id)
	_, err := b.d.Exec(`UPDATE terminal_sessions SET agent_turns = '{"since":' WHERE id = ?`, id)
	require.NoError(t, err)
	assert.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, 0, nil))
}

// T5 cap ruling: the Desktop's Start fresh clears agent_turns and its undo
// writes back the value it read before (TerminalSessionQueries
// .restoreConversation); the restored run mark reads as a run again.
func TestWake_StartFreshUndoRestoresTheRun(t *testing.T) {
	b := newWakeBench(t)
	id := b.session("claude", 0, 0) // has run: its SessionStart left the mark
	var turns string
	require.NoError(t, b.d.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = ?`, id).Scan(&turns))

	// Start fresh: a conversation no run has opened.
	_, err := b.d.Exec(`UPDATE terminal_sessions SET agent_session_id = 'fresh-id', agent_transcript_path = NULL,
		agent_turns = NULL WHERE id = ?`, id)
	require.NoError(t, err)
	require.Equal(t, WakeDecision{Reason: ReasonNotStarted}, b.decide(id, 0, nil))

	// The undo puts the old id and agent_turns back; no transcript path, so
	// only the run mark can say the row ran.
	_, err = b.d.Exec(`UPDATE terminal_sessions SET agent_session_id = 'old-id', agent_turns = ?
		WHERE id = ? AND agent_session_id IS 'fresh-id'`, turns, id)
	require.NoError(t, err)
	assert.True(t, b.decide(id, 0, nil).OK, "the restored run mark is a run")
}

// #2965 final review (codex P3): WokeAt names the wake whose cause is the
// message, so of several rows queued before one wake only its cause
// carries the woke line; a wake row with no cause (older rows) matches by
// time as before.
func TestWokeAtMatchesTheCauseMessage(t *testing.T) {
	b := newWakeBench(t)
	s := b.session("claude", 0, 0)
	queued := b.now.Add(-time.Minute)
	run := b.now
	ctx := context.Background()
	msg := func(text string) int64 {
		id, err := b.d.InsertSessionMessage(ctx, db.SessionMessage{WorkbenchID: b.wb, ToSessionID: sql.NullInt64{Int64: s, Valid: true},
			Kind: "message", Text: text, CreatedAt: queued.Format(time.RFC3339)})
		require.NoError(t, err)
		return id
	}
	cause, other := msg("first"), msg("second")
	wake, opened, err := OpenWake(ctx, b.d, s, b.wb, cause, b.now)
	require.NoError(t, err)
	require.True(t, opened)
	require.NoError(t, FinishWake(ctx, b.d, wake, WakeResumed, "", b.now))

	at, ok, err := WokeAt(ctx, b.d, s, cause, queued, run)
	require.NoError(t, err)
	assert.True(t, ok, "the cause carries the line")
	assert.Equal(t, b.now, at)
	_, ok, err = WokeAt(ctx, b.d, s, other, queued, run)
	require.NoError(t, err)
	assert.False(t, ok, "another row the same wake answered does not")

	// A wake row with no cause matches by time.
	legacy := newWakeBench(t)
	ls := legacy.session("claude", 0, 0)
	legacy.wake(ls, WakeResumed, legacy.now)
	_, ok, err = WokeAt(ctx, legacy.d, ls, 42, legacy.now.Add(-time.Minute), legacy.now)
	require.NoError(t, err)
	assert.True(t, ok, "no cause stored: the time rule")
	_, ok, err = WokeAt(ctx, legacy.d, ls, 42, legacy.now.Add(time.Minute), legacy.now)
	require.NoError(t, err)
	assert.False(t, ok, "queued after the wake")
}
