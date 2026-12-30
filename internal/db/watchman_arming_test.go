package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
)

func wmSession(t *testing.T, d *DB, id, projectID int64, kind string, target any, finished bool) {
	t.Helper()
	csid := "sid-" + time.Duration(id).String()
	var fin any
	if finished {
		fin = "2026-11-01T10:00:00.000Z"
	}
	_, err := d.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, target_id, folder_path, finished_at, agent_session_id)
		VALUES (?, ?, ?, 'acme', ?, '/tmp/acme-s', ?, ?)`, id, projectID, kind, target, fin, csid)
	require.NoError(t, err)
}

func wmTarget(t *testing.T, d *DB, id int64, parent any) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO targets (id, text, period_start, period_end, parent_id) VALUES (?, 'acme', '2026-11-01', '2026-11-30', ?)`, id, parent)
	require.NoError(t, err)
}

func TestWatchmanArming_UpsertLastWriteWins(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 7, 1, "claude", nil, false)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 7, ArmedAt: t0, ArmedBy: "cli"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 7, ArmedAt: t0.Add(time.Hour), ArmedBy: "desktop"}))
	got, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "desktop", got[0].ArmedBy)
	require.True(t, got[0].ArmedAt.Equal(t0.Add(time.Hour)))
	ok, err := d.DeleteWatchmanArming("session", 7)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.DeleteWatchmanArming("session", 7)
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 1, ArmedAt: t0, ArmedBy: "cli"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: 1, ArmedAt: t0, ArmedBy: "cli"}))
	n, err := d.ClearWatchmanArming()
	require.NoError(t, err)
	require.Equal(t, int64(2), n)
	got, err = d.ListWatchmanArming()
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestWatchmanArmedSessions_TargetSubtree(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, nil)
	wmSession(t, d, 10, 1, "claude", 2, false) // A: under target 1
	wmSession(t, d, 11, 1, "claude", 3, false) // B: unrelated target
	wmSession(t, d, 12, 1, "claude", 2, true)  // C: finished
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: 1, ArmedAt: time.Now(), ArmedBy: "cli"}))
	got, err := d.WatchmanArmedSessions()
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, int64(10), got[0].SessionID)
	require.Equal(t, int64(2), got[0].TargetID)
	require.Equal(t, int64(1), got[0].WorkbenchID)
	for id, want := range map[int64]bool{10: true, 11: false, 12: false} {
		a, err := d.WatchmanSessionArmed(id)
		require.NoError(t, err)
		require.Equal(t, want, a, id)
	}
	// armed directly
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 11, ArmedAt: time.Now(), ArmedBy: "cli"}))
	a, err := d.WatchmanSessionArmed(11)
	require.NoError(t, err)
	require.True(t, a)
}

func TestWatchmanArming_ListOrdersWithinOneSecond(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 1, 1, "claude", nil, false)
	wmSession(t, d, 2, 1, "claude", nil, false)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	// .05 s sorts after .005 s as a time, but a trimmed fraction would sort it before.
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 1, ArmedAt: t0.Add(50 * time.Millisecond), ArmedBy: "cli"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 2, ArmedAt: t0.Add(5 * time.Millisecond), ArmedBy: "cli"}))
	got, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, int64(2), got[0].RefID)
	require.Equal(t, int64(1), got[1].RefID)
	require.True(t, got[0].ArmedAt.Equal(t0.Add(5*time.Millisecond)))
}

func TestWatchmanArmedSessions_ExcludesShell(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 20, 1, "shell", nil, false)
	wmSession(t, d, 21, 1, "claude", nil, false)
	for _, id := range []int64{20, 21} {
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
	}
	got, err := d.WatchmanArmedSessions()
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, int64(21), got[0].SessionID)
	a, err := d.WatchmanSessionArmed(20)
	require.NoError(t, err)
	require.False(t, a)
}

func TestWatchmanLiveSessions_AndTargetWorkbench(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	_, err := d.Exec(`UPDATE targets SET project_id = 1 WHERE id = 1`)
	require.NoError(t, err)
	wmTarget(t, d, 2, nil)
	wmSession(t, d, 10, 1, "claude", 1, false)
	wmSession(t, d, 11, 1, "shell", nil, false)
	wmSession(t, d, 12, 1, "codex", nil, true)
	wmSession(t, d, 13, 1, "codex", nil, false)
	got, err := d.WatchmanLiveSessions()
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, int64(10), got[0].SessionID)
	require.Equal(t, int64(1), got[0].TargetID)
	require.Equal(t, int64(13), got[1].SessionID)

	wb, err := d.WatchmanTargetWorkbench(1)
	require.NoError(t, err)
	require.Equal(t, int64(1), wb)
	wb, err = d.WatchmanTargetWorkbench(2)
	require.NoError(t, err)
	require.Zero(t, wb)
	_, err = d.WatchmanTargetWorkbench(99)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestPruneWatchmanArming_DropsWhatCannotBeDecided(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmSession(t, d, 10, 1, "claude", nil, false) // live: stays
	wmSession(t, d, 11, 1, "claude", nil, true)  // finished: goes
	wmSession(t, d, 12, 1, "claude", nil, false) // deleting: goes
	_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-01T10:00:00Z' WHERE id = 12`)
	require.NoError(t, err)
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	for _, a := range []WatchmanArming{
		{Scope: "session", RefID: 10}, {Scope: "session", RefID: 11}, {Scope: "session", RefID: 12},
		{Scope: "session", RefID: 99}, // gone
		{Scope: "target", RefID: 1},   // exists, no live session: stays
		{Scope: "target", RefID: 98},  // gone
	} {
		a.ArmedAt, a.ArmedBy = now, "cli"
		require.NoError(t, d.UpsertWatchmanArming(a))
	}
	n, err := d.PruneWatchmanArming()
	require.NoError(t, err)
	require.Equal(t, int64(4), n)
	got, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, [2]string{"session", "target"}, [2]string{got[0].Scope, got[1].Scope})
	require.Equal(t, [2]int64{10, 1}, [2]int64{got[0].RefID, got[1].RefID})
}

func TestArmWatchman_KeepsExistingRow(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 7, 1, "claude", nil, false)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	ok, err := d.ArmWatchman(WatchmanArming{Scope: "session", RefID: 7, ArmedAt: t0, ArmedBy: "desktop"})
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.ArmWatchman(WatchmanArming{Scope: "session", RefID: 7, ArmedAt: t0.Add(time.Hour), ArmedBy: "cli"})
	require.NoError(t, err)
	require.False(t, ok)
	got, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.True(t, got[0].ArmedAt.Equal(t0))
	require.Equal(t, "desktop", got[0].ArmedBy)
}

func TestWatchmanArmedSession_ReadsOneSession(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmSession(t, d, 10, 1, "claude", nil, false)
	wmSession(t, d, 11, 1, "claude", nil, false)
	_, armed, err := d.WatchmanArmedSession(10)
	require.NoError(t, err)
	require.False(t, armed)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 10, ArmedAt: time.Now(), ArmedBy: "cli"}))
	s, armed, err := d.WatchmanArmedSession(10)
	require.NoError(t, err)
	require.True(t, armed)
	require.Equal(t, ArmedSession{SessionID: 10, WorkbenchID: 1, Folder: "/tmp/acme-s", WorkbenchFolder: "/tmp/acme-1ns", Kind: "claude"}, s)
	_, armed, err = d.WatchmanArmedSession(11)
	require.NoError(t, err)
	require.False(t, armed)
}

func TestWatchmanSessionsUnderArmedTargets(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, nil)
	wmSession(t, d, 10, 1, "claude", 2, false) // under target 1
	wmSession(t, d, 11, 1, "claude", 3, false) // unrelated target
	wmSession(t, d, 12, 1, "claude", 2, true)  // finished
	wmSession(t, d, 13, 1, "shell", 2, false)  // a shell is never armed
	got, err := d.WatchmanSessionsUnderArmedTargets()
	require.NoError(t, err)
	require.Empty(t, got)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: 2, ArmedAt: t0.Add(time.Hour), ArmedBy: "cli"}))
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: 1, ArmedAt: t0, ArmedBy: "cli"}))
	// A direct row does not hide the target that covers it.
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 10, ArmedAt: t0, ArmedBy: "cli"}))
	got, err = d.WatchmanSessionsUnderArmedTargets()
	require.NoError(t, err)
	require.Equal(t, map[int64]int64{10: 1}, got, "the oldest-armed covering target")
}

// What arming a target would cover is what the armed target covers, whatever
// is armed already.
func TestWatchmanSessionsTargetWouldCover_SameAsTheArmedTarget(t *testing.T) {
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return []agentkind.Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true}}
	})
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTestWorkbench(t, d, 2)
	wmTarget(t, d, 1, nil)
	wmTarget(t, d, 2, 1)
	wmTarget(t, d, 3, 2)
	wmTarget(t, d, 4, nil)
	wmSession(t, d, 10, 1, "claude", 1, false)
	wmSession(t, d, 11, 1, "codex", 3, false)
	wmSession(t, d, 12, 2, "claude", 2, false) // another workbench's
	wmSession(t, d, 13, 1, "claude", 4, false) // another target
	wmSession(t, d, 14, 1, "claude", nil, false)
	wmSession(t, d, 15, 1, "claude", 2, true) // finished
	wmSession(t, d, 16, 1, "shell", 2, false)
	wmSession(t, d, 17, 1, "newagent", 2, false)
	wmSession(t, d, 18, 1, "claude", 2, false) // being deleted
	_, err := d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-01T10:00:00Z' WHERE id = 18`)
	require.NoError(t, err)
	ids := func(list []ArmedSession) (out []int64) {
		for _, s := range list {
			out = append(out, s.SessionID)
		}
		return out
	}
	for target, want := range map[int64][]int64{1: {10, 11, 12}, 2: {11, 12}, 4: {13}, 99: nil} {
		// Another arming changes nothing in the answer.
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: 14, ArmedAt: time.Now(), ArmedBy: "cli"}))
		would, err := WatchmanSessionsTargetWouldCover(context.Background(), d, target)
		require.NoError(t, err)
		require.Equal(t, want, ids(would), target)

		_, err = d.ClearWatchmanArming()
		require.NoError(t, err)
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
		covered, err := d.WatchmanArmedSessions()
		require.NoError(t, err)
		require.Equal(t, covered, would, target)
		_, err = d.ClearWatchmanArming()
		require.NoError(t, err)
	}
}

// A session of a kind whose tool calls nothing checks is armed neither by its
// own row nor under an armed target, and the twin never leases its items.
// The kind registers after this package's init, as a harness module does.
func TestWatchmanArmedSessions_ExcludesUnguardedKind(t *testing.T) {
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return []agentkind.Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true}}
	})
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	wmTarget(t, d, 1, nil)
	wmSession(t, d, 10, 1, "newagent", nil, false)
	wmSession(t, d, 11, 1, "newagent", 1, false)
	wmSession(t, d, 12, 1, "codex", 1, false)
	for _, a := range []WatchmanArming{{Scope: "session", RefID: 10}, {Scope: "target", RefID: 1}} {
		a.ArmedAt, a.ArmedBy = time.Now(), "cli"
		require.NoError(t, d.UpsertWatchmanArming(a))
	}
	armed, err := d.WatchmanArmedSessions()
	require.NoError(t, err)
	require.Len(t, armed, 1)
	require.Equal(t, int64(12), armed[0].SessionID)
	for _, id := range []int64{10, 11} {
		_, ok, err := d.WatchmanArmedSession(id)
		require.NoError(t, err)
		require.False(t, ok, id)
	}
	live, err := d.WatchmanLiveSessions()
	require.NoError(t, err)
	require.Len(t, live, 1)
	under, err := d.WatchmanSessionsUnderArmedTargets()
	require.NoError(t, err)
	require.Equal(t, map[int64]int64{12: 1}, under)
	why, err := WatchmanSessionArmings(t.Context(), d)
	require.NoError(t, err)
	require.Len(t, why, 1)
	require.Contains(t, why, int64(12))

	for _, id := range []int64{10, 12} {
		_, err := d.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, created_at)
			VALUES (?, 1, 'ask', 'ask', ?, 'queued', '2026-01-02T03:04:05Z')`, id, id)
		require.NoError(t, err)
	}
	it, err := d.LeaseArmedWatchmanItem(time.Now(), time.Minute, wmAll)
	require.NoError(t, err)
	require.NotNil(t, it)
	require.Equal(t, int64(12), it.SessionID)
	it, err = d.LeaseArmedWatchmanItem(time.Now(), time.Minute, wmAll)
	require.NoError(t, err)
	require.Nil(t, it, "the unguarded session's item is never leased")
}
